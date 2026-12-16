package platform

import (
	"context"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
)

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
	if _, err := srv.blocks.DB().Exec(`UPDATE blocks SET head_manifest_key = ? WHERE id = ?`, head, b.ID); err != nil {
		t.Fatalf("set head: %v", err)
	}
	manifest := testManifestBytes(t, &api.BlockManifest{
		Size: 1 << 20, FS: api.BlockFSExt4,
		Extents: []api.BlockExtent{{Start: 0, Length: api.BlockExtentSize, Pack: live, Offset: 0}},
	})
	objects := newBlockTestStore()
	objects.data["seed:rootfs"] = testManifestBytes(t, &api.BlockManifest{Size: 10 << 30, FS: api.BlockFSExt4})
	objects.data[head] = manifest
	objects.data[live] = make([]byte, api.BlockExtentSize)
	objects.data[dead] = []byte("dead")
	srv.setBlockObjects(objects)

	oldGrace := blockObjectGrace
	defer func() { blockObjectGrace = oldGrace }()
	blockObjectGrace = time.Hour
	srv.sweepBlocks(context.Background())
	if len(objects.deleted) != 0 {
		t.Fatalf("sweeper deleted an unreferenced object before the grace period: %v", objects.deleted)
	}

	blockObjectGrace = 0
	srv.sweepBlocks(context.Background())
	deleted := map[string]bool{}
	for _, key := range objects.deleted {
		deleted[key] = true
	}
	if !deleted[dead] {
		t.Fatal("sweeper did not delete the unreferenced object after the grace period")
	}
	if deleted[live] || deleted[head] {
		t.Fatalf("sweeper deleted live objects: %v", objects.deleted)
	}
}

func TestBlockSweeperGivesUpWhenAnotherSweepIsRunning(t *testing.T) {
	srv, _ := newTestServer(t)
	objects := newBlockTestStore()
	srv.setBlockObjects(objects)

	srv.blockGCMu.Lock()
	defer srv.blockGCMu.Unlock()
	srv.sweepBlocks(context.Background())

	if objects.listCalls != 0 {
		t.Fatalf("second sweep listed S3 while another sweep was running: calls=%d", objects.listCalls)
	}
}
