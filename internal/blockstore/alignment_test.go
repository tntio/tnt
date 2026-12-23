package blockstore_test

import (
	"context"
	"gitea.com/tnthub/tnt/internal/testdb"
	"strings"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockmanifest"
	"gitea.com/tnthub/tnt/internal/blockstore"
	"gitea.com/tnthub/tnt/internal/sign"
	"gitea.com/tnthub/tnt/internal/store"
)

func openAlignmentStore(t *testing.T) (*blockstore.MySQL, string, string) {
	t.Helper()
	path := testdb.DSN(t)
	st := store.NewStore(path)
	key, err := sign.Generate()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	p, err := st.CreateProject(context.Background(), "main", key.PublicKeyBase64(), "")
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	bs, err := blockstore.Open(path)
	if err != nil {
		t.Fatalf("open blockstore: %v", err)
	}
	attachTestManifestStore(bs)
	t.Cleanup(func() { bs.Close() })
	return bs, path, p.ID
}

func listGC(t *testing.T, bs *blockstore.MySQL) []blockstore.GCObject {
	t.Helper()
	rows, err := bs.DB().Query(`SELECT object_key, first_unreferenced_at, last_checked_at, status, COALESCE(deleted_at,'')
		FROM block_gc_objects ORDER BY object_key`)
	if err != nil {
		t.Fatalf("list gc: %v", err)
	}
	defer rows.Close()
	out := []blockstore.GCObject{}
	for rows.Next() {
		var o blockstore.GCObject
		if err := rows.Scan(&o.Key, &o.FirstUnreferencedAt, &o.LastCheckedAt, &o.Status, &o.DeletedAt); err != nil {
			t.Fatalf("scan gc: %v", err)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list gc: %v", err)
	}
	return out
}

func walkLiveObjectKeys(t *testing.T, bs *blockstore.MySQL) map[string]bool {
	t.Helper()
	keys := map[string]bool{}
	if err := bs.WalkLiveObjectKeys(context.Background(), func(key string) error {
		keys[key] = true
		return nil
	}); err != nil {
		t.Fatalf("WalkLiveObjectKeys: %v", err)
	}
	return keys
}

func recordGCScan(t *testing.T, bs *blockstore.MySQL, present, live map[string]bool, now time.Time) {
	t.Helper()
	liveKeys := []string{}
	garbageKeys := []string{}
	for key := range present {
		if live[key] {
			liveKeys = append(liveKeys, key)
		} else {
			garbageKeys = append(garbageKeys, key)
		}
	}
	if err := bs.RecordGCBatch(context.Background(), liveKeys, garbageKeys, now); err != nil {
		t.Fatalf("record GC batch: %v", err)
	}
	if err := bs.FinishGCScan(context.Background(), now); err != nil {
		t.Fatalf("finish GC scan: %v", err)
	}
}

type committedBlock struct {
	block       blockstore.Block
	writer      string
	ticket      string
	packKey     string
	packData    []byte
	manifestKey string
	manifestRaw []byte
}

func commitTestBlock(t *testing.T, bs *blockstore.MySQL, projectID, name string) committedBlock {
	t.Helper()
	ctx := context.Background()
	const size = int64(1 << 20)
	b, err := bs.Create(ctx, projectID, name, size, api.BlockFSExt4)
	if err != nil {
		t.Fatalf("create block: %v", err)
	}
	lease, err := bs.Claim(ctx, projectID, b.ID, "client_test")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	packKey := "blocks/" + lease.Ticket + "/p1.pack"
	packData := make([]byte, api.BlockExtentSize)
	packData[0] = 0x42
	extents := []api.BlockExtent{{Start: 0, Length: api.BlockExtentSize, Pack: packKey, Offset: 0}}
	manifestKey, raw := stageVersion(t, bs, b.ID, lease.Writer, lease.Ticket, "m1", size, extents, map[string][]byte{packKey: packData})
	staged, err := bs.Staged(ctx, b.ID, lease.Ticket)
	if err != nil {
		t.Fatalf("staged: %v", err)
	}
	if _, err := bs.Commit(ctx, b.ID, lease.Writer, lease.Ticket, "", manifestKey, int64(len(raw)), raw, staged); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return committedBlock{
		block: b, writer: lease.Writer, ticket: lease.Ticket,
		packKey: packKey, packData: packData, manifestKey: manifestKey, manifestRaw: raw,
	}
}

func TestGCLockIsExclusiveAcrossConnections(t *testing.T) {
	ctx := context.Background()
	bs, dsn, _ := openAlignmentStore(t)
	other, err := blockstore.Open(dsn)
	if err != nil {
		t.Fatalf("open second store: %v", err)
	}
	defer other.Close()

	first, ok, err := bs.AcquireGCLock(ctx, "tnt:test-gc-lock", 1)
	if err != nil || !ok {
		t.Fatalf("acquire first lock = %v, %v", ok, err)
	}
	second, ok, err := other.AcquireGCLock(ctx, "tnt:test-gc-lock", 1)
	if err != nil {
		t.Fatalf("acquire second lock: %v", err)
	}
	if ok {
		_ = second.Release(ctx)
		t.Fatal("second connection acquired a held GC lock")
	}
	if err := first.Release(ctx); err != nil {
		t.Fatalf("release first lock: %v", err)
	}
	third, ok, err := other.AcquireGCLock(ctx, "tnt:test-gc-lock", 1)
	if err != nil || !ok {
		t.Fatalf("acquire after release = %v, %v", ok, err)
	}
	if err := third.Release(ctx); err != nil {
		t.Fatalf("release third lock: %v", err)
	}
}

func TestResizeBlock(t *testing.T) {
	ctx := context.Background()
	bs, _, projectID := openAlignmentStore(t)
	b, err := bs.Create(ctx, projectID, "data", 1<<20, api.BlockFSExt4)
	if err != nil {
		t.Fatalf("create block: %v", err)
	}

	if _, err := bs.Resize(ctx, projectID, b.ID, 512<<10); err == nil || !strings.Contains(err.Error(), "cannot shrink") {
		t.Fatalf("shrink error = %v, want cannot shrink", err)
	}

	lease, err := bs.Claim(ctx, projectID, b.ID, "w1")
	if err != nil {
		t.Fatalf("claim block: %v", err)
	}
	if _, err := bs.Resize(ctx, projectID, b.ID, 2<<20); err == nil || !strings.Contains(err.Error(), "attached") {
		t.Fatalf("resize attached error = %v, want attached", err)
	}
	if err := bs.Release(ctx, b.ID, lease.Writer, lease.Ticket); err != nil {
		t.Fatalf("release writer: %v", err)
	}

	const head = "blocks/t1/old.manifest"
	if _, err := bs.DB().Exec(`UPDATE blocks SET head_manifest_key = ? WHERE id = ?`, head, b.ID); err != nil {
		t.Fatalf("set head: %v", err)
	}
	grown, err := bs.Resize(ctx, projectID, b.ID, 2<<20)
	if err != nil {
		t.Fatalf("resize block: %v", err)
	}
	if grown.SizeBytes != 2<<20 || grown.HeadManifestKey != head {
		t.Fatalf("resized block = %+v, want size 2M and the head %s kept", grown, head)
	}

	// Growing again still only moves the size: the head is left alone.
	grown, err = bs.Resize(ctx, projectID, b.ID, 3<<20)
	if err != nil {
		t.Fatalf("second resize: %v", err)
	}
	if grown.SizeBytes != 3<<20 || grown.HeadManifestKey != head {
		t.Fatalf("resized block = %+v, want size 3M and the head %s kept", grown, head)
	}

	// Resizing to the current size changes nothing.
	same, err := bs.Resize(ctx, projectID, b.ID, 3<<20)
	if err != nil {
		t.Fatalf("same-size resize: %v", err)
	}
	if same.SizeBytes != 3<<20 || same.HeadManifestKey != head {
		t.Fatalf("same-size resize = %+v, want size 3M and the head %s kept", same, head)
	}
}

// TestCommitAfterResizeKeepsHeadSizeRules covers a block that was resized
// but whose filesystem has not been grown yet: its checkpoints may still
// describe the old size, may name the new size once the grow is published,
// and may never shrink the head or exceed the block.
func TestCommitAfterResizeKeepsHeadSizeRules(t *testing.T) {
	ctx := context.Background()
	bs, _, projectID := openAlignmentStore(t)
	cb := commitTestBlock(t, bs, projectID, "data")
	if err := bs.Release(ctx, cb.block.ID, cb.writer, cb.ticket); err != nil {
		t.Fatalf("release: %v", err)
	}
	if _, err := bs.Resize(ctx, projectID, cb.block.ID, 2<<20); err != nil {
		t.Fatalf("resize: %v", err)
	}

	lease, err := bs.Claim(ctx, projectID, cb.block.ID, "client_resized")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	extents := []api.BlockExtent{{Start: 0, Length: api.BlockExtentSize, Pack: cb.packKey, Offset: 0}}
	commit := func(tag string, size int64, expectedHead string) error {
		t.Helper()
		key, raw := stageVersion(t, bs, cb.block.ID, lease.Writer, lease.Ticket, tag, size, extents, nil)
		staged, err := bs.Staged(ctx, cb.block.ID, lease.Ticket)
		if err != nil {
			t.Fatalf("staged: %v", err)
		}
		_, err = bs.Commit(ctx, cb.block.ID, lease.Writer, lease.Ticket, expectedHead, key, int64(len(raw)), raw, staged)
		return err
	}

	if err := commit("m2", 1<<20, cb.manifestKey); err != nil {
		t.Fatalf("commit at the old size after resize: %v", err)
	}
	if err := commit("m3", 2<<20, "blocks/"+lease.Ticket+"/m2.manifest"); err != nil {
		t.Fatalf("commit at the grown size: %v", err)
	}
	head := "blocks/" + lease.Ticket + "/m3.manifest"

	if err := commit("m4", 512<<10, head); err == nil || !strings.Contains(err.Error(), "smaller than the current head size") {
		t.Fatalf("shrinking commit error = %v, want smaller than the current head size", err)
	}
	if err := commit("m5", 4<<20, head); err == nil || !strings.Contains(err.Error(), "exceeds the block size") {
		t.Fatalf("oversized commit error = %v, want exceeds the block size", err)
	}
	got, err := bs.Get(ctx, cb.block.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.HeadManifestKey != head {
		t.Fatalf("head = %q, want %q", got.HeadManifestKey, head)
	}
}

func TestGCPersistenceAndDeletion(t *testing.T) {
	ctx := context.Background()
	bs, path, projectID := openAlignmentStore(t)
	cb := commitTestBlock(t, bs, projectID, "data")
	if err := bs.Release(ctx, cb.block.ID, cb.writer, cb.ticket); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := bs.Delete(ctx, projectID, true, cb.block.ID); err != nil {
		t.Fatalf("delete block: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	present := map[string]bool{cb.packKey: true, cb.manifestKey: true}
	live := map[string]bool{}
	recordGCScan(t, bs, present, live, now)
	// The mark survives a close/reopen of the metadata database.
	if err := bs.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	reopened, err := blockstore.Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	bs = reopened
	defer bs.Close()
	gc := listGC(t, bs)
	if len(gc) != 2 || gc[0].Status != "marked" || gc[1].Status != "marked" {
		t.Fatalf("gc marks after reopen = %+v", gc)
	}
	firstUnref := gc[0].FirstUnreferencedAt

	recordGCScan(t, bs, present, live, now.Add(time.Second))
	gc = listGC(t, bs)
	for _, o := range gc {
		if o.FirstUnreferencedAt != firstUnref {
			t.Fatalf("first_unreferenced_at changed from %s to %s", firstUnref, o.FirstUnreferencedAt)
		}
	}
	due, err := bs.ClaimGCDue(ctx, now.Add(time.Second), 100)
	if err != nil || len(due) != 2 {
		t.Fatalf("claim marked = %+v, %v; want 2", due, err)
	}
	if err := bs.FinishGCDelete(ctx, due[0].Key, false, now.Add(2*time.Second)); err != nil {
		t.Fatalf("finish failed delete: %v", err)
	}
	if err := bs.FinishGCDelete(ctx, due[1].Key, true, now.Add(2*time.Second)); err != nil {
		t.Fatalf("finish delete: %v", err)
	}
	// The failed key goes back to marked and is claimed again; the
	// successful key is deleted and not claimed again.
	again, err := bs.ClaimGCDue(ctx, now.Add(3*time.Second), 100)
	if err != nil || len(again) != 1 || again[0].Key != due[0].Key {
		t.Fatalf("reclaim = %+v, %v; want only %s", again, err, due[0].Key)
	}
	if err := bs.FinishGCDelete(ctx, again[0].Key, true, now.Add(3*time.Second)); err != nil {
		t.Fatalf("finish retried delete: %v", err)
	}
	// Deleted markers remain proof across a later scan that no longer lists
	// the objects.
	recordGCScan(t, bs, map[string]bool{}, live, now.Add(4*time.Second))
	all := listGC(t, bs)
	for _, o := range all {
		if o.Status != "deleted" {
			t.Fatalf("deleted ge marker changed status: %+v", o)
		}
	}

	// Deleted markers are pruned after the retention horizon.
	recordGCScan(t, bs, map[string]bool{}, live, now.Add(8*24*time.Hour))
	all = listGC(t, bs)
	if len(all) != 0 {
		t.Fatalf("old deleted gc markers remain: %+v", all)
	}
}

func TestReaderPinSurvivesBlockDelete(t *testing.T) {
	ctx := context.Background()
	bs, _, projectID := openAlignmentStore(t)
	cb := commitTestBlock(t, bs, projectID, "data")
	reader, err := bs.OpenReader(ctx, cb.block.ID, projectID, time.Minute)
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	if err := bs.Release(ctx, cb.block.ID, cb.writer, cb.ticket); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := bs.Delete(ctx, projectID, true, cb.block.ID); err != nil {
		t.Fatalf("delete block: %v", err)
	}
	got, err := bs.Reader(ctx, cb.block.ID, reader.ID)
	if err != nil || got.ProjectID != projectID {
		t.Fatalf("reader after block delete = %+v, %v", got, err)
	}
	refreshed, err := bs.RefreshReader(ctx, cb.block.ID, reader.ID, time.Minute)
	if err != nil {
		t.Fatalf("refresh after block delete: %v", err)
	}
	if refreshed.Manifest == nil || len(refreshed.Objects) != 1 || refreshed.Objects[0].Key != cb.packKey {
		t.Fatalf("refreshed reader = %+v", refreshed)
	}
	live := walkLiveObjectKeys(t, bs)
	if !live[cb.packKey] || !live[cb.manifestKey] {
		t.Fatalf("reader pin does not keep manifest and pack live: %v", live)
	}
	present := map[string]bool{cb.packKey: true, cb.manifestKey: true}
	now := time.Now().UTC()
	recordGCScan(t, bs, present, live, now)
	if gc := listGC(t, bs); len(gc) != 0 {
		t.Fatalf("live pinned objects were marked for gc: %+v", gc)
	}
	if err := bs.ReleaseReader(ctx, cb.block.ID, reader.ID); err != nil {
		t.Fatalf("release reader: %v", err)
	}
	live = walkLiveObjectKeys(t, bs)
	if len(live) != 0 {
		t.Fatalf("live keys after reader release = %v", live)
	}
	recordGCScan(t, bs, present, live, now.Add(time.Second))
	due, err := bs.ClaimGCDue(ctx, now.Add(2*time.Second), 100)
	if err != nil || len(due) != 2 {
		t.Fatalf("claim after reader release = %d, %v", len(due), err)
	}
	for _, o := range due {
		if err := bs.FinishGCDelete(ctx, o.Key, true, now.Add(2*time.Second)); err != nil {
			t.Fatalf("finish gc: %v", err)
		}
	}
}

func TestCommitValidationRejectsInvalidManifest(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		mut  func(*api.BlockManifest, string)
		size int64
		raw  []byte
	}{
		{name: "size mismatch", mut: func(m *api.BlockManifest, _ string) { m.Size += api.BlockExtentSize }},
		{name: "fs mismatch", mut: func(m *api.BlockManifest, _ string) { m.FS = api.BlockFSXFS }},
		{name: "zero length", mut: func(m *api.BlockManifest, p string) {
			m.Extents = []api.BlockExtent{{Start: 0, Length: 0, Pack: p, Offset: 0}}
		}},
		{name: "overlapping extents", mut: func(m *api.BlockManifest, p string) {
			m.Extents = []api.BlockExtent{
				{Start: 0, Length: api.BlockExtentSize, Pack: p, Offset: 0},
				{Start: 0, Length: api.BlockExtentSize, Pack: p, Offset: 0},
			}
		}},
		{name: "extent beyond block", mut: func(m *api.BlockManifest, p string) {
			m.Extents = []api.BlockExtent{{Start: m.Size, Length: api.BlockExtentSize, Pack: p, Offset: 0}}
		}},
		{name: "unstaged pack", mut: func(_ *api.BlockManifest, _ string) {
			// filled below with a key that was never staged
		}},
		{name: "offset beyond pack", mut: func(m *api.BlockManifest, p string) {
			m.Extents = []api.BlockExtent{{Start: 0, Length: api.BlockExtentSize, Pack: p, Offset: api.BlockExtentSize}}
		}},
		{name: "manifest size mismatch", mut: func(*api.BlockManifest, string) {}, size: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bs, _, projectID := openAlignmentStore(t)
			const size = int64(1 << 20)
			b, err := bs.Create(ctx, projectID, "data", size, api.BlockFSExt4)
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			lease, err := bs.Claim(ctx, projectID, b.ID, "client_test")
			if err != nil {
				t.Fatalf("claim: %v", err)
			}
			packKey := "blocks/" + lease.Ticket + "/p1.pack"
			packData := make([]byte, api.BlockExtentSize)
			packData[0] = 1
			m := api.BlockManifest{Size: size, FS: api.BlockFSExt4, Extents: []api.BlockExtent{{
				Start: 0, Length: api.BlockExtentSize, Pack: packKey, Offset: 0,
			}}}
			tc.mut(&m, packKey)
			if tc.name == "unstaged pack" {
				m.Extents[0].Pack = "blocks/" + lease.Ticket + "/missing.pack"
			}
			raw, err := blockmanifest.Encode(&m)
			if err != nil {
				t.Fatalf("encode manifest: %v", err)
			}
			manifestKey := "blocks/" + lease.Ticket + "/m1.manifest"
			objs := []api.BlockObject{
				{Key: packKey, Size: int64(len(packData))},
				{Key: manifestKey, Size: int64(len(raw))},
			}
			if _, err := bs.Stage(ctx, b.ID, lease.Writer, lease.Ticket, objs); err != nil {
				t.Fatalf("stage: %v", err)
			}
			staged, _ := bs.Staged(ctx, b.ID, lease.Ticket)
			sizeArg := int64(len(raw))
			if tc.size != 0 {
				sizeArg = tc.size
			}
			if _, err := bs.Commit(ctx, b.ID, lease.Writer, lease.Ticket, "", manifestKey, sizeArg, raw, staged); err == nil {
				t.Fatalf("invalid manifest was committed")
			}
			got, err := bs.Get(ctx, b.ID)
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			if got.HeadManifestKey != "" {
				t.Fatalf("head changed on failed commit: %q", got.HeadManifestKey)
			}
		})
	}
}
