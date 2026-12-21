// Package testdb gives tests a fresh MySQL/TiDB database to run against.
//
// The database server is named by TNT_TEST_STATE_DSN, defaulting to a
// local TiDB on 127.0.0.1:4000:
//
//	TNT_TEST_STATE_DSN='root@tcp(127.0.0.1:4000)/' go test ./...
//
// Every test process gets its own database, tnt_test_<pid>. Between tests
// the tables are emptied instead of dropped, so the schema and its
// migrations stay in place for the next test.
package testdb

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/go-sql-driver/mysql"
)

const defaultBaseDSN = "root@tcp(127.0.0.1:4000)/"

var (
	mu          sync.Mutex
	currentTest string
	currentDSN  string
)

// tableOrder lists the tables children before parents, so deleting every
// row does not violate foreign keys.
var tableOrder = []string{
	"block_readers",
	"block_gc_objects",
	"block_staged",
	"blocks",
	"request_nonces",
	"connections",
	"certificates",
	"publishes",
	"box_events",
	"boxes",
	"nodes",
	"fleet_members",
	"fleets",
	"projects",
	"internal_keys",
}

func baseConfig() (*mysql.Config, error) {
	raw := strings.TrimSpace(os.Getenv("TNT_TEST_STATE_DSN"))
	if raw == "" {
		raw = defaultBaseDSN
	}
	cfg, err := mysql.ParseDSN(raw)
	if err != nil {
		return nil, fmt.Errorf("TNT_TEST_STATE_DSN: %w", err)
	}
	cfg.MultiStatements = true
	return cfg, nil
}

func databaseName(base string) string {
	name := strings.TrimSpace(base)
	if name == "" {
		name = "tnt_test"
	}
	return fmt.Sprintf("%s_%d", name, os.Getpid())
}

// DSN returns the fresh database for the current test.
//
// Two calls in the same test return the same DSN: a test that opens the
// store twice is opening the same database. The database is emptied when
// the test changes.
func DSN(t testing.TB) string {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	if currentDSN == "" || currentTest != t.Name() {
		dsn, err := resetLocked()
		if err != nil {
			t.Fatalf("prepare test database: %v", err)
		}
		currentDSN = dsn
		currentTest = t.Name()
	}
	return currentDSN
}

// Reset returns the test database and empties it every time it is called.
//
// The feature suite uses one *testing.T for every scenario, so scenarios
// call Reset to start from a clean database even though the test name is
// the same.
func Reset(t testing.TB) string {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	dsn, err := resetLocked()
	if err != nil {
		t.Fatalf("prepare test database: %v", err)
	}
	currentDSN = dsn
	currentTest = t.Name()
	return dsn
}

func resetLocked() (string, error) {
	cfg, err := baseConfig()
	if err != nil {
		return "", err
	}
	name := databaseName(cfg.DBName)
	admin := cfg.Clone()
	admin.DBName = ""
	adminDB, err := sql.Open("mysql", admin.FormatDSN())
	if err != nil {
		return "", err
	}
	_, err = adminDB.Exec("CREATE DATABASE IF NOT EXISTS `" + strings.ReplaceAll(name, "`", "``") + "`")
	adminDB.Close()
	if err != nil {
		return "", err
	}

	target := cfg.Clone()
	target.DBName = name
	dsn := target.FormatDSN()
	_ = os.Remove(KeysPath(dsn))
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return "", err
	}
	defer db.Close()
	for _, table := range tableOrder {
		if _, err := db.Exec("DELETE FROM `" + table + "`"); err != nil {
			var me *mysql.MySQLError
			if errors.As(err, &me) && me.Number == 1146 {
				// The schema has not been created yet.
				continue
			}
			return "", fmt.Errorf("clear %s: %w", table, err)
		}
	}
	return dsn, nil
}

// Separate returns a DSN for an extra, empty database in the same test
// process. Scenarios that start a second server with its own state DSN use
// it. The database is dropped first, so the scenario starts clean.
func Separate(t testing.TB, suffix string) string {
	t.Helper()
	cfg, err := baseConfig()
	if err != nil {
		t.Fatalf("prepare separate test database: %v", err)
	}
	name := databaseName(cfg.DBName) + "_" + suffix
	admin := cfg.Clone()
	admin.DBName = ""
	adminDB, err := sql.Open("mysql", admin.FormatDSN())
	if err != nil {
		t.Fatalf("prepare separate test database: %v", err)
	}
	defer adminDB.Close()
	quoted := "`" + strings.ReplaceAll(name, "`", "``") + "`"
	if _, err := adminDB.Exec("DROP DATABASE IF EXISTS " + quoted); err != nil {
		t.Fatalf("prepare separate test database: %v", err)
	}
	target := cfg.Clone()
	target.DBName = name
	return target.FormatDSN()
}

// KeysPath is a sidecar file where tests in internal/platform keep the
// private keys of their projects for one database. It sits in the temp
// directory and is cleared whenever the database is reset.
func KeysPath(dsn string) string {
	sum := sha256.Sum256([]byte(dsn))
	return filepath.Join(os.TempDir(), "tnt-test-keys", hex.EncodeToString(sum[:12])+".json")
}

// Open opens a connection to the test database for a test's direct SQL.
func Open(t testing.TB, dsn string) *sql.DB {
	t.Helper()
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.MultiStatements = true
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	db.SetMaxOpenConns(1)
	return db
}
