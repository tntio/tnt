package store

// The state file the platform used to keep.
//
// The data lived in one JSON file:
//
//	~/.config/tnt/state.json
//
// It is a database now — one SQLite file, state.db — and the old file is
// read once, when the database is still empty, so that a platform that
// has not moved yet does not lose anything on the way.
//
// The file is left where it is. It is the operator's file, and the
// database is the truth from now on.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// databaseName is what the database is called.
//
// The name is what tells the store that the old file is its business:
// only the default database has an old file next to it.
const databaseName = "state.db"

// legacyName is what the old file was called.
const legacyName = "state.json"

// legacyPath returns the old state file that belongs to the database at
// path.
//
// There is one only for the default database: a file that an operator
// named themselves is theirs, and the store does not go looking for
// another file beside it.
func legacyPath(path string) string {
	if filepath.Base(path) != databaseName {
		return ""
	}
	return filepath.Join(filepath.Dir(path), legacyName)
}

// importLegacy reads the old state file into the database.
//
// It does nothing when the database already holds a project: the
// database is the truth, and a file that is still lying around does not
// change that.
func (s *Store) importLegacy() error {
	if s.db == nil {
		return nil
	}
	path := legacyPath(s.path)
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read the old state file: %w", err)
	}

	var old state
	if err := json.Unmarshal(raw, &old); err != nil {
		return fmt.Errorf("parse the old state file: %w", err)
	}
	if len(old.Projects) == 0 && len(old.Fleets) == 0 && len(old.Boxes) == 0 {
		return nil
	}

	var projects int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM projects`).Scan(&projects); err != nil {
		return fmt.Errorf("look at the projects: %w", err)
	}
	if projects > 0 {
		// The database has data of its own: it is the truth.
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("start the import: %w", err)
	}
	defer tx.Rollback()

	if err := importState(tx, old); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("write the import: %w", err)
	}
	s.logf("read %d project(s), %d fleet(s) and %d box(es) out of the old state file",
		len(old.Projects), len(old.Fleets), len(old.Boxes))
	return nil
}

// importState writes everything the old file held into the database.
//
// The rows go in as they are: the old file had no keys and no sequences
// of its own, so the rows keep the numbers they had.
func importState(tx *sql.Tx, old state) error {
	for _, p := range old.Projects {
		if err := insertProject(tx, p); err != nil {
			return err
		}
	}
	for _, f := range old.Fleets {
		if err := insertFleet(tx, f); err != nil {
			return err
		}
		for _, member := range f.Members {
			if _, err := tx.Exec(
				`INSERT OR IGNORE INTO fleet_members (fleet_id, project_id) VALUES (?, ?)`,
				f.ID, member,
			); err != nil {
				return fmt.Errorf("put the project %s into the fleet %s: %w", member, f.ID, err)
			}
		}
	}
	for _, n := range old.Nodes {
		if err := insertNode(tx, n); err != nil {
			return err
		}
	}
	for _, b := range old.Boxes {
		if err := insertBox(tx, b); err != nil {
			return err
		}
		for i, e := range b.Events {
			if _, err := tx.Exec(
				`INSERT INTO box_events (box_id, seq, at, kind, message) VALUES (?, ?, ?, ?, ?)`,
				b.ID, i, e.At, e.Kind, e.Message,
			); err != nil {
				return fmt.Errorf("write an event of the sandbox %s: %w", b.ID, err)
			}
		}
	}
	for _, p := range old.Publishes {
		if err := insertPublish(tx, p); err != nil {
			return err
		}
	}
	for _, c := range old.Certificates {
		if err := insertCertificate(tx, c); err != nil {
			return err
		}
	}
	for _, c := range old.Connections {
		if err := insertConnection(tx, c); err != nil {
			return err
		}
	}
	return nil
}
