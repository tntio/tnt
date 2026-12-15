package blockstore_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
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
	t.Cleanup(func() { bs.Close() })
	return bs, path, p.ID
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

func TestGCPersistenceAndRetirementProof(t *testing.T) {
	ctx := context.Background()
	bs, path, projectID := openAlignmentStore(t)
	cb := commitTestBlock(t, bs, projectID, "data")
	if err := bs.Release(ctx, cb.block.ID, cb.writer, cb.ticket); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := bs.Delete(ctx, projectID, true, cb.block.ID); err != nil {
		t.Fatalf("delete block: %v", err)
	}
	retirements, err := bs.ListRetirements(ctx)
	if err != nil {
		t.Fatalf("list retirements: %v", err)
	}
	if len(retirements) != 1 || retirements[0].Status != "pending" {
		t.Fatalf("retirements = %+v, want one pending", retirements)
	}
	gotKeys := append([]string(nil), retirements[0].Objects...)
	sort.Strings(gotKeys)
	wantKeys := []string{cb.manifestKey, cb.packKey}
	sort.Strings(wantKeys)
	if strings.Join(gotKeys, ",") != strings.Join(wantKeys, ",") {
		t.Fatalf("retirement objects = %v, want %v", gotKeys, wantKeys)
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
	bs, err = blockstore.Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer bs.Close()
	gc, err := bs.ListGCObjects(ctx)
	if err != nil {
		t.Fatalf("list gc: %v", err)
	}
	if len(gc) != 2 || gc[0].Status != "marked" || gc[1].Status != "marked" {
		t.Fatalf("gc marks after reopen = %+v", gc)
	}
	firstUnref := gc[0].FirstUnreferencedAt

	if err := bs.RecordGCScan(ctx, present, live, now.Add(time.Second)); err != nil {
		t.Fatalf("reward scan: %v", err)
	}
	gc, _ = bs.ListGCObjects(ctx)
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
	all, err := bs.ListGCObjects(ctx)
	if err != nil {
		t.Fatalf("list gc: %v", err)
	}
	for _, o := range all {
		if o.Status != "deleted" {
			t.Fatalf("deleted ge marker changed status: %+v", o)
		}
	}

	completed, err := bs.RefreshRetirements(ctx, live, now.Add(5*time.Second))
	if err != nil || completed != 1 {
		t.Fatalf("RefreshRetirements = %d, %v; want 1", completed, err)
	}
	retirements, _ = bs.ListRetirements(ctx)
	if retirements[0].Status != "complete" || retirements[0].CompletedAt == "" {
		t.Fatalf("retirement not complete: %+v", retirements[0])
	}
	// Deleted markers are pruned after the retention horizon.
	if err := bs.RecordGCScan(ctx, map[string]bool{}, live, now.Add(8*24*time.Hour)); err != nil {
		t.Fatalf("late scan: %v", err)
	}
	all, _ = bs.ListGCObjects(ctx)
	if len(all) != 0 {
		t.Fatalf("old deleted gc markers remain: %+v", all)
	}
}

func TestReaderPinSurvivesBlockDeleteAndBlocksRetirement(t *testing.T) {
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
	if gc, _ := bs.ListGCObjects(ctx); len(gc) != 0 {
		t.Fatalf("live pinned objects were marked for gc: %+v", gc)
	}
	if completed, err := bs.RefreshRetirements(ctx, live, now); err != nil || completed != 0 {
		t.Fatalf("retirement completed while reader pinned: %d, %v", completed, err)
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
	if completed, err := bs.RefreshRetirements(ctx, live, now.Add(3*time.Second)); err != nil || completed != 1 {
		t.Fatalf("retirement after gc = %d, %v; want 1", completed, err)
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

type memObjectStore struct {
	mu       sync.Mutex
	objects  map[string][]byte
	uploads  map[string]string
	aborted  []string
	listHits int
}

func newMemObjectStore() *memObjectStore {
	return &memObjectStore{objects: map[string][]byte{}, uploads: map[string]string{}}
}

func (m *memObjectStore) PresignPut(string, time.Duration) (string, error) {
	return "http://objects/put", nil
}
func (m *memObjectStore) PresignGet(string, time.Duration) (string, error) {
	return "http://objects/get", nil
}
func (m *memObjectStore) PresignUploadPart(string, string, int32, time.Duration) (string, error) {
	return "http://objects/part", nil
}
func (m *memObjectStore) CreateMultipartUpload(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := fmt.Sprintf("upload-%d", len(m.uploads)+1)
	m.uploads[id] = key
	return id, nil
}
func (m *memObjectStore) CompleteMultipartUpload(_ context.Context, _, uploadID string, _ []blockstore.UploadedPart) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.uploads, uploadID)
	return nil
}
func (m *memObjectStore) AbortMultipartUpload(_ context.Context, key, uploadID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.uploads, uploadID)
	m.aborted = append(m.aborted, key+":"+uploadID)
	return nil
}
func (m *memObjectStore) Head(_ context.Context, key string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.objects[key]
	if !ok {
		return 0, fmt.Errorf("object store returned 404: NoSuchKey")
	}
	return int64(len(data)), nil
}
func (m *memObjectStore) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.objects[key]
	if !ok {
		return nil, fmt.Errorf("object store returned 404: NoSuchKey")
	}
	return append([]byte(nil), data...), nil
}
func (m *memObjectStore) SHA256(_ context.Context, key string) (int64, string, error) {
	data, err := m.Get(context.Background(), key)
	if err != nil {
		return 0, "", err
	}
	h := sha256.Sum256(data)
	return int64(len(data)), hex.EncodeToString(h[:]), nil
}
func (m *memObjectStore) Put(_ context.Context, key string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[key] = append([]byte(nil), data...)
	return nil
}
func (m *memObjectStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
	return nil
}
func (m *memObjectStore) List(_ context.Context, prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listHits++
	out := []string{}
	for key := range m.objects {
		if strings.HasPrefix(key, prefix) {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out, nil
}

func TestGlobalFenceAuditRecoverUsesEpochMarker(t *testing.T) {
	ctx := context.Background()
	bs, _, projectID := openAlignmentStore(t)
	cb := commitTestBlock(t, bs, projectID, "data")
	objects := newMemObjectStore()
	if err := objects.Put(ctx, cb.packKey, cb.packData); err != nil {
		t.Fatalf("put pack: %v", err)
	}
	if err := objects.Put(ctx, cb.manifestKey, cb.manifestRaw); err != nil {
		t.Fatalf("put manifest: %v", err)
	}
	now := time.Now().UTC()
	state, err := blockstore.SyncBlockStoreState(ctx, bs, objects, now)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if state.Epoch == "" || state.Fenced {
		t.Fatalf("initial store state = %+v", state)
	}
	rawMarker, err := objects.Get(ctx, blockstore.BlockEpochMarkerKey)
	if err != nil {
		t.Fatalf("read marker: %v", err)
	}
	var marker blockstore.EpochMarker
	if err := json.Unmarshal(rawMarker, &marker); err != nil || marker.Epoch != state.Epoch || marker.Fenced {
		t.Fatalf("marker = %s, %v", rawMarker, err)
	}

	if _, err := bs.OpenReader(ctx, cb.block.ID, projectID, time.Minute); err != nil {
		t.Fatalf("open reader: %v", err)
	}
	multipartKey := "blocks/" + cb.ticket + "/up.pack"
	if _, err := bs.Stage(ctx, cb.block.ID, cb.writer, cb.ticket, []api.BlockObject{{
		Key: multipartKey, Size: 4096, SHA256: sum(make([]byte, 4096)),
	}}); err != nil {
		t.Fatalf("stage multipart: %v", err)
	}
	if err := bs.SetStagedMultipart(ctx, cb.block.ID, cb.ticket, multipartKey, "upload-1", 1024); err != nil {
		t.Fatalf("set multipart: %v", err)
	}

	epoch, err := blockstore.FenceBlockStore(ctx, bs, objects, now)
	if err != nil {
		t.Fatalf("fence: %v", err)
	}
	if epoch == state.Epoch {
		t.Fatalf("fence reused epoch %q", epoch)
	}
	again, err := blockstore.FenceBlockStore(ctx, bs, objects, now)
	if err != nil || again != epoch {
		t.Fatalf("repeated fence = %q, %v; want %q", again, err, epoch)
	}
	fenced, err := bs.StoreState(ctx)
	if err != nil || !fenced.Fenced || fenced.Epoch != epoch {
		t.Fatalf("state after fence = %+v, %v", fenced, err)
	}

	audit, err := blockstore.AuditBlockStore(ctx, bs, objects, now)
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	if !audit.Fenced || audit.Blocks != 1 || len(audit.Missing) != 0 || audit.Staged != 1 || audit.Multipart != 1 {
		t.Fatalf("audit = %+v", audit)
	}
	if audit.Marker == nil || audit.Marker.Epoch != epoch || !audit.Marker.Fenced {
		t.Fatalf("audit marker = %+v", audit.Marker)
	}

	if _, err := blockstore.RecoverBlockStore(ctx, bs, objects, "ep_wrong", now); err == nil {
		t.Fatal("recover with wrong epoch succeeded")
	}
	still, _ := bs.StoreState(ctx)
	if !still.Fenced || still.Epoch != epoch {
		t.Fatalf("wrong epoch changed fence: %+v", still)
	}
}

func TestGlobalRecoverFailsWritersAbortsUploadsAndUnfences(t *testing.T) {
	ctx := context.Background()
	bs, _, projectID := openAlignmentStore(t)
	cb := commitTestBlock(t, bs, projectID, "data")
	objects := newMemObjectStore()
	_ = objects.Put(ctx, cb.packKey, cb.packData)
	_ = objects.Put(ctx, cb.manifestKey, cb.manifestRaw)
	now := time.Now().UTC()
	if _, err := blockstore.SyncBlockStoreState(ctx, bs, objects, now); err != nil {
		t.Fatalf("sync: %v", err)
	}
	reader, err := bs.OpenReader(ctx, cb.block.ID, projectID, time.Minute)
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	_ = reader
	multipartKey := "blocks/" + cb.ticket + "/up.pack"
	if _, err := bs.Stage(ctx, cb.block.ID, cb.writer, cb.ticket, []api.BlockObject{{
		Key: multipartKey, Size: 4096, SHA256: sum(make([]byte, 4096)),
	}}); err != nil {
		t.Fatalf("stage multipart: %v", err)
	}
	if err := bs.SetStagedMultipart(ctx, cb.block.ID, cb.ticket, multipartKey, "upload-1", 1024); err != nil {
		t.Fatalf("set multipart: %v", err)
	}
	epoch, err := blockstore.FenceBlockStore(ctx, bs, objects, now)
	if err != nil {
		t.Fatalf("fence: %v", err)
	}

	// A missing live object blocks recovery and leaves the store fenced.
	if err := objects.Delete(ctx, cb.packKey); err != nil {
		t.Fatalf("delete pack: %v", err)
	}
	if _, err := blockstore.RecoverBlockStore(ctx, bs, objects, epoch, now); err == nil {
		t.Fatal("recover with missing live object succeeded")
	}
	still, _ := bs.StoreState(ctx)
	if !still.Fenced {
		t.Fatal("failed recovery unfenced the store")
	}
	if err := objects.Put(ctx, cb.packKey, cb.packData); err != nil {
		t.Fatalf("restore pack: %v", err)
	}

	report, err := blockstore.RecoverBlockStore(ctx, bs, objects, epoch, now)
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if report.Epoch != epoch || report.FailedWriters != 1 || report.ClearedReaders != 1 ||
		report.DroppedStaged != 1 || report.AbortedUploads != 1 || report.AbortErrors != 0 {
		t.Fatalf("recover report = %+v", report)
	}
	if len(objects.aborted) != 1 || objects.aborted[0] != multipartKey+":upload-1" {
		t.Fatalf("aborted uploads = %v", objects.aborted)
	}
	after, err := bs.StoreState(ctx)
	if err != nil || after.Fenced || after.Epoch != epoch {
		t.Fatalf("state after recover = %+v, %v", after, err)
	}
	rawMarker, _ := objects.Get(ctx, blockstore.BlockEpochMarkerKey)
	var marker blockstore.EpochMarker
	if err := json.Unmarshal(rawMarker, &marker); err != nil || marker.Epoch != epoch || marker.Fenced {
		t.Fatalf("marker after recover = %s, %v", rawMarker, err)
	}
	got, err := bs.Get(ctx, cb.block.ID)
	if err != nil {
		t.Fatalf("get block: %v", err)
	}
	if got.State != api.BlockStateDetached || got.WriterID != "" || got.FailedWriterID != cb.writer || got.FailedReason != "global recovery" {
		t.Fatalf("block after recover = %+v", got)
	}
	if staged, _ := bs.Staged(ctx, cb.block.ID, cb.ticket); len(staged) != 0 {
		t.Fatalf("staged remains after recover: %+v", staged)
	}
	if _, err := bs.Reader(ctx, cb.block.ID, reader.ID); err == nil {
		t.Fatal("reader remains after recover")
	}
	audit, err := blockstore.AuditBlockStore(ctx, bs, objects, now)
	if err != nil || !audit.Clean || audit.Fenced {
		t.Fatalf("audit after recover = %+v, %v", audit, err)
	}
}

func TestSyncBlockStoreStateFencesOnEpochMismatch(t *testing.T) {
	ctx := context.Background()
	bs, _, _ := openAlignmentStore(t)
	objects := newMemObjectStore()
	state, err := bs.EnsureStoreState(ctx)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if err := objects.Put(ctx, blockstore.BlockEpochMarkerKey, []byte(`{"epoch":"ep_other","fenced":false}`)); err != nil {
		t.Fatalf("put marker: %v", err)
	}
	got, err := blockstore.SyncBlockStoreState(ctx, bs, objects, time.Now().UTC())
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if got.Epoch != "ep_other" || !got.Fenced {
		t.Fatalf("sync state = %+v, want fenced at ep_other (db was %s)", got, state.Epoch)
	}
	persisted, _ := bs.StoreState(ctx)
	if persisted.Epoch != "ep_other" || !persisted.Fenced {
		t.Fatalf("persisted state = %+v", persisted)
	}
}
