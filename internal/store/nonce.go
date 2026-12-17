package store

import (
	"fmt"
	"time"

	"gitea.com/tnthub/tnt/internal/sign"
)

// ClaimNonce records a nonce and says whether it was new.
func (s *Store) ClaimNonce(projectID, nonce string, at time.Time) (bool, error) {
	if s.db == nil {
		return false, errNoDatabase
	}
	if projectID == "" || nonce == "" {
		return false, nil
	}
	cutoff := at.Add(-sign.ClockSkew).UTC().Format(time.RFC3339)
	if _, err := s.db.Exec(`DELETE FROM request_nonces WHERE at < ?`, cutoff); err != nil {
		return false, fmt.Errorf("prune the nonces: %w", err)
	}
	res, err := s.db.Exec(
		`INSERT IGNORE INTO request_nonces (project_id, nonce, at) VALUES (?, ?, ?)`,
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
