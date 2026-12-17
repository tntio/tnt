package blockstore

import (
	"context"
	"database/sql"
	"time"
)

const gcDeletedKeep = 7 * 24 * time.Hour

// GCLock is a named database advisory lock held on a dedicated connection.
type GCLock struct {
	conn *sql.Conn
	name string
}

// AcquireGCLock tries to take a named advisory lock. The lock is scoped to
// the database cluster and is released by Release or when the connection
// closes.
func (s *MySQL) AcquireGCLock(ctx context.Context, name string, timeoutSeconds int) (*GCLock, bool, error) {
	if timeoutSeconds < 1 {
		// TiDB converts out-of-range timeouts to its one-second minimum.
		timeoutSeconds = 1
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, false, err
	}
	var got sql.NullInt64
	if err := conn.QueryRowContext(ctx, `SELECT GET_LOCK(?, ?)`, name, timeoutSeconds).Scan(&got); err != nil {
		_ = conn.Close()
		return nil, false, err
	}
	if !got.Valid || got.Int64 != 1 {
		_ = conn.Close()
		return nil, false, nil
	}
	return &GCLock{conn: conn, name: name}, true, nil
}

// Release releases the advisory lock and its connection.
func (l *GCLock) Release(ctx context.Context) error {
	if l == nil || l.conn == nil {
		return nil
	}
	var released sql.NullInt64
	err := l.conn.QueryRowContext(ctx, `SELECT RELEASE_LOCK(?)`, l.name).Scan(&released)
	if closeErr := l.conn.Close(); err == nil {
		err = closeErr
	}
	l.conn = nil
	return err
}

// gcStamp is fixed-width so text ordering and scan markers remain exact.
const gcTimeLayout = "2006-01-02T15:04:05.000000000Z"

func gcStamp(t time.Time) string { return t.UTC().Format(gcTimeLayout) }

// RecordGCBatch folds one page of a full object listing into the persistent
// GC marks. Live keys clear stale marks; unreferenced keys are marked with
// the time they were first seen. last_checked_at records that a key was seen
// in this scan so FinishGCScan can identify keys that vanished from the store.
func (s *MySQL) RecordGCBatch(ctx context.Context, liveKeys, garbageKeys []string, now time.Time) error {
	if len(liveKeys) == 0 && len(garbageKeys) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	nowText := gcStamp(now)
	if len(liveKeys) > 0 {
		stmt, err := tx.PrepareContext(ctx, `DELETE FROM block_gc_objects WHERE object_key = ?`)
		if err != nil {
			return err
		}
		for _, key := range liveKeys {
			if _, err := stmt.ExecContext(ctx, key); err != nil {
				stmt.Close()
				return err
			}
		}
		if err := stmt.Close(); err != nil {
			return err
		}
	}
	if len(garbageKeys) > 0 {
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO block_gc_objects
			(object_key, first_unreferenced_at, last_checked_at, status)
			VALUES (?, ?, ?, 'marked')
			ON DUPLICATE KEY UPDATE
				first_unreferenced_at = IF(block_gc_objects.status = 'deleted',
					VALUES(first_unreferenced_at), block_gc_objects.first_unreferenced_at),
				last_checked_at = VALUES(last_checked_at),
				status = 'marked',
				deleted_at = NULL`)
		if err != nil {
			return err
		}
		for _, key := range garbageKeys {
			if _, err := stmt.ExecContext(ctx, key, nowText, nowText); err != nil {
				stmt.Close()
				return err
			}
		}
		if err := stmt.Close(); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// FinishGCScan completes one full listing: keys not seen in this scan are
// recorded as deleted, and old deleted markers are pruned.
func (s *MySQL) FinishGCScan(ctx context.Context, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	nowText := gcStamp(now)
	if _, err := tx.ExecContext(ctx, `UPDATE block_gc_objects SET status = 'deleted',
		deleted_at = ?, last_checked_at = ?
		WHERE status != 'deleted' AND last_checked_at != ?`, nowText, nowText, nowText); err != nil {
		return err
	}
	cutoff := gcStamp(now.Add(-gcDeletedKeep))
	if _, err := tx.ExecContext(ctx, `DELETE FROM block_gc_objects
		WHERE status = 'deleted' AND deleted_at != '' AND deleted_at <= ?`, cutoff); err != nil {
		return err
	}
	return tx.Commit()
}

// ClaimGCDue takes ownership of marked objects.
func (s *MySQL) ClaimGCDue(ctx context.Context, now time.Time, limit int) ([]GCObject, error) {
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
		WHERE status = 'marked'
		ORDER BY first_unreferenced_at, object_key LIMIT ?`, limit)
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
	nowText := gcStamp(now)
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
func (s *MySQL) FinishGCDelete(ctx context.Context, key string, success bool, now time.Time) error {
	nowText := gcStamp(now)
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
