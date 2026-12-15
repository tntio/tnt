package blockstore

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
)

const (
	metaEpoch     = "epoch"
	metaFenced    = "fenced"
	metaFencedAt  = "fenced_at"
	metaGCListAt  = "gc_last_list_at"
	gcDeletedKeep = 7 * 24 * time.Hour
)

func metaStringTx(tx *sql.Tx, name string) (string, error) {
	var value string
	err := tx.QueryRow(`SELECT value FROM block_store_meta WHERE name = ?`, name).Scan(&value)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return value, err
}

func setMetaTx(tx *sql.Tx, name, value string) error {
	_, err := tx.Exec(`INSERT INTO block_store_meta (name, value) VALUES (?, ?)
		ON CONFLICT(name) DO UPDATE SET value = excluded.value`, name, value)
	return err
}

func (s *SQLite) storeStateTx(tx *sql.Tx) (StoreState, error) {
	epoch, err := metaStringTx(tx, metaEpoch)
	if err != nil {
		return StoreState{}, err
	}
	fenced, err := metaStringTx(tx, metaFenced)
	if err != nil {
		return StoreState{}, err
	}
	fencedAt, err := metaStringTx(tx, metaFencedAt)
	if err != nil {
		return StoreState{}, err
	}
	return StoreState{Epoch: epoch, Fenced: fenced == "1", FencedAt: fencedAt}, nil
}

// EnsureStoreState initializes the store-wide epoch on first use.
func (s *SQLite) EnsureStoreState(ctx context.Context) (StoreState, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return StoreState{}, err
	}
	defer tx.Rollback()
	state, err := s.storeStateTx(tx)
	if err != nil {
		return StoreState{}, err
	}
	if state.Epoch == "" {
		state.Epoch, err = randomToken("ep_", 16)
		if err != nil {
			return StoreState{}, err
		}
		if err := setMetaTx(tx, metaEpoch, state.Epoch); err != nil {
			return StoreState{}, err
		}
		if err := setMetaTx(tx, metaFenced, "0"); err != nil {
			return StoreState{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return StoreState{}, err
	}
	return state, nil
}

// StoreState reads the store-wide epoch and fence.
func (s *SQLite) StoreState(ctx context.Context) (StoreState, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return StoreState{}, err
	}
	defer tx.Rollback()
	return s.storeStateTx(tx)
}

// SetStoreFence records a fence state and epoch.
func (s *SQLite) SetStoreFence(ctx context.Context, epoch string, fenced bool, fencedAt string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if epoch != "" {
		if err := setMetaTx(tx, metaEpoch, epoch); err != nil {
			return err
		}
	}
	flag := "0"
	if fenced {
		flag = "1"
	}
	if err := setMetaTx(tx, metaFenced, flag); err != nil {
		return err
	}
	if err := setMetaTx(tx, metaFencedAt, fencedAt); err != nil {
		return err
	}
	return tx.Commit()
}

// GetMeta reads one store-wide metadata value.
func (s *SQLite) GetMeta(ctx context.Context, name string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM block_store_meta WHERE name = ?`, name).Scan(&value)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return value, err
}

// SetMeta writes one store-wide metadata value.
func (s *SQLite) SetMeta(ctx context.Context, name, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO block_store_meta (name, value) VALUES (?, ?)
		ON CONFLICT(name) DO UPDATE SET value = excluded.value`, name, value)
	return err
}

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

// ListGCObjects returns every persistent GC entry.
func (s *SQLite) ListGCObjects(ctx context.Context) ([]GCObject, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT object_key, first_unreferenced_at, last_checked_at, status, COALESCE(deleted_at,'')
		FROM block_gc_objects ORDER BY object_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GCObject{}
	for rows.Next() {
		var o GCObject
		if err := rows.Scan(&o.Key, &o.FirstUnreferencedAt, &o.LastCheckedAt, &o.Status, &o.DeletedAt); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// RefreshRetirements marks pending retirements complete once none of their
// candidate keys is still live or awaiting deletion.
func (s *SQLite) RefreshRetirements(ctx context.Context, live map[string]bool, now time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id FROM block_retirements WHERE status = 'pending' ORDER BY deleted_at, id`)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	completed := 0
	for _, id := range ids {
		keyRows, err := tx.QueryContext(ctx, `SELECT object_key FROM block_retirement_objects WHERE retirement_id = ?`, id)
		if err != nil {
			return 0, err
		}
		blocked := false
		for keyRows.Next() {
			var key string
			if err := keyRows.Scan(&key); err != nil {
				keyRows.Close()
				return 0, err
			}
			if live[key] {
				blocked = true
				continue
			}
			var gcActive int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM block_gc_objects
				WHERE object_key = ? AND status != 'deleted'`, key).Scan(&gcActive); err != nil {
				keyRows.Close()
				return 0, err
			}
			if gcActive != 0 {
				blocked = true
			}
		}
		if err := keyRows.Err(); err != nil {
			keyRows.Close()
			return 0, err
		}
		keyRows.Close()
		if blocked {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE block_retirements SET status = 'complete', completed_at = ?
			WHERE id = ? AND status = 'pending'`, stamp(now), id); err != nil {
			return 0, err
		}
		completed++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return completed, nil
}

// ListRetirements returns all retirement records with their candidate keys.
func (s *SQLite) ListRetirements(ctx context.Context) ([]Retirement, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, block_id, block_name, project_id, deleted_at, status, COALESCE(completed_at,'')
		FROM block_retirements ORDER BY deleted_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Retirement{}
	for rows.Next() {
		var r Retirement
		if err := rows.Scan(&r.ID, &r.BlockID, &r.BlockName, &r.ProjectID, &r.DeletedAt, &r.Status, &r.CompletedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range out {
		keyRows, err := s.db.QueryContext(ctx, `SELECT object_key FROM block_retirement_objects
			WHERE retirement_id = ? ORDER BY object_key`, out[i].ID)
		if err != nil {
			return nil, err
		}
		keys := []string{}
		for keyRows.Next() {
			var key string
			if err := keyRows.Scan(&key); err != nil {
				keyRows.Close()
				return nil, err
			}
			keys = append(keys, key)
		}
		if err := keyRows.Err(); err != nil {
			keyRows.Close()
			return nil, err
		}
		keyRows.Close()
		out[i].Objects = keys
	}
	return out, nil
}

// RecoverStoreState performs the metadata half of a store-wide recovery:
// it fences every active writer, drops staged uploads and reader pins, and
// clears the global fence under the given epoch. Callers verify the S3
// marker and object integrity first.
func (s *SQLite) RecoverStoreState(ctx context.Context, epoch string, now time.Time) (GlobalRecoverResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return GlobalRecoverResult{}, err
	}
	defer tx.Rollback()
	state, err := s.storeStateTx(tx)
	if err != nil {
		return GlobalRecoverResult{}, err
	}
	if state.Epoch != epoch || !state.Fenced {
		return GlobalRecoverResult{}, api.NewFault(409, api.CodeBlockConflict,
			"the block store is not fenced under epoch %s", epoch)
	}
	var out GlobalRecoverResult
	// Collect pending multipart uploads before their staging rows disappear.
	upRows, err := tx.QueryContext(ctx, `SELECT block_id, ticket, object_key, upload_id, part_size
		FROM block_staged WHERE mode = 'multipart' AND upload_id != ''`)
	if err != nil {
		return GlobalRecoverResult{}, err
	}
	for upRows.Next() {
		var u MultipartUpload
		if err := upRows.Scan(&u.BlockID, &u.Ticket, &u.Key, &u.UploadID, &u.PartSize); err != nil {
			upRows.Close()
			return GlobalRecoverResult{}, err
		}
		out.Multipart = append(out.Multipart, u)
	}
	if err := upRows.Err(); err != nil {
		upRows.Close()
		return GlobalRecoverResult{}, err
	}
	upRows.Close()

	stRows, err := tx.QueryContext(ctx, `SELECT id, writer_id, ticket FROM blocks WHERE writer_id != ''`)
	if err != nil {
		return GlobalRecoverResult{}, err
	}
	type active struct{ id, writer, ticket string }
	var writers []active
	for stRows.Next() {
		var a active
		if err := stRows.Scan(&a.id, &a.writer, &a.ticket); err != nil {
			stRows.Close()
			return GlobalRecoverResult{}, err
		}
		writers = append(writers, a)
	}
	if err := stRows.Err(); err != nil {
		stRows.Close()
		return GlobalRecoverResult{}, err
	}
	stRows.Close()
	nowText := stamp(now)
	for _, a := range writers {
		if _, err := tx.ExecContext(ctx, `UPDATE blocks SET state = ?, writer_id = '', ticket = '',
			lease_expires_at = NULL, lease_epoch = lease_epoch + 1,
			failed_writer_id = ?, failed_ticket = ?, failed_at = ?, failed_reason = 'global recovery'
			WHERE id = ?`, api.BlockStateDetached, a.writer, a.ticket, nowText, a.id); err != nil {
			return GlobalRecoverResult{}, err
		}
	}
	out.FailedWriters = len(writers)

	readerRes, err := tx.ExecContext(ctx, `DELETE FROM block_readers`)
	if err != nil {
		return GlobalRecoverResult{}, err
	}
	if n, _ := readerRes.RowsAffected(); n > 0 {
		out.ClearedReaders = int(n)
	}
	stagedRes, err := tx.ExecContext(ctx, `DELETE FROM block_staged`)
	if err != nil {
		return GlobalRecoverResult{}, err
	}
	if n, _ := stagedRes.RowsAffected(); n > 0 {
		out.DroppedStaged = int(n)
	}
	if err := setMetaTx(tx, metaEpoch, epoch); err != nil {
		return GlobalRecoverResult{}, err
	}
	if err := setMetaTx(tx, metaFenced, "0"); err != nil {
		return GlobalRecoverResult{}, err
	}
	if err := setMetaTx(tx, metaFencedAt, ""); err != nil {
		return GlobalRecoverResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return GlobalRecoverResult{}, fmt.Errorf("commit store recovery: %w", err)
	}
	return out, nil
}
