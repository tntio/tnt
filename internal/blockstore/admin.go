package blockstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
)

// BlockEpochMarkerKey is the S3 object that mirrors the store-wide epoch
// and fence. It lives outside blocks/ so the object sweeper never sees it.
const BlockEpochMarkerKey = "_tnt/block-store-epoch.json"

// EpochMarker is the durable S3 half of the global fence.
type EpochMarker struct {
	Epoch  string `json:"epoch"`
	Fenced bool   `json:"fenced"`
}

// AuditReport is the read-only result of inspecting block metadata and
// the object store.
type AuditReport struct {
	Epoch         string       `json:"epoch"`
	Fenced        bool         `json:"fenced"`
	Marker        *EpochMarker `json:"marker,omitempty"`
	Blocks        int          `json:"blocks"`
	LiveObjects   int          `json:"live_objects"`
	S3Objects     int          `json:"s3_objects"`
	Missing       []string     `json:"missing_objects,omitempty"`
	Orphans       []string     `json:"orphan_objects,omitempty"`
	Staged        int          `json:"staged_objects"`
	Multipart     int          `json:"multipart_uploads"`
	MarkedGC      int          `json:"gc_marked"`
	DeletingGC    int          `json:"gc_deleting"`
	DeletedGC     int          `json:"gc_deleted"`
	Retirements   int          `json:"retirements"`
	PendingRetire int          `json:"pending_retirements"`
	Issues        []string     `json:"issues,omitempty"`
	Clean         bool         `json:"clean"`
	AuditedAt     string       `json:"audited_at"`
}

// RecoveryReport is what a successful store-wide recovery did.
type RecoveryReport struct {
	Epoch          string `json:"epoch"`
	FailedWriters  int    `json:"failed_writers"`
	ClearedReaders int    `json:"cleared_readers"`
	DroppedStaged  int    `json:"dropped_staged"`
	AbortedUploads int    `json:"aborted_uploads"`
	AbortErrors    int    `json:"abort_errors"`
}

func readEpochMarker(ctx context.Context, objects ObjectStore) (EpochMarker, bool, error) {
	raw, err := objects.Get(ctx, BlockEpochMarkerKey)
	if err != nil {
		if IsObjectNotFound(err) {
			return EpochMarker{}, false, nil
		}
		return EpochMarker{}, false, err
	}
	if len(raw) == 0 {
		return EpochMarker{}, false, nil
	}
	var marker EpochMarker
	if err := json.Unmarshal(raw, &marker); err != nil {
		return EpochMarker{}, false, fmt.Errorf("parse block epoch marker: %w", err)
	}
	if marker.Epoch == "" {
		return EpochMarker{}, false, errors.New("block epoch marker has no epoch")
	}
	return marker, true, nil
}

func writeEpochMarker(ctx context.Context, objects ObjectStore, marker EpochMarker) error {
	raw, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	return objects.Put(ctx, BlockEpochMarkerKey, raw)
}

// SyncBlockStoreState reconciles the database epoch/fence with the S3
// marker. A command process and the server call this at startup; a
// mismatch or fenced marker leaves the store fenced until admin recovery.
func SyncBlockStoreState(ctx context.Context, s *SQLite, objects ObjectStore, now time.Time) (StoreState, error) {
	state, err := s.EnsureStoreState(ctx)
	if err != nil {
		return StoreState{}, err
	}
	if objects == nil {
		return state, nil
	}
	marker, found, err := readEpochMarker(ctx, objects)
	if err != nil {
		return StoreState{}, err
	}
	if !found {
		if state.Fenced {
			return state, nil
		}
		if err := writeEpochMarker(ctx, objects, EpochMarker{Epoch: state.Epoch, Fenced: false}); err != nil {
			return StoreState{}, err
		}
		return state, nil
	}
	if !state.Fenced && (marker.Fenced || marker.Epoch != state.Epoch) {
		if marker.Epoch != "" && marker.Epoch != state.Epoch {
			state.Epoch = marker.Epoch
		}
		state.Fenced = true
		state.FencedAt = stamp(now)
		if err := s.SetStoreFence(ctx, state.Epoch, true, state.FencedAt); err != nil {
			return StoreState{}, err
		}
	}
	// If the DB is already fenced, or both sides agree, leave it alone.
	return state, nil
}

// FenceBlockStore closes the store under a fresh epoch. Repeating the
// command while already fenced returns the existing fence epoch.
func FenceBlockStore(ctx context.Context, s *SQLite, objects ObjectStore, now time.Time) (string, error) {
	if objects == nil {
		return "", errors.New("block repository is not configured")
	}
	state, err := s.EnsureStoreState(ctx)
	if err != nil {
		return "", err
	}
	marker, found, err := readEpochMarker(ctx, objects)
	if err != nil {
		return "", err
	}
	if found && marker.Fenced {
		if state.Epoch != marker.Epoch || !state.Fenced {
			_ = s.SetStoreFence(ctx, marker.Epoch, true, stamp(now))
		}
		return marker.Epoch, nil
	}
	epoch, err := randomToken("ep_", 16)
	if err != nil {
		return "", err
	}
	if err := writeEpochMarker(ctx, objects, EpochMarker{Epoch: epoch, Fenced: true}); err != nil {
		return "", err
	}
	if err := s.SetStoreFence(ctx, epoch, true, stamp(now)); err != nil {
		return epoch, err
	}
	return epoch, nil
}

func liveExpectedSizes(ctx context.Context, s *SQLite, block *Block) (map[string]int64, error) {
	snap, err := s.Snapshot(ctx, block.ID)
	if err != nil {
		return nil, err
	}
	expected := map[string]int64{}
	if snap.Head == "" {
		return expected, nil
	}
	if snap.Manifest == nil {
		return nil, fmt.Errorf("block %s has no head manifest", block.Name)
	}
	expected[snap.Head] = snap.Size
	present := map[string]bool{}
	for _, o := range snap.Objects {
		present[o.Key] = true
		expected[o.Key] = o.Size
	}
	for _, e := range snap.Manifest.Extents {
		if e.Zero {
			continue
		}
		if e.Pack == "" || !present[e.Pack] {
			return nil, fmt.Errorf("block %s manifest refers to missing pack %q", block.Name, e.Pack)
		}
	}
	return expected, nil
}

// AuditBlockStore checks the metadata, marker and object inventory
// without changing anything.
func AuditBlockStore(ctx context.Context, s *SQLite, objects ObjectStore, now time.Time) (AuditReport, error) {
	report := AuditReport{AuditedAt: stamp(now)}
	state, err := s.EnsureStoreState(ctx)
	if err != nil {
		return report, err
	}
	report.Epoch, report.Fenced = state.Epoch, state.Fenced
	if objects == nil {
		report.Issues = append(report.Issues, "block repository is not configured")
		return report, nil
	}
	marker, found, err := readEpochMarker(ctx, objects)
	if err != nil {
		report.Issues = append(report.Issues, fmt.Sprintf("epoch marker: %v", err))
	} else if !found {
		report.Issues = append(report.Issues, "epoch marker is missing")
	} else {
		report.Marker = &marker
		if marker.Epoch != state.Epoch || marker.Fenced != state.Fenced {
			report.Issues = append(report.Issues, fmt.Sprintf("marker epoch/fence %s/%t does not match database %s/%t",
				marker.Epoch, marker.Fenced, state.Epoch, state.Fenced))
		}
	}
	blocks, err := s.AllBlocks(ctx)
	if err != nil {
		return report, err
	}
	report.Blocks = len(blocks)
	live, err := s.LiveObjectKeys(ctx)
	if err != nil {
		return report, err
	}
	report.LiveObjects = len(live)
	stagedKeys, err := s.stagedKeys(ctx)
	if err != nil {
		return report, err
	}
	// Verify every block head/object record and HEAD the live objects.
	// A staged object is an upload in progress: it is not required to
	// exist yet, so it is reported in Staged rather than as missing.
	expectedLive := map[string]int64{}
	for i := range blocks {
		b := &blocks[i]
		if b.HeadManifestKey == "" {
			continue
		}
		expected, err := liveExpectedSizes(ctx, s, b)
		if err != nil {
			report.Issues = append(report.Issues, err.Error())
			continue
		}
		for key, size := range expected {
			if prev, ok := expectedLive[key]; !ok || prev == 0 {
				expectedLive[key] = size
			}
		}
	}
	for key := range live {
		if stagedKeys[key] {
			continue
		}
		_, ok := expectedLive[key]
		if !ok {
			// A key may belong only to a reader pin; still require it to exist.
			expectedLive[key] = 0
		}
		got, err := objects.Head(ctx, key)
		if err != nil {
			if IsObjectNotFound(err) {
				report.Missing = append(report.Missing, key)
				continue
			}
			report.Issues = append(report.Issues, fmt.Sprintf("HEAD %s: %v", key, err))
			continue
		}
		if want := expectedLive[key]; want > 0 && got != want {
			report.Issues = append(report.Issues, fmt.Sprintf("object %s has size %d, expected %d", key, got, want))
		}
	}
	keys, err := objects.List(ctx, "blocks/")
	if err != nil {
		report.Issues = append(report.Issues, fmt.Sprintf("list block objects: %v", err))
	} else {
		report.S3Objects = len(keys)
		for _, key := range keys {
			if !live[key] {
				report.Orphans = append(report.Orphans, key)
			}
		}
	}
	staged, err := s.stagedSummary(ctx)
	if err != nil {
		return report, err
	}
	report.Staged = staged
	multipart, err := s.MultipartUploads(ctx)
	if err != nil {
		return report, err
	}
	report.Multipart = len(multipart)
	gc, err := s.ListGCObjects(ctx)
	if err != nil {
		return report, err
	}
	for _, o := range gc {
		switch o.Status {
		case "marked":
			report.MarkedGC++
		case "deleting":
			report.DeletingGC++
		case "deleted":
			report.DeletedGC++
		}
	}
	retirements, err := s.ListRetirements(ctx)
	if err != nil {
		return report, err
	}
	report.Retirements = len(retirements)
	for _, r := range retirements {
		if r.Status != "complete" {
			report.PendingRetire++
		}
	}
	if len(report.Missing) > 0 {
		report.Issues = append(report.Issues, fmt.Sprintf("%d live object(s) are missing", len(report.Missing)))
	}
	report.Clean = len(report.Issues) == 0
	return report, nil
}

func (s *SQLite) stagedSummary(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM block_staged`).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func (s *SQLite) stagedKeys(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT object_key FROM block_staged`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys[key] = true
	}
	return keys, rows.Err()
}

// RecoverBlockStore finishes a recovery epoch created by FenceBlockStore.
// It verifies the epoch marker and every live block before failing writers,
// clearing readers/staged uploads and unfencing the store.
func RecoverBlockStore(ctx context.Context, s *SQLite, objects ObjectStore, epoch string, now time.Time) (RecoveryReport, error) {
	var report RecoveryReport
	report.Epoch = epoch
	if objects == nil {
		return report, errors.New("block repository is not configured")
	}
	state, err := s.EnsureStoreState(ctx)
	if err != nil {
		return report, err
	}
	marker, found, err := readEpochMarker(ctx, objects)
	if err != nil {
		return report, err
	}
	if !found || marker.Epoch != epoch || !marker.Fenced {
		return report, api.NewFault(409, api.CodeBlockConflict,
			"recovery epoch %s does not match the current fence", epoch)
	}
	if state.Epoch != epoch || !state.Fenced {
		return report, api.NewFault(409, api.CodeBlockConflict,
			"the block store is not fenced under epoch %s", epoch)
	}
	// Verify live block objects before releasing the fence.
	blocks, err := s.AllBlocks(ctx)
	if err != nil {
		return report, err
	}
	for i := range blocks {
		b := &blocks[i]
		if b.HeadManifestKey == "" {
			continue
		}
		expected, err := liveExpectedSizes(ctx, s, b)
		if err != nil {
			return report, api.NewFault(409, "block_integrity",
				"block %q is not recoverable: %v", b.Name, err)
		}
		for key, size := range expected {
			got, err := objects.Head(ctx, key)
			if err != nil {
				return report, api.NewFault(409, "block_integrity",
					"block %q is not recoverable: object %q is missing or unreadable: %v", b.Name, key, err)
			}
			if size > 0 && got != size {
				return report, api.NewFault(409, "block_integrity",
					"block %q is not recoverable: object %q has size %d, expected %d", b.Name, key, got, size)
			}
		}
	}
	result, err := s.RecoverStoreState(ctx, epoch, now)
	if err != nil {
		return report, err
	}
	report.FailedWriters = result.FailedWriters
	report.ClearedReaders = result.ClearedReaders
	report.DroppedStaged = result.DroppedStaged
	for _, u := range result.Multipart {
		if err := objects.AbortMultipartUpload(ctx, u.Key, u.UploadID); err != nil {
			report.AbortErrors++
		} else {
			report.AbortedUploads++
		}
	}
	if err := writeEpochMarker(ctx, objects, EpochMarker{Epoch: epoch, Fenced: false}); err != nil {
		// Keep the DB fenced again so the store does not run with a stale
		// marker that still says fenced.
		_ = s.SetStoreFence(ctx, epoch, true, stamp(now))
		return report, fmt.Errorf("write unfenced epoch marker: %w", err)
	}
	return report, nil
}
