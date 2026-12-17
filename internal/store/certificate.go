package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Certificate is a client certificate the platform issued.
type Certificate struct {
	Serial    string
	Project   string
	IssuedAt  string
	ExpiresAt string
	RevokedAt string
}

func (c Certificate) Revoked() bool {
	return c.RevokedAt != ""
}

func (c Certificate) Expired(now time.Time) bool {
	expires, err := time.Parse(time.RFC3339, c.ExpiresAt)
	if err != nil {
		return true
	}
	return !now.Before(expires)
}

const certificateRetention = 24 * time.Hour

// RecordCertificate writes down a certificate the platform just signed.
func (s *Store) RecordCertificate(c Certificate) error {
	if s.db == nil {
		return errNoDatabase
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()

	cutoff := time.Now().UTC().Add(-certificateRetention).Format(time.RFC3339)
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM certificates WHERE expires_at < ?`, cutoff); err != nil {
		return fmt.Errorf("prune the certificates: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO certificates (serial, project_id, issued_at, expires_at, revoked_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON DUPLICATE KEY UPDATE
		   project_id = VALUES(project_id),
		   issued_at = VALUES(issued_at),
		   expires_at = VALUES(expires_at),
		   revoked_at = VALUES(revoked_at)`,
		c.Serial, c.Project, c.IssuedAt, c.ExpiresAt, nullString(c.RevokedAt)); err != nil {
		return fmt.Errorf("write the certificate %s: %w", c.Serial, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("write the certificate %s: %w", c.Serial, err)
	}
	return nil
}

// Certificates returns the certificates recorded for a project, newest first.
func (s *Store) Certificates(project string) []Certificate {
	if s.db == nil {
		return []Certificate{}
	}
	query := `SELECT serial, project_id, issued_at, expires_at, revoked_at FROM certificates`
	args := []any{}
	if project != "" {
		query += ` WHERE project_id = ?`
		args = append(args, project)
	}
	query += ` ORDER BY issued_at DESC`
	rows, err := s.db.QueryContext(context.Background(), query, args...)
	if err != nil {
		s.logf("could not read the certificates: %v", err)
		return []Certificate{}
	}
	defer rows.Close()
	out := []Certificate{}
	for rows.Next() {
		c, err := scanCertificate(rows)
		if err != nil {
			return []Certificate{}
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		s.logf("could not read the certificates: %v", err)
		return []Certificate{}
	}
	return out
}

// RevokeCertificates revokes every certificate the project still holds.
func (s *Store) RevokeCertificates(project string) (int, error) {
	if s.db == nil {
		return 0, errNoDatabase
	}
	now := time.Now().UTC()
	res, err := s.db.ExecContext(context.Background(),
		`UPDATE certificates SET revoked_at = ?
		  WHERE project_id = ? AND (revoked_at IS NULL OR revoked_at = '')
		    AND expires_at > ?`,
		now.Format(time.RFC3339), project, now.Format(time.RFC3339))
	if err != nil {
		return 0, fmt.Errorf("revoke the certificates: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// CertificateStatus reports what the platform knows about a serial number.
func (s *Store) CertificateStatus(serial string) (known, revoked bool) {
	if s.db == nil {
		return false, false
	}
	var revokedAt sql.NullString
	err := s.db.QueryRowContext(context.Background(),
		`SELECT revoked_at FROM certificates WHERE serial = ?`, serial).Scan(&revokedAt)
	if err == sql.ErrNoRows {
		return false, false
	}
	if err != nil {
		s.logf("could not read the certificate %s: %v", serial, err)
		return false, false
	}
	return true, revokedAt.Valid && revokedAt.String != ""
}
