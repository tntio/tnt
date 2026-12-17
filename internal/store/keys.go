package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
)

// InternalKey returns one of the platform's own shared keys.
func (s *Store) InternalKey(name string) (string, bool) {
	if s.db == nil {
		return "", false
	}
	var value string
	err := s.db.QueryRow(`SELECT value FROM internal_keys WHERE name = ?`, name).Scan(&value)
	if err != nil {
		if err != sql.ErrNoRows {
			s.logf("could not read the internal key %s: %v", name, err)
		}
		return "", false
	}
	return value, true
}

// EnsureInternalKey returns a shared key, making one if it is not there.
func (s *Store) EnsureInternalKey(name string) (string, error) {
	if s.db == nil {
		return "", errNoDatabase
	}
	var value string
	err := s.db.QueryRow(`SELECT value FROM internal_keys WHERE name = ?`, name).Scan(&value)
	if err == nil {
		return value, nil
	}
	if err != sql.ErrNoRows {
		return "", fmt.Errorf("read the internal key %s: %w", name, err)
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("make the internal key %s: %w", name, err)
	}
	value = hex.EncodeToString(buf)
	if _, err := s.db.Exec(
		`INSERT IGNORE INTO internal_keys (name, value) VALUES (?, ?)`, name, value); err != nil {
		return "", fmt.Errorf("write the internal key %s: %w", name, err)
	}
	if err := s.db.QueryRow(
		`SELECT value FROM internal_keys WHERE name = ?`, name).Scan(&value); err != nil {
		return "", fmt.Errorf("read the internal key %s: %w", name, err)
	}
	return value, nil
}
