package store

// The nonces that have been used.
//
// A request carries a nonce, and the platform refuses one it has seen
// before: that is what makes a signature single use. A signature that
// could be sent again is not a signature at all — it is a password that
// never changes.
//
// The nonces are in the database and not in memory. That way a platform
// that is restarted does not accept a request it has already seen, and
// the platform and the gateway — two processes with the same file open —
// agree on what has been used.

import (
	"fmt"
	"time"

	"gitea.com/tnthub/tnt/internal/sign"
)

// ClaimNonce records a nonce and says whether it was new.
//
// It is false when the nonce has been seen before: the request is a copy
// of one that already happened.
//
// The nonce is only spent once the request is known to be genuine — the
// caller checks the signature first — so nobody can burn a project's
// nonces with made up requests.
func (s *Store) ClaimNonce(projectID, nonce string, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return false, errNoDatabase
	}
	if projectID == "" || nonce == "" {
		return false, nil
	}

	// The old ones are of no use any more: a signature that old is
	// refused anyway, so a nonce that belongs to one is free to be used.
	cutoff := at.Add(-sign.ClockSkew).UTC().Format(time.RFC3339)
	if _, err := s.db.Exec(`DELETE FROM request_nonces WHERE at < ?`, cutoff); err != nil {
		return false, fmt.Errorf("prune the nonces: %w", err)
	}

	// The database refuses a nonce it already has, and says so by not
	// writing a row: that is the whole of "this request has been made
	// before".
	res, err := s.db.Exec(
		`INSERT INTO request_nonces (project_id, nonce, at) VALUES (?, ?, ?)
		 ON CONFLICT (project_id, nonce) DO NOTHING`,
		projectID, nonce, at.UTC().Format(time.RFC3339),
	)
	if err != nil {
		return false, fmt.Errorf("record the nonce: %w", err)
	}

	written, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("record the nonce: %w", err)
	}
	return written > 0, nil
}
