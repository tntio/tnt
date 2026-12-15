package platform

import (
	"context"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockstore"
)

type fakeObjectStore struct {
	keys    map[string]bool
	deleted map[string]bool
}

func (f *fakeObjectStore) PresignPut(string, time.Duration) (string, error) { return "", nil }
func (f *fakeObjectStore) PresignGet(string, time.Duration) (string, error) { return "", nil }
func (f *fakeObjectStore) PresignUploadPart(string, string, int32, time.Duration) (string, error) {
	return "", nil
}
func (f *fakeObjectStore) CreateMultipartUpload(context.Context, string) (string, error) {
	return "", nil
}
func (f *fakeObjectStore) CompleteMultipartUpload(context.Context, string, string, []blockstore.UploadedPart) error {
	return nil
}
func (f *fakeObjectStore) AbortMultipartUpload(context.Context, string, string) error { return nil }
func (f *fakeObjectStore) Head(context.Context, string) (int64, error)                { return 0, nil }
func (f *fakeObjectStore) Get(context.Context, string) ([]byte, error)                { return nil, nil }
func (f *fakeObjectStore) SHA256(context.Context, string) (int64, string, error)      { return 0, "", nil }
func (f *fakeObjectStore) Put(context.Context, string, []byte) error                  { return nil }
func (f *fakeObjectStore) Delete(_ context.Context, key string) error {
	f.deleted[key] = true
	delete(f.keys, key)
	return nil
}
func (f *fakeObjectStore) List(context.Context, string) ([]string, error) {
	out := []string{}
	for k := range f.keys {
		out = append(out, k)
	}
	return out, nil
}

func TestBlockSweeperDefersUnreferencedObjectsForGracePeriod(t *testing.T) {
	srv, _ := newTestServer(t)
	project := newProject(t, srv)
	p := loadTestProject(t, srv.store.Path(), project)
	b, err := srv.blocks.Create(context.Background(), p.id, "data", 1<<20, api.BlockFSExt4)
	if err != nil {
		t.Fatalf("create block: %v", err)
	}
	const head = "blocks/t1/head.manifest"
	const live = "blocks/t1/live.pack"
	const dead = "blocks/t1/dead.pack"
	const orphan = "blocks/t1/orphan.manifest"
	if _, err := srv.blocks.DB().Exec(`UPDATE blocks SET head_manifest_key = ? WHERE id = ?`, head, b.ID); err != nil {
		t.Fatalf("set head: %v", err)
	}
	if _, err := srv.blocks.DB().Exec(`INSERT INTO block_manifests (key, block_id, size, sha256, created_at) VALUES (?, ?, 2, '', ?)`, head, b.ID, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatalf("insert head manifest: %v", err)
	}
	if _, err := srv.blocks.DB().Exec(`INSERT INTO block_manifest_chunks (manifest_key, chunk_index, data) VALUES (?, 0, ?)`, head, []byte("{}")); err != nil {
		t.Fatalf("insert head manifest chunk: %v", err)
	}
	if _, err := srv.blocks.DB().Exec(`INSERT INTO block_manifest_objects (manifest_key, object_key, size, sha256) VALUES (?, ?, 1, '')`, head, live); err != nil {
		t.Fatalf("insert live object: %v", err)
	}
	if _, err := srv.blocks.DB().Exec(`INSERT INTO block_manifests (key, block_id, size, sha256, created_at) VALUES (?, ?, 2, '', ?)`, orphan, b.ID, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatalf("insert orphan manifest: %v", err)
	}
	if _, err := srv.blocks.DB().Exec(`INSERT INTO block_manifest_chunks (manifest_key, chunk_index, data) VALUES (?, 0, ?)`, orphan, []byte("{}")); err != nil {
		t.Fatalf("insert orphan manifest chunk: %v", err)
	}
	objects := &fakeObjectStore{keys: map[string]bool{head: true, live: true, dead: true}, deleted: map[string]bool{}}
	srv.objects = objects

	oldGrace := blockObjectGrace
	defer func() { blockObjectGrace = oldGrace }()
	blockObjectGrace = time.Hour
	srv.sweepBlocks(context.Background())
	if objects.deleted[dead] {
		t.Fatal("sweeper deleted an unreferenced object before the grace period")
	}
	var orphanCount int
	if err := srv.blocks.DB().QueryRow(`SELECT COUNT(*) FROM block_manifests WHERE key = ?`, orphan).Scan(&orphanCount); err != nil {
		t.Fatalf("count orphan manifest: %v", err)
	}
	if orphanCount != 0 {
		t.Fatal("sweeper did not prune the orphan manifest row")
	}

	blockObjectGrace = 0
	srv.sweepBlocks(context.Background())
	if !objects.deleted[dead] {
		t.Fatal("sweeper did not delete the unreferenced object after the grace period")
	}
	if objects.deleted[live] || objects.deleted[head] {
		t.Fatalf("sweeper deleted live objects: %v", objects.deleted)
	}
}
