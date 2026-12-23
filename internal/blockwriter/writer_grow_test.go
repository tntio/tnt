package blockwriter

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockmanifest"
)

// newResizedFakeWriter opens a writer on a block that was resized while it
// was detached: the block is 2M, but its published head still describes a
// 1M filesystem, so the next writable mount has to grow it.
func newResizedFakeWriter(t *testing.T) (*Writer, *fakeBlockPlatform, string) {
	t.Helper()
	const oldSize = int64(1 << 20)
	const newSize = int64(2 << 20)

	f := newFakeBlockPlatform(t, newSize)
	// Route object requests separately so path matching stays simple.
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/obj") || strings.HasPrefix(r.URL.Path, "/upload") {
			f.serveObjects(w, r)
			return
		}
		f.handle(w, r)
	})
	packKey := "blocks/t1/old.pack"
	pack := make([]byte, pageSize)
	pack[0] = 0x11
	manifest := &api.BlockManifest{
		Size: oldSize, FS: api.BlockFSExt4,
		Extents: []api.BlockExtent{{Start: 0, Length: pageSize, Pack: packKey, Offset: 0}},
	}
	raw, err := blockmanifest.Encode(manifest)
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	head := "blocks/t1/old.manifest"
	f.mu.Lock()
	f.head = head
	f.manifests[head] = manifest
	f.objects[head] = raw
	f.objects[packKey] = pack
	f.mu.Unlock()

	w, err := ForBox(context.Background(), f.client(), api.Block{
		ID: "blk_test", Name: "data", Size: api.FormatBlockSize(newSize), FS: api.BlockFSExt4,
	}, "w1", "t1")
	if err != nil {
		t.Fatalf("ForBox: %v", err)
	}
	t.Cleanup(func() { w.Abort(context.Background()) })
	return w, f, head
}

func TestWriterDefersPublishUntilResizedFilesystemGrows(t *testing.T) {
	w, f, oldHead := newResizedFakeWriter(t)
	ctx := context.Background()

	if w.Empty() {
		t.Fatal("the writer is empty, want a published head")
	}
	if !w.NeedsGrow() {
		t.Fatal("NeedsGrow = false, want true for a block that was resized")
	}
	if !w.isPublishDeferred() {
		t.Fatal("publishing is not deferred on a block that was resized")
	}

	if _, err := w.WriteAt([]byte("grown"), 0); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Publish(ctx); err == nil || !strings.Contains(err.Error(), "waiting to grow") {
		t.Fatalf("publish while deferred = %v, want a waiting-to-grow error", err)
	}
	if err := w.Flush(ctx); err != nil {
		t.Fatalf("flush while deferred: %v", err)
	}
	if _, err := w.compactPass(ctx, true); err == nil || !strings.Contains(err.Error(), "waiting to grow") {
		t.Fatalf("forced compaction while deferred = %v, want a waiting-to-grow error", err)
	}
	if err := w.maybeCompact(ctx); err != nil {
		t.Fatalf("background compaction while deferred: %v", err)
	}
	f.mu.Lock()
	commits, head := f.commits, f.head
	f.mu.Unlock()
	if commits != 0 || head != oldHead {
		t.Fatalf("published while deferred: commits=%d head=%q, want no commit and head %q", commits, head, oldHead)
	}

	// A writable mount grows the filesystem and only then publishes the
	// manifest that records the new size.
	w.AllowPublish()
	if err := w.PublishSize(ctx); err != nil {
		t.Fatalf("PublishSize: %v", err)
	}
	f.mu.Lock()
	commits, head = f.commits, f.head
	published := f.manifests[head]
	f.mu.Unlock()
	if commits != 1 || head == oldHead {
		t.Fatalf("after PublishSize: commits=%d head=%q, want one commit and a new head", commits, head)
	}
	if published == nil || published.Size != 2<<20 {
		t.Fatalf("published manifest = %+v, want size %d", published, int64(2<<20))
	}
	if w.NeedsGrow() {
		t.Fatal("NeedsGrow after PublishSize = true, want false")
	}
	got := make([]byte, 5)
	if _, err := w.ReadAt(got, 0); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if string(got) != "grown" {
		t.Fatalf("read back = %q, want grown", got)
	}

	// Nothing dirty and nothing left to grow: no checkpoint at all.
	if err := w.PublishSize(ctx); err != nil {
		t.Fatalf("second PublishSize: %v", err)
	}
	if err := w.Publish(ctx); err != nil {
		t.Fatalf("publish with nothing dirty: %v", err)
	}
	f.mu.Lock()
	commits = f.commits
	f.mu.Unlock()
	if commits != 1 {
		t.Fatalf("commits = %d, want 1", commits)
	}
}

func TestWriterDoesNotDeferPublishWithoutAPendingGrow(t *testing.T) {
	const size = int64(1 << 20)
	w, f := newFakeWriter(t, size)
	ctx := context.Background()

	if w.NeedsGrow() || w.isPublishDeferred() {
		t.Fatal("an empty block needs no grow and must not defer publishing")
	}
	// An empty block has no filesystem to describe, so PublishSize has
	// nothing to say and must not publish a manifest of its own.
	if err := w.PublishSize(ctx); err != nil {
		t.Fatalf("PublishSize on an empty block: %v", err)
	}
	f.mu.Lock()
	commits := f.commits
	f.mu.Unlock()
	if commits != 0 {
		t.Fatalf("PublishSize on an empty block committed %d checkpoints, want 0", commits)
	}

	if _, err := w.WriteAt([]byte("x"), 0); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Publish(ctx); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if w.NeedsGrow() || w.isPublishDeferred() {
		t.Fatal("a checkpoint at the block size leaves nothing to grow")
	}
	if err := w.PublishSize(ctx); err != nil {
		t.Fatalf("PublishSize after a checkpoint: %v", err)
	}
	f.mu.Lock()
	commits = f.commits
	f.mu.Unlock()
	if commits != 1 {
		t.Fatalf("commits = %d, want 1", commits)
	}
}
