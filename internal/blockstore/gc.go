package blockstore

import (
	"context"
	"time"
)

const gcDeletedKeep = 7 * 24 * time.Hour

// RecordGCScan folds one full object listing into the persistent GC marks.
// Unreferenced objects are marked with the time they were first seen; keys
// that vanished from the store are recorded as deleted.
func (s *SQLite) RecordGCScan(ctx context.Context, present, live map[string]bool, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	nowText := stamp(now)
	rows, err := tx.Query(`SELECT object_key, first_unreferenced_at, last_checked_at, status, COALESCE(deleted_at,'')
		FROM block_gc_objects`)
	if err != nil {
		return err
	}
	existing := map[string]GCObject{}
	for rows.Next() {
		var o GCObject
		if err := rows.Scan(&o.Key, &o.FirstUnreferencedAt, &o.LastCheckedAt, &o.Status, &o.DeletedAt); err != nil {
			rows.Close()
			return err
		}
		existing[o.Key] = o
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for key := range present {
		if live[key] {
			if _, ok := existing[key]; ok {
				if _, err := tx.Exec(`DELETE FROM block_gc_objects WHERE object_key = ?`, key); err != nil {
					return err
				}
			}
			continue
		}
		row, ok := existing[key]
		if !ok || row.Status == "deleted" {
			if _, err := tx.Exec(`INSERT INTO block_gc_objects
				(object_key, first_unreferenced_at, last_checked_at, status)
				VALUES (?, ?, ?, 'marked')
				ON CONFLICT(object_key) DO UPDATE SET
				first_unreferenced_at = excluded.first_unreferenced_at,
				last_checked_at = excluded.last_checked_at,
				status = 'marked', deleted_at = NULL`, key, nowText, nowText); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.Exec(`UPDATE block_gc_objects SET last_checked_at = ?,
			status = CASE WHEN status = 'deleting' THEN 'marked' ELSE status END
			WHERE object_key = ?`, nowText, key); err != nil {
			return err
		}
	}
	for key, row := range existing {
		if _, ok := present[key]; ok {
			continue
		}
		if row.Status == "deleted" {
			continue
		}
		if _, err := tx.Exec(`UPDATE block_gc_objects SET status = 'deleted',
			deleted_at = ?, last_checked_at = ? WHERE object_key = ?`, nowText, nowText, key); err != nil {
			return err
		}
	}
	cutoff := stamp(now.Add(-gcDeletedKeep))
	if _, err := tx.Exec(`DELETE FROM block_gc_objects WHERE status = 'deleted' AND deleted_at != '' AND deleted_at <= ?`, cutoff); err != nil {
		return err
	}
	return tx.Commit()
}

// ClaimGCDue takes ownership of marked objects whose grace period expired.
func (s *SQLite) ClaimGCDue(ctx context.Context, cutoff, now time.Time, limit int) ([]GCObject, error) {
	if limit <= 0 {
		limit = 1000
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT object_key, first_unreferenced_at, last_checked_at, status, COALESCE(deleted_at,'')
		FROM block_gc_objects
		WHERE status = 'marked' AND first_unreferenced_at <= ?
		ORDER BY first_unreferenced_at, object_key LIMIT ?`, stamp(cutoff), limit)
	if err != nil {
		return nil, err
	}
	out := []GCObject{}
	for rows.Next() {
		var o GCObject
		if err := rows.Scan(&o.Key, &o.FirstUnreferencedAt, &o.LastCheckedAt, &o.Status, &o.DeletedAt); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	nowText := stamp(now)
	for i := range out {
		if _, err := tx.ExecContext(ctx, `UPDATE block_gc_objects SET status = 'deleting', last_checked_at = ?
			WHERE object_key = ? AND status = 'marked'`, nowText, out[i].Key); err != nil {
			return nil, err
		}
		out[i].Status = "deleting"
		out[i].LastCheckedAt = nowText
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// FinishGCDelete records the outcome of one object deletion.
func (s *SQLite) FinishGCDelete(ctx context.Context, key string, success bool, now time.Time) error {
	nowText := stamp(now)
	if success {
		_, err := s.db.ExecContext(ctx, `UPDATE block_gc_objects
			SET status = 'deleted', deleted_at = ?, last_checked_at = ?
			WHERE object_key = ?`, nowText, nowText, key)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE block_gc_objects
		SET status = 'marked', last_checked_at = ?
		WHERE object_key = ? AND status = 'deleting'`, nowText, key)
	return err
}
