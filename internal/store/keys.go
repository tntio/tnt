package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
)

// InternalKey returns one of the platform's own shared keys.
//
// The gateway and the platform are two processes over one database. The
// key lets the gateway tell the platform that a wake request is its own
// without putting a secret in a config file or on the wire.
//
// A missing key is not an error: the caller says whether it can do
// without one.
func (s *Store) InternalKey(name string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return "", false
	}

	var value string
	err := s.db.QueryRow(`SELECT value FROM internal_keys WHERE name = ?`, name).Scan(&value)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", false
		}
		s.logf("could not read the internal key %s: %v", name, err)
		return "", false
	}
	return value, true
}

// EnsureInternalKey returns a shared key, making one if it is not there.
//
// The platform calls this when it starts. The gateway only reads: a
// gateway may come up before the platform, and then the first wake reads
// the key the platform wrote.
func (s *Store) EnsureInternalKey(name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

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
		`INSERT INTO internal_keys (name, value) VALUES (?, ?)`, name, value); err != nil {
		return "", fmt.Errorf("write the internal key %s: %w", name, err)
	}
	return value, nil
}
