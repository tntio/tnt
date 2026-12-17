package store

// The platform's database.
//
// The data lives in a MySQL-compatible server: MySQL 8 or TiDB, named by
// the --state DSN. The platform and the gateway processes share this
// database and keep no shared state in memory, so any number of API and
// gateway instances can run behind a load balancer.

import (
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// openDatabase opens the database named in dsn.
//
// The database named by the DSN is created if it does not exist yet, so
// that an empty platform can start with a fresh DSN just as it could
// start with an empty file.
func openDatabase(dsn string) (*sql.DB, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse the database DSN: %w", err)
	}
	// Migrations are multi-statement SQL files.
	cfg.MultiStatements = true
	target := cfg.FormatDSN()

	db, err := sql.Open("mysql", target)
	if err != nil {
		return nil, fmt.Errorf("open the database: %w", err)
	}
	// Many concurrent HTTP requests share one store. Every operation is
	// its own short query or transaction against the database, so the
	// pool only has to keep a few connections warm.
	db.SetMaxOpenConns(32)
	db.SetMaxIdleConns(4)
	db.SetConnMaxIdleTime(5 * time.Minute)

	if err := db.Ping(); err != nil {
		if cfg.DBName != "" && isUnknownDatabase(err) {
			if createErr := createDatabase(cfg); createErr == nil {
				if retry := db.Ping(); retry == nil {
					return db, nil
				}
			}
		}
		db.Close()
		return nil, fmt.Errorf("open the database: %w", err)
	}
	return db, nil
}

// isUnknownDatabase says whether the error is MySQL's "no such database".
func isUnknownDatabase(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1049
}

// createDatabase creates the database named in cfg.
func createDatabase(cfg *mysql.Config) error {
	admin := cfg.Clone()
	admin.DBName = ""
	db, err := sql.Open("mysql", admin.FormatDSN())
	if err != nil {
		return err
	}
	defer db.Close()
	name := strings.ReplaceAll(cfg.DBName, "`", "``")
	_, err = db.Exec("CREATE DATABASE IF NOT EXISTS `" + name + "`")
	return err
}

// RedactDSN hides the password in a DSN before it is printed.
func RedactDSN(dsn string) string {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return dsn
	}
	if cfg.Passwd != "" {
		cfg.Passwd = "xxxxx"
	}
	return cfg.FormatDSN()
}

// migrate brings the database up to date.
func migrate(db *sql.DB) error {
	entries, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		return fmt.Errorf("read the migrations: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)

	for _, name := range names {
		applied, err := migrationApplied(db, name)
		if err != nil {
			return err
		}
		if applied {
			continue
		}
		raw, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			return fmt.Errorf("read the migration %s: %w", name, err)
		}
		if err := applyMigration(db, name, string(raw)); err != nil {
			return err
		}
	}
	return nil
}

func migrationApplied(db *sql.DB, name string) (bool, error) {
	var tables int
	err := db.QueryRow(
		`SELECT COUNT(*) FROM information_schema.tables
		 WHERE table_schema = DATABASE() AND table_name = 'schema_migrations'`,
	).Scan(&tables)
	if err != nil {
		return false, fmt.Errorf("look at the schema: %w", err)
	}
	if tables == 0 {
		return false, nil
	}
	version, _ := migrationID(name)
	var applied int
	err = db.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, version,
	).Scan(&applied)
	if err != nil {
		return false, fmt.Errorf("look at the applied migrations: %w", err)
	}
	return applied > 0, nil
}

func applyMigration(db *sql.DB, name, body string) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("start the migration %s: %w", name, err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(body); err != nil {
		return fmt.Errorf("apply the migration %s: %w", name, err)
	}
	version, title := migrationID(name)
	if _, err := tx.Exec(
		`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
		version, title, time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		return fmt.Errorf("record the migration %s: %w", name, err)
	}
	return tx.Commit()
}

func migrationID(file string) (version, name string) {
	base := strings.TrimSuffix(file, ".sql")
	version, name, found := strings.Cut(base, "_")
	if !found {
		return base, base
	}
	return version, name
}
