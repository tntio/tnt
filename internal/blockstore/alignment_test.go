package blockstore_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockstore"
	"gitea.com/tnthub/tnt/internal/sign"
	"gitea.com/tnthub/tnt/internal/store"
)

func openAlignmentStore(t *testing.T) (*blockstore.SQLite, string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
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

func listGC(t *testing.T, bs *blockstore.SQLite) []blockstore.GCObject {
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

type committedBlock struct {
	block       blockstore.Block
	writer      string
	ticket      string
	packKey     string
	packData    []byte
	manifestKey string
	manifestRaw []byte
	manifestSHA string
}

func commitTestBlock(t *testing.T, bs *blockstore.SQLite, projectID, name string) committedBlock {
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
	extents := []api.BlockExtent{{Start: 0, Length: api.BlockExtentSize, Pack: packKey, Offset: 0, SHA256: sum(packData)}}
	manifestKey, raw, sha := stageVersion(t, bs, b.ID, lease.Writer, lease.Ticket, "m1", size, extents, map[string][]byte{packKey: packData})
	staged, err := bs.Staged(ctx, b.ID, lease.Ticket)
	if err != nil {
		t.Fatalf("staged: %v", err)
	}
	if _, err := bs.Commit(ctx, b.ID, lease.Writer, lease.Ticket, "", manifestKey, int64(len(raw)), sha, raw, staged); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return committedBlock{
		block: b, writer: lease.Writer, ticket: lease.Ticket,
		packKey: packKey, packData: packData, manifestKey: manifestKey, manifestRaw: raw, manifestSHA: sha,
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
	if err := bs.RecordGCScan(ctx, present, live, now); err != nil {
		t.Fatalf("record scan: %v", err)
	}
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

	if err := bs.RecordGCScan(ctx, present, live, now.Add(time.Second)); err != nil {
		t.Fatalf("reward scan: %v", err)
	}
	gc = listGC(t, bs)
	for _, o := range gc {
		if o.FirstUnreferencedAt != firstUnref {
			t.Fatalf("first_unreferenced_at changed from %s to %s", firstUnref, o.FirstUnreferencedAt)
		}
	}
	if due, err := bs.ClaimGCDue(ctx, now.Add(-time.Second), now, 100); err != nil || len(due) != 0 {
		t.Fatalf("claim before grace = %v, %v; want none", due, err)
	}
	due, err := bs.ClaimGCDue(ctx, now.Add(time.Second), now.Add(time.Second), 100)
	if err != nil || len(due) != 2 {
		t.Fatalf("claim due = %+v, %v; want 2", due, err)
	}
	if err := bs.FinishGCDelete(ctx, due[0].Key, false, now.Add(2*time.Second)); err != nil {
		t.Fatalf("finish failed delete: %v", err)
	}
	if err := bs.FinishGCDelete(ctx, due[1].Key, true, now.Add(2*time.Second)); err != nil {
		t.Fatalf("finish delete: %v", err)
	}
	// The failed key goes back to marked and is claimed again; the
	// successful key is deleted and not claimed again.
	again, err := bs.ClaimGCDue(ctx, now.Add(3*time.Second), now.Add(3*time.Second), 100)
	if err != nil || len(again) != 1 || again[0].Key != due[0].Key {
		t.Fatalf("reclaim = %+v, %v; want only %s", again, err, due[0].Key)
	}
	if err := bs.FinishGCDelete(ctx, again[0].Key, true, now.Add(3*time.Second)); err != nil {
		t.Fatalf("finish retried delete: %v", err)
	}
	// Deleted markers remain proof across a later scan that no longer lists
	// the objects.
	if err := bs.RecordGCScan(ctx, map[string]bool{}, live, now.Add(4*time.Second)); err != nil {
		t.Fatalf("second scan: %v", err)
	}
	all := listGC(t, bs)
	for _, o := range all {
		if o.Status != "deleted" {
			t.Fatalf("deleted ge marker changed status: %+v", o)
		}
	}

	// Deleted markers are pruned after the retention horizon.
	if err := bs.RecordGCScan(ctx, map[string]bool{}, live, now.Add(8*24*time.Hour)); err != nil {
		t.Fatalf("late scan: %v", err)
	}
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
	live, err := bs.LiveObjectKeys(ctx)
	if err != nil {
		t.Fatalf("live keys: %v", err)
	}
	if !live[cb.packKey] || !live[cb.manifestKey] {
		t.Fatalf("reader pin does not keep manifest and pack live: %v", live)
	}
	if n, err := bs.PruneManifests(ctx); err != nil || n != 0 {
		t.Fatalf("PruneManifests with reader = %d, %v; want 0", n, err)
	}
	present := map[string]bool{cb.packKey: true, cb.manifestKey: true}
	now := time.Now().UTC()
	if err := bs.RecordGCScan(ctx, present, live, now); err != nil {
		t.Fatalf("record scan: %v", err)
	}
	if gc := listGC(t, bs); len(gc) != 0 {
		t.Fatalf("live pinned objects were marked for gc: %+v", gc)
	}
	if err := bs.ReleaseReader(ctx, cb.block.ID, reader.ID); err != nil {
		t.Fatalf("release reader: %v", err)
	}
	if n, err := bs.PruneManifests(ctx); err != nil || n != 1 {
		t.Fatalf("PruneManifests after reader release = %d, %v; want 1", n, err)
	}
	live, _ = bs.LiveObjectKeys(ctx)
	if len(live) != 0 {
		t.Fatalf("live keys after reader release = %v", live)
	}
	if err := bs.RecordGCScan(ctx, present, live, now.Add(time.Second)); err != nil {
		t.Fatalf("record scan after release: %v", err)
	}
	due, err := bs.ClaimGCDue(ctx, now.Add(2*time.Second), now.Add(2*time.Second), 100)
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
		sha  string
		raw  []byte
	}{
		{name: "size mismatch", mut: func(m *api.BlockManifest, _ string) { m.Size += api.BlockExtentSize }},
		{name: "fs mismatch", mut: func(m *api.BlockManifest, _ string) { m.FS = api.BlockFSXFS }},
		{name: "unaligned start", mut: func(m *api.BlockManifest, p string) {
			m.Extents = []api.BlockExtent{{Start: 1, Length: api.BlockExtentSize, Pack: p, Offset: 0}}
		}},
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
		{name: "zero extent with pack", mut: func(m *api.BlockManifest, p string) {
			m.Extents = []api.BlockExtent{{Start: 0, Length: api.BlockExtentSize, Zero: true, Pack: p}}
		}},
		{name: "unstaged pack", mut: func(_ *api.BlockManifest, _ string) {
			// filled below with a key that was never staged
		}},
		{name: "unaligned offset", mut: func(m *api.BlockManifest, p string) {
			m.Extents = []api.BlockExtent{{Start: 0, Length: api.BlockExtentSize, Pack: p, Offset: 4}}
		}},
		{name: "offset beyond pack", mut: func(m *api.BlockManifest, p string) {
			m.Extents = []api.BlockExtent{{Start: 0, Length: api.BlockExtentSize, Pack: p, Offset: api.BlockExtentSize}}
		}},
		{name: "manifest size mismatch", mut: func(*api.BlockManifest, string) {}, size: 1},
		{name: "manifest sha mismatch", mut: func(*api.BlockManifest, string) {}, sha: "deadbeef"},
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
				Start: 0, Length: api.BlockExtentSize, Pack: packKey, Offset: 0, SHA256: sum(packData),
			}}}
			tc.mut(&m, packKey)
			if tc.name == "unstaged pack" {
				m.Extents[0].Pack = "blocks/" + lease.Ticket + "/missing.pack"
			}
			raw, err := json.Marshal(&m)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			manifestKey := "blocks/" + lease.Ticket + "/m1.manifest"
			objs := []api.BlockObject{
				{Key: packKey, Size: int64(len(packData)), SHA256: sum(packData)},
				{Key: manifestKey, Size: int64(len(raw)), SHA256: sum(raw)},
			}
			if _, err := bs.Stage(ctx, b.ID, lease.Writer, lease.Ticket, objs); err != nil {
				t.Fatalf("stage: %v", err)
			}
			staged, _ := bs.Staged(ctx, b.ID, lease.Ticket)
			sizeArg := int64(len(raw))
			if tc.size != 0 {
				sizeArg = tc.size
			}
			shaArg := sum(raw)
			if tc.sha != "" {
				shaArg = tc.sha
			}
			if _, err := bs.Commit(ctx, b.ID, lease.Writer, lease.Ticket, "", manifestKey, sizeArg, shaArg, raw, staged); err == nil {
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

func TestForkedManifestKeepsPackOwners(t *testing.T) {
	ctx := context.Background()
	bs, _, projectID := openAlignmentStore(t)
	parent := commitTestBlock(t, bs, projectID, "parent")
	if err := bs.Release(ctx, parent.block.ID, parent.writer, parent.ticket); err != nil {
		t.Fatalf("release parent: %v", err)
	}
	child, err := bs.Fork(ctx, projectID, parent.block.ID, "child")
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	lease, err := bs.Claim(ctx, projectID, child.ID, "client_child")
	if err != nil {
		t.Fatalf("claim child: %v", err)
	}
	const size = int64(1 << 20)
	newPack := "blocks/" + lease.Ticket + "/p2.pack"
	newData := make([]byte, api.BlockExtentSize)
	newData[0] = 0x77
	extents := []api.BlockExtent{
		{Start: 0, Length: api.BlockExtentSize, Pack: parent.packKey, Offset: 0, SHA256: sum(parent.packData)},
		{Start: api.BlockExtentSize, Length: api.BlockExtentSize, Pack: newPack, Offset: 0, SHA256: sum(newData)},
	}
	m, raw, sha := stageVersion(t, bs, child.ID, lease.Writer, lease.Ticket, "m1", size, extents, map[string][]byte{newPack: newData})
	staged, _ := bs.Staged(ctx, child.ID, lease.Ticket)
	if _, err := bs.Commit(ctx, child.ID, lease.Writer, lease.Ticket, parent.manifestKey, m, int64(len(raw)), sha, raw, staged); err != nil {
		t.Fatalf("commit child: %v", err)
	}
	opened, err := bs.Open(ctx, child.ID, lease.Writer, lease.Ticket)
	if err != nil {
		t.Fatalf("open child: %v", err)
	}
	owners := map[string]string{}
	for _, o := range opened.Objects {
		owners[o.Key] = o.Owner
	}
	if owners[parent.packKey] != parent.block.ID {
		t.Fatalf("inherited pack owner = %q, want parent %q", owners[parent.packKey], parent.block.ID)
	}
	if owners[newPack] != child.ID {
		t.Fatalf("new pack owner = %q, want child %q", owners[newPack], child.ID)
	}
}
