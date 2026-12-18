package blockwriter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockmanifest"
)

type fakeBlockPlatform struct {
	mu sync.Mutex

	blockID   string
	size      int64
	head      string
	writer    string
	ticket    string
	manifests map[string]*api.BlockManifest
	objects   map[string][]byte
	owners    map[string]string
	staged    map[string]bool
	commits   int

	getRanges int
	getFulls  int

	dropCommitReplyOnce bool
	server              *httptest.Server
}

func newFakeBlockPlatform(t *testing.T, size int64) *fakeBlockPlatform {
	t.Helper()
	f := &fakeBlockPlatform{
		blockID: "blk_test", size: size, writer: "w1", ticket: "t1",
		manifests: map[string]*api.BlockManifest{}, objects: map[string][]byte{},
		owners: map[string]string{}, staged: map[string]bool{},
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeBlockPlatform) client() *api.Client {
	return &api.Client{Endpoint: f.server.URL}
}

func (f *fakeBlockPlatform) writableLeaseLocked() api.BlockLease {
	blockID := f.blockID
	if blockID == "" {
		blockID = "blk_test"
	}
	return api.BlockLease{
		Block:  api.Block{ID: blockID, Name: "data", Size: api.FormatBlockSize(f.size), FS: api.BlockFSExt4, State: api.BlockStateAttached},
		Writer: f.writer, Ticket: f.ticket, Head: f.head,
	}
}

func (f *fakeBlockPlatform) handle(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/open") && r.Method == http.MethodPost:
		f.mu.Lock()
		defer f.mu.Unlock()
		open := api.BlockOpen{BlockLease: f.writableLeaseLocked(), Manifest: f.manifests[f.head]}
		if f.head != "" {
			open.ManifestURL = f.server.URL + "/obj?key=" + url.QueryEscape(f.head)
			for key := range manifestPacks(f.manifests[f.head]) {
				open.Objects = append(open.Objects, api.BlockObject{
					Key: key, Size: int64(len(f.objects[key])),
					URL: f.server.URL + "/obj?key=" + url.QueryEscape(key),
				})
			}
		}
		_ = json.NewEncoder(w).Encode(open)
	case strings.HasSuffix(r.URL.Path, "/snapshot") && r.Method == http.MethodGet:
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(f.snapshotLocked(""))
	case strings.HasSuffix(r.URL.Path, "/inspect") && r.Method == http.MethodGet:
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(api.BlockInspect{
			Block:    f.writableLeaseLocked().Block,
			Head:     f.head,
			Manifest: f.manifests[f.head],
		})
	case strings.HasSuffix(r.URL.Path, "/claim") && r.Method == http.MethodPost:
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(f.writableLeaseLocked())
	case strings.HasSuffix(r.URL.Path, "/readers") && r.Method == http.MethodPost:
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(f.snapshotLocked("rdr_test"))
	case strings.Contains(r.URL.Path, "/readers/") && r.Method == http.MethodPost:
		f.mu.Lock()
		defer f.mu.Unlock()
		readerID := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		_ = json.NewEncoder(w).Encode(f.snapshotLocked(readerID))
	case strings.Contains(r.URL.Path, "/readers/") && r.Method == http.MethodDelete:
		_, _ = w.Write([]byte(`{"released":true}`))
	case strings.HasSuffix(r.URL.Path, "/heartbeat") && r.Method == http.MethodPost:
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(api.BlockHeartbeat{LeaseExpiresAt: "2099-01-01T00:00:00Z"})
	case strings.HasSuffix(r.URL.Path, "/stage") && r.Method == http.MethodPost:
		var req api.BlockStageRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		out := api.BlockStage{}
		for _, o := range req.Objects {
			f.staged[o.Key] = true
			out.Uploads = append(out.Uploads, api.BlockUpload{Key: o.Key, URL: f.server.URL + "/upload?key=" + url.QueryEscape(o.Key)})
		}
		_ = json.NewEncoder(w).Encode(out)
	case strings.HasSuffix(r.URL.Path, "/commit") && r.Method == http.MethodPost:
		var req api.BlockCommitRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		f.mu.Lock()
		if req.Writer != f.writer || req.Ticket != f.ticket {
			f.mu.Unlock()
			http.Error(w, `{"code":"block_writer","message":"bad writer"}`, 409)
			return
		}
		if f.head != req.ExpectedHead && f.head != req.ManifestKey {
			f.mu.Unlock()
			http.Error(w, `{"code":"block_conflict","message":"head changed"}`, 409)
			return
		}
		raw, ok := f.objects[req.ManifestKey]
		if !ok {
			f.mu.Unlock()
			http.Error(w, `{"code":"bad_request","message":"manifest not uploaded"}`, 400)
			return
		}
		m, err := blockmanifest.Decode(raw)
		if err != nil {
			f.mu.Unlock()
			http.Error(w, err.Error(), 400)
			return
		}
		if f.head != req.ManifestKey {
			f.manifests[req.ManifestKey] = m
			f.head = req.ManifestKey
			f.commits++
			for key := range f.staged {
				if strings.HasSuffix(key, ".pack") {
					if f.blockID == "" {
						f.owners[key] = "blk_test"
					} else {
						f.owners[key] = f.blockID
					}
				}
				delete(f.staged, key)
			}
		}
		lease := f.writableLeaseLocked()
		drop := f.dropCommitReplyOnce
		f.dropCommitReplyOnce = false
		f.mu.Unlock()
		if drop {
			http.Error(w, "lost reply", 500)
			return
		}
		_ = json.NewEncoder(w).Encode(lease)
	case strings.HasSuffix(r.URL.Path, "/release") && r.Method == http.MethodPost:
		_, _ = w.Write([]byte(`{"released":true}`))
	case strings.HasSuffix(r.URL.Path, "/fail") && r.Method == http.MethodPost:
		_, _ = w.Write([]byte(`{"failed":true}`))
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeBlockPlatform) snapshotLocked(readerID string) api.BlockSnapshot {
	blockID := f.blockID
	if blockID == "" {
		blockID = "blk_test"
	}
	block := api.Block{ID: blockID, Name: "data", Size: api.FormatBlockSize(f.size), FS: api.BlockFSExt4}
	snap := api.BlockSnapshot{Block: block, Head: f.head, Manifest: f.manifests[f.head], ReaderID: readerID}
	if f.head != "" {
		snap.ManifestURL = f.server.URL + "/obj?key=" + url.QueryEscape(f.head)
		for key := range manifestPacks(f.manifests[f.head]) {
			snap.Objects = append(snap.Objects, api.BlockObject{
				Key: key, Size: int64(len(f.objects[key])),
				URL: f.server.URL + "/obj?key=" + url.QueryEscape(key),
			})
		}
	}
	return snap
}

// manifestPacks returns the pack keys referenced by a manifest; it is a
// helper for the fake platform, which does not keep tnt's object table.
func manifestPacks(m *api.BlockManifest) map[string]bool {
	out := map[string]bool{}
	if m == nil {
		return out
	}
	for _, e := range m.Extents {
		if !e.Zero && e.Pack != "" {
			out[e.Pack] = true
		}
	}
	return out
}

func (f *fakeBlockPlatform) serveObjects(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	switch r.Method {
	case http.MethodPut:
		data, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		f.mu.Lock()
		f.objects[key] = data
		f.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		f.mu.Lock()
		data, ok := f.objects[key]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		if rng := r.Header.Get("Range"); rng != "" {
			parts := strings.Split(strings.TrimPrefix(rng, "bytes="), "-")
			start, _ := strconv.ParseInt(parts[0], 10, 64)
			end, _ := strconv.ParseInt(parts[1], 10, 64)
			if start < 0 || end >= int64(len(data)) || start > end {
				http.Error(w, "bad range", 416)
				return
			}
			f.mu.Lock()
			f.getRanges++
			f.mu.Unlock()
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(data[start : end+1])
			return
		}
		f.mu.Lock()
		f.getFulls++
		f.mu.Unlock()
		_, _ = w.Write(data)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func newFakeWriter(t *testing.T, size int64) (*Writer, *fakeBlockPlatform) {
	t.Helper()
	f := newFakeBlockPlatform(t, size)
	// Route object requests separately so path matching stays simple.
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/obj") || strings.HasPrefix(r.URL.Path, "/upload") {
			f.serveObjects(w, r)
			return
		}
		f.handle(w, r)
	})
	w, err := ForBox(context.Background(), f.client(), api.Block{
		ID: "blk_test", Name: "data", Size: api.FormatBlockSize(size), FS: api.BlockFSExt4,
	}, "w1", "t1")
	if err != nil {
		t.Fatalf("ForBox: %v", err)
	}
	t.Cleanup(func() { w.Abort(context.Background()) })
	return w, f
}

func TestWriterPublishRangeReadZeroAndPartialWrite(t *testing.T) {
	const size = int64(1 << 20)
	w, f := newFakeWriter(t, size)
	ctx := context.Background()

	// Partial write into a clean zero page must preserve the rest of the page.
	if _, err := w.WriteAt([]byte("hello"), 5); err != nil {
		t.Fatalf("partial write: %v", err)
	}
	if _, err := w.WriteAt([]byte("world"), pageSize*2+pageSize-2); err != nil {
		t.Fatalf("cross-page write: %v", err)
	}
	// Write several full pages and zero one of them.
	for page := int64(4); page < 8; page++ {
		data := make([]byte, pageSize)
		for i := range data {
			data[i] = byte(page*10 + int64(i%7))
		}
		if _, err := w.WriteAt(data, page*pageSize); err != nil {
			t.Fatalf("write page %d: %v", page, err)
		}
	}
	if err := w.WriteZeroesAt(5*pageSize, pageSize); err != nil {
		t.Fatalf("write zeroes: %v", err)
	}
	if err := w.Publish(ctx); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if f.commits != 1 {
		t.Fatalf("commits = %d, want 1", f.commits)
	}

	read := make([]byte, 16)
	if _, err := w.ReadAt(read, 0); err != nil {
		t.Fatalf("read partial: %v", err)
	}
	if string(read[5:10]) != "hello" {
		t.Fatalf("partial page = %q, want hello at offset 5", read)
	}
	// The zero page must read back as zero, and the range path must not have
	// downloaded the whole pack.
	zero := make([]byte, pageSize)
	if _, err := w.ReadAt(zero, 5*pageSize); err != nil {
		t.Fatalf("read zero page: %v", err)
	}
	for i, b := range zero {
		if b != 0 {
			t.Fatalf("zero page byte %d = %d", i, b)
		}
	}
	f.mu.Lock()
	ranges, fulls := f.getRanges, f.getFulls
	f.mu.Unlock()
	if ranges == 0 {
		t.Fatalf("reads did not issue Range GETs (ranges=%d fulls=%d)", ranges, fulls)
	}
	if fulls != 0 {
		t.Fatalf("reads issued %d whole-object GETs, want only Range GETs", fulls)
	}

	// Overwrite one page, publish again, and verify the remaining pages keep
	// their data through the old pack and the new pack.
	replacement := make([]byte, pageSize)
	for i := range replacement {
		replacement[i] = 0x5A
	}
	if _, err := w.WriteAt(replacement, 4*pageSize); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if err := w.Publish(ctx); err != nil {
		t.Fatalf("publish second: %v", err)
	}
	if f.commits != 2 {
		t.Fatalf("commits = %d, want 2", f.commits)
	}
	got := make([]byte, pageSize)
	if _, err := w.ReadAt(got, 4*pageSize); err != nil {
		t.Fatalf("read replaced page: %v", err)
	}
	if got[0] != 0x5A || got[len(got)-1] != 0x5A {
		t.Fatalf("replaced page data = %q...", got[:4])
	}
	older := make([]byte, pageSize)
	if _, err := w.ReadAt(older, 6*pageSize); err != nil {
		t.Fatalf("read old page: %v", err)
	}
	for i, b := range older {
		want := byte(6*10 + int64(i%7))
		if b != want {
			t.Fatalf("old page byte %d = %d, want %d", i, b, want)
		}
	}
}

func TestWriterRetriesLostCommitReplyByProbingHead(t *testing.T) {
	const size = int64(1 << 20)
	w, f := newFakeWriter(t, size)
	ctx := context.Background()
	if _, err := w.WriteAt([]byte("durable"), 0); err != nil {
		t.Fatalf("write: %v", err)
	}
	f.mu.Lock()
	f.dropCommitReplyOnce = true
	f.mu.Unlock()
	if err := w.Publish(ctx); err != nil {
		t.Fatalf("publish with lost reply: %v", err)
	}
	if f.head == "" {
		t.Fatal("fake platform did not commit head")
	}
	if w.Head() != f.head {
		t.Fatalf("writer head = %q, platform head = %q", w.Head(), f.head)
	}
	got := make([]byte, 7)
	if _, err := w.ReadAt(got, 0); err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "durable" {
		t.Fatalf("read back = %q", got)
	}
}

func TestWriterCompactionRewritesSparsePacks(t *testing.T) {
	const size = int64(1 << 20)
	w, f := newFakeWriter(t, size)
	ctx := context.Background()
	fill := func(value byte) []byte {
		b := make([]byte, pageSize)
		for i := range b {
			b[i] = value
		}
		return b
	}
	for page := int64(0); page < 4; page++ {
		if _, err := w.WriteAt(fill(byte(0x10+page)), page*pageSize); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if err := w.Publish(ctx); err != nil {
		t.Fatalf("publish: %v", err)
	}
	// Overwrite three of the four pages so the old pack becomes sparse
	// (only one 4 KiB page remains live out of four).
	for page := int64(1); page < 4; page++ {
		if _, err := w.WriteAt(fill(0x70+byte(page)), page*pageSize); err != nil {
			t.Fatalf("write overwrite: %v", err)
		}
	}
	if err := w.Publish(ctx); err != nil {
		t.Fatalf("publish overwrite: %v", err)
	}
	before := w.manifest
	if before == nil {
		t.Fatal("no manifest after publish")
	}
	oldPacks := map[string]bool{}
	for _, e := range before.Extents {
		if !e.Zero {
			oldPacks[e.Pack] = true
		}
	}
	if len(oldPacks) != 2 {
		t.Fatalf("packs before compaction = %d, want 2: %+v", len(oldPacks), oldPacks)
	}
	if err := w.maybeCompact(ctx); err != nil {
		t.Fatalf("compact: %v", err)
	}
	after := w.manifest
	if after == nil {
		t.Fatal("no manifest after compaction")
	}
	newPacks := map[string]bool{}
	for _, e := range after.Extents {
		if !e.Zero {
			newPacks[e.Pack] = true
		}
	}
	// The sparse old pack must be rewritten into a fresh pack; the fully live
	// second pack may stay as it is.
	sparse := ""
	for pack := range oldPacks {
		live := int64(0)
		for _, e := range before.Extents {
			if e.Pack == pack {
				live += e.Length
			}
		}
		w.mu.Lock()
		size := w.objectSize[pack]
		w.mu.Unlock()
		if size > 0 && live <= size/2 {
			sparse = pack
		}
	}
	if sparse == "" {
		t.Fatalf("test did not produce a sparse pack: before=%+v", before.Extents)
	}
	if newPacks[sparse] {
		t.Fatalf("sparse pack %s was not compacted: %+v", sparse, newPacks)
	}
	if len(newPacks) != len(oldPacks) {
		t.Fatalf("pack count after compact = %d, want %d: %+v", len(newPacks), len(oldPacks), newPacks)
	}
	if f.commits < 3 {
		t.Fatalf("compaction did not commit a new manifest: commits=%d", f.commits)
	}
	for page := int64(0); page < 4; page++ {
		got := make([]byte, pageSize)
		if _, err := w.ReadAt(got, page*pageSize); err != nil {
			t.Fatalf("read after compact page %d: %v", page, err)
		}
		want := byte(0x10 + page)
		if page >= 1 {
			want = 0x70 + byte(page)
		}
		if got[0] != want || got[len(got)-1] != want {
			t.Fatalf("page %d = %x, want %x", page, got[0], want)
		}
	}
	_ = f
}

func TestReaderReadsPublishedHeadWithoutLeaseOrWrites(t *testing.T) {
	const size = int64(1 << 20)
	f := newFakeBlockPlatform(t, size)
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/obj") || strings.HasPrefix(r.URL.Path, "/upload") {
			f.serveObjects(w, r)
			return
		}
		f.handle(w, r)
	})
	ctx := context.Background()
	// Publish one full page through the normal writer.
	wo, err := ForBox(ctx, f.client(), api.Block{
		ID: "blk_test", Name: "data", Size: api.FormatBlockSize(size), FS: api.BlockFSExt4,
	}, "w1", "t1")
	if err != nil {
		t.Fatalf("ForBox: %v", err)
	}
	data := make([]byte, pageSize)
	for i := range data {
		data[i] = byte(0x30 + i%31)
	}
	if _, err := wo.WriteAt(data, pageSize*3); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := wo.Publish(ctx); err != nil {
		t.Fatalf("publish: %v", err)
	}
	commits := f.commits

	r, err := ForRead(ctx, f.client(), api.Block{
		ID: "blk_test", Name: "data", Size: api.FormatBlockSize(size), FS: api.BlockFSExt4,
	})
	if err != nil {
		t.Fatalf("ForRead: %v", err)
	}
	got := make([]byte, pageSize)
	if _, err := r.ReadAt(got, pageSize*3); err != nil {
		t.Fatalf("read: %v", err)
	}
	for i := range got {
		if got[i] != data[i] {
			t.Fatalf("byte %d = %d, want %d", i, got[i], data[i])
		}
	}
	if _, err := r.WriteAt([]byte("x"), 0); !errors.Is(err, syscall.EROFS) {
		t.Fatalf("read-only write err = %v, want EROFS", err)
	}
	if err := r.WriteZeroesAt(0, pageSize); !errors.Is(err, syscall.EROFS) {
		t.Fatalf("read-only zero err = %v, want EROFS", err)
	}
	if f.commits != commits {
		t.Fatalf("reader committed: %d -> %d", commits, f.commits)
	}
	if err := r.Final(ctx); err != nil {
		t.Fatalf("reader final: %v", err)
	}
}

func TestExportAndForcedCompact(t *testing.T) {
	const size = int64(1 << 20)
	f := newFakeBlockPlatform(t, size)
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/obj") || strings.HasPrefix(r.URL.Path, "/upload") {
			f.serveObjects(w, r)
			return
		}
		f.handle(w, r)
	})
	ctx := context.Background()
	block := api.Block{ID: "blk_test", Name: "data", Size: api.FormatBlockSize(size), FS: api.BlockFSExt4}
	wo, err := ForBox(ctx, f.client(), block, "w1", "t1")
	if err != nil {
		t.Fatalf("ForBox: %v", err)
	}
	pageA := make([]byte, pageSize)
	pageB := make([]byte, pageSize)
	for i := range pageA {
		pageA[i] = byte(0xA0 + i%13)
		pageB[i] = byte(0xB0 + i%11)
	}
	if _, err := wo.WriteAt(pageA, 0); err != nil {
		t.Fatalf("write A: %v", err)
	}
	if err := wo.Publish(ctx); err != nil {
		t.Fatalf("publish A: %v", err)
	}
	if _, err := wo.WriteAt(pageB, 4*pageSize); err != nil {
		t.Fatalf("write B: %v", err)
	}
	if err := wo.Publish(ctx); err != nil {
		t.Fatalf("publish B: %v", err)
	}

	// The two publishes left two packs; an explicit compact merges them.
	res, err := wo.compactPass(ctx, true)
	if err != nil {
		t.Fatalf("forced compact: %v", err)
	}
	if !res.Changed || res.PacksBefore != 2 || res.PacksAfter != 1 {
		t.Fatalf("compact result = %+v, want 2 -> 1", res)
	}

	dest := filepath.Join(t.TempDir(), "out.raw")
	exported, err := Export(ctx, f.client(), block, dest, false)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if exported.Size != size || exported.Written != 2*pageSize {
		t.Fatalf("export result = %+v", exported)
	}
	raw, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read export: %v", err)
	}
	if int64(len(raw)) != size {
		t.Fatalf("export size = %d, want %d", len(raw), size)
	}
	if string(raw[:pageSize]) != string(pageA) || string(raw[4*pageSize:5*pageSize]) != string(pageB) {
		t.Fatal("exported page contents do not match")
	}
	for i := int64(pageSize); i < 4*pageSize; i++ {
		if raw[i] != 0 {
			t.Fatalf("hole byte %d = %x, want 0", i, raw[i])
		}
	}
	if _, err := Export(ctx, f.client(), block, dest, false); err == nil {
		t.Fatal("export without --force overwrote an existing file")
	}
	if _, err := Export(ctx, f.client(), block, dest, true); err != nil {
		t.Fatalf("export with --force: %v", err)
	}
}

func TestDiscardUntouchedBlockDoesNotExhaustWriteBudget(t *testing.T) {
	oldSoft := unpublishedSoftLimit
	unpublishedSoftLimit = 8 * pageSize
	defer func() {
		unpublishedSoftLimit = oldSoft
	}()

	const size = int64(1 << 20)
	f := newFakeBlockPlatform(t, size)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w, err := ForBox(ctx, f.client(), api.Block{
		ID: "blk_test", Name: "data", Size: api.FormatBlockSize(size), FS: api.BlockFSExt4,
	}, "w1", "t1")
	if err != nil {
		t.Fatalf("ForBox: %v", err)
	}
	defer w.Abort(context.Background())

	done := make(chan error, 1)
	go func() {
		done <- w.WriteZeroesAt(0, size)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("WriteZeroesAt on an untouched block: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("discarding an untouched block blocked on the unpublished soft limit")
	}
}

func TestWriteZeroesAboveSoftLimitPublishesWithoutDeadlock(t *testing.T) {
	oldSoft := unpublishedSoftLimit
	oldPace := basePaceDelay
	unpublishedSoftLimit = 8 * pageSize
	basePaceDelay = time.Millisecond
	defer func() {
		unpublishedSoftLimit = oldSoft
		basePaceDelay = oldPace
	}()

	const size = int64(1 << 20)
	f := newFakeBlockPlatform(t, size)
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/obj") || strings.HasPrefix(r.URL.Path, "/upload") {
			f.serveObjects(w, r)
			return
		}
		f.handle(w, r)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w, err := ForBox(ctx, f.client(), api.Block{
		ID: "blk_test", Name: "data", Size: api.FormatBlockSize(size), FS: api.BlockFSExt4,
	}, "w1", "t1")
	if err != nil {
		t.Fatalf("ForBox: %v", err)
	}
	defer w.Abort(context.Background())
	w.StartMaintenance(ctx)

	done := make(chan error, 1)
	go func() {
		done <- w.WriteZeroesAt(0, 64*pageSize)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("WriteZeroesAt: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("WriteZeroesAt deadlocked while waiting for room")
	}
}

// slowUploadPlatform returns a fake platform whose object upload blocks
// until release is called, and reports every heartbeat it receives.
func slowUploadPlatform(t *testing.T) (f *fakeBlockPlatform, uploadStarted <-chan struct{}, release func(), start <-chan struct{}) {
	t.Helper()
	f = newFakeBlockPlatform(t, 1<<20)
	started := make(chan struct{})
	releaseCh := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(releaseCh) }) }
	heartbeats := make(chan struct{}, 128)
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			select {
			case heartbeats <- struct{}{}:
			default:
			}
			f.handle(w, r)
		case strings.HasPrefix(r.URL.Path, "/upload"):
			select {
			case <-started:
			default:
				close(started)
			}
			<-releaseCh
			f.serveObjects(w, r)
		case strings.HasPrefix(r.URL.Path, "/obj"):
			f.serveObjects(w, r)
		default:
			f.handle(w, r)
		}
	})
	return f, started, release, heartbeats
}

func waitForHeartbeats(t *testing.T, heartbeats <-chan struct{}) {
	t.Helper()
	// Drain heartbeats that may have arrived before the upload blocked.
	for {
		select {
		case <-heartbeats:
			continue
		default:
		}
		break
	}
	for i := 0; i < 2; i++ {
		select {
		case <-heartbeats:
		case <-time.After(2 * time.Second):
			t.Fatalf("received %d heartbeats during a slow upload, want at least 2", i)
		}
	}
}

func TestHeartbeatContinuesDuringBackgroundCheckpointUpload(t *testing.T) {
	old := heartbeatEvery
	heartbeatEvery = 20 * time.Millisecond
	defer func() { heartbeatEvery = old }()

	f, uploadStarted, release, heartbeats := slowUploadPlatform(t)
	defer release()

	w, err := ForBox(context.Background(), f.client(), api.Block{
		ID: "blk_test", Name: "data", Size: api.FormatBlockSize(1 << 20), FS: api.BlockFSExt4,
	}, "w1", "t1")
	if err != nil {
		t.Fatalf("ForBox: %v", err)
	}
	defer w.Abort(context.Background())

	if _, err := w.WriteAt(make([]byte, pageSize), 0); err != nil {
		t.Fatalf("write: %v", err)
	}
	w.mu.Lock()
	w.lastPublish = time.Now().Add(-2 * time.Minute)
	w.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.StartMaintenance(ctx)
	w.signalWake()

	select {
	case <-uploadStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("background checkpoint never started uploading")
	}
	waitForHeartbeats(t, heartbeats)
	release()

	finalCtx, finalCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer finalCancel()
	if err := w.Final(finalCtx); err != nil {
		t.Fatalf("Final: %v", err)
	}
}

func TestHeartbeatContinuesDuringFinalCheckpointUpload(t *testing.T) {
	old := heartbeatEvery
	heartbeatEvery = 20 * time.Millisecond
	defer func() { heartbeatEvery = old }()

	f, uploadStarted, release, heartbeats := slowUploadPlatform(t)
	defer release()

	w, err := ForBox(context.Background(), f.client(), api.Block{
		ID: "blk_test", Name: "data", Size: api.FormatBlockSize(1 << 20), FS: api.BlockFSExt4,
	}, "w1", "t1")
	if err != nil {
		t.Fatalf("ForBox: %v", err)
	}
	if _, err := w.WriteAt(make([]byte, pageSize), 0); err != nil {
		t.Fatalf("write: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	w.StartMaintenance(ctx)
	// A mount or import context can be cancelled before the final
	// checkpoint starts; the lease still has to be renewed while it runs.
	cancel()

	done := make(chan error, 1)
	go func() {
		finalCtx, finalCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer finalCancel()
		done <- w.Final(finalCtx)
	}()

	select {
	case <-uploadStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("final checkpoint never started uploading")
	}
	waitForHeartbeats(t, heartbeats)
	release()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Final: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Final did not finish")
	}
}

func commitCount(f *fakeBlockPlatform) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.commits
}

// TestFlushDuringCloseDefersCheckpointToFinal is the closing mode of a
// mounted block: the flush barriers during unmount stay in the local write
// layer, and Final publishes one checkpoint with all of them.
func TestFlushDuringCloseDefersCheckpointToFinal(t *testing.T) {
	const size = int64(1 << 20)
	w, f := newFakeWriter(t, size)
	ctx := context.Background()

	if _, err := w.WriteAt([]byte("published"), 0); err != nil {
		t.Fatalf("write before close: %v", err)
	}
	if err := w.Flush(ctx); err != nil {
		t.Fatalf("flush before close: %v", err)
	}
	if got := commitCount(f); got != 1 {
		t.Fatalf("commits after open flush = %d, want 1", got)
	}

	w.beginClose()
	after := []string{"second", "third", "fourth"}
	for i, text := range after {
		off := int64(i+1) * pageSize
		if _, err := w.WriteAt([]byte(text), off); err != nil {
			t.Fatalf("write %d during close: %v", i, err)
		}
		if err := w.Flush(ctx); err != nil {
			t.Fatalf("flush %d during close: %v", i, err)
		}
	}
	if got := commitCount(f); got != 1 {
		t.Fatalf("flushes during close committed %d, want 1 (deferred to Final)", got)
	}

	if err := w.Final(ctx); err != nil {
		t.Fatalf("final: %v", err)
	}
	if got := commitCount(f); got != 2 {
		t.Fatalf("commits after final = %d, want 2", got)
	}

	r, err := ForRead(ctx, f.client(), api.Block{
		ID: "blk_test", Name: "data", Size: api.FormatBlockSize(size), FS: api.BlockFSExt4,
	})
	if err != nil {
		t.Fatalf("ForRead: %v", err)
	}
	defer func() { _ = r.Final(ctx) }()
	all := append([]string{"published"}, after...)
	for i, want := range all {
		got := make([]byte, len(want))
		if _, err := r.ReadAt(got, int64(i)*pageSize); err != nil {
			t.Fatalf("read page %d: %v", i, err)
		}
		if string(got) != want {
			t.Fatalf("page %d = %q, want %q", i, got, want)
		}
	}
}

// TestBackgroundCheckpointIsDeferredWhileClosing checks that the
// background loop does not publish ordinary age/dirty checkpoints while
// the writer is closing.
func TestBackgroundCheckpointIsDeferredWhileClosing(t *testing.T) {
	old := heartbeatEvery
	heartbeatEvery = 20 * time.Millisecond
	defer func() { heartbeatEvery = old }()

	const size = int64(1 << 20)
	w, f := newFakeWriter(t, size)
	if _, err := w.WriteAt(make([]byte, pageSize), 0); err != nil {
		t.Fatalf("write: %v", err)
	}
	w.mu.Lock()
	w.lastPublish = time.Now().Add(-2 * time.Minute)
	w.mu.Unlock()
	w.beginClose()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.StartMaintenance(ctx)
	w.signalWake()
	time.Sleep(100 * time.Millisecond)
	if got := commitCount(f); got != 0 {
		t.Fatalf("background checkpoint while closing committed %d, want 0", got)
	}

	finalCtx, finalCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer finalCancel()
	if err := w.Final(finalCtx); err != nil {
		t.Fatalf("final: %v", err)
	}
	if got := commitCount(f); got != 1 {
		t.Fatalf("commits after final = %d, want 1", got)
	}
}

// TestClosingStillPublishesWhenTheWriteLayerFills makes sure deferring
// checkpoints while closing cannot deadlock a shutdown that writes more
// than the unpublished soft limit.
func TestClosingStillPublishesWhenTheWriteLayerFills(t *testing.T) {
	oldSoft := unpublishedSoftLimit
	unpublishedSoftLimit = 8 * pageSize
	defer func() {
		unpublishedSoftLimit = oldSoft
	}()

	const size = int64(1 << 20)
	f := newFakeBlockPlatform(t, size)
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/obj") || strings.HasPrefix(r.URL.Path, "/upload") {
			f.serveObjects(w, r)
			return
		}
		f.handle(w, r)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w, err := ForBox(ctx, f.client(), api.Block{
		ID: "blk_test", Name: "data", Size: api.FormatBlockSize(size), FS: api.BlockFSExt4,
	}, "w1", "t1")
	if err != nil {
		t.Fatalf("ForBox: %v", err)
	}
	defer w.Abort(context.Background())
	w.beginClose()
	w.StartMaintenance(ctx)

	done := make(chan error, 1)
	go func() {
		_, err := w.WriteAt(make([]byte, 64*pageSize), 0)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("WriteAt: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("WriteAt deadlocked while closing with a full write layer")
	}
	deadline := time.Now().Add(5 * time.Second)
	for commitCount(f) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := commitCount(f); got == 0 {
		t.Fatal("closing writer did not publish when the write layer filled up")
	}
}

func TestPaceDelayGrowsExponentiallyWithoutHardCap(t *testing.T) {
	oldPace := basePaceDelay
	basePaceDelay = 200 * time.Millisecond
	defer func() { basePaceDelay = oldPace }()

	const soft = int64(1 << 30)
	if got := paceDelay(soft, soft); got != 0 {
		t.Fatalf("paceDelay at soft = %v, want 0", got)
	}
	if got := paceDelay(soft+soft/2, soft); got <= 0 {
		t.Fatalf("paceDelay above soft = %v, want > 0", got)
	}
	d1 := paceDelay(soft+soft/2, soft)
	d2 := paceDelay(2*soft, soft)
	d3 := paceDelay(10*soft, soft)
	if d2 <= d1 || d3 <= d2 {
		t.Fatalf("paceDelay is not growing: d1=%v d2=%v d3=%v", d1, d2, d3)
	}
	if d3 <= time.Minute {
		t.Fatalf("paceDelay at 10x soft = %v, want exponential growth beyond a minute", d3)
	}
}

func TestWritesAboveSoftLimitDoNotReturnNoSpaceWhilePublishIsBlocked(t *testing.T) {
	oldSoft, oldPace := unpublishedSoftLimit, basePaceDelay
	unpublishedSoftLimit = 8 * pageSize
	basePaceDelay = time.Millisecond
	defer func() {
		unpublishedSoftLimit = oldSoft
		basePaceDelay = oldPace
	}()

	const size = int64(1 << 20)
	w, f := newFakeWriter(t, size)
	w.StartMaintenance(context.Background())

	// Simulate a long checkpoint or compaction holding the publish lock:
	// the background loop cannot rotate the active layer while this is held.
	w.pubMu.Lock()
	locked := true
	defer func() {
		if locked {
			w.pubMu.Unlock()
		}
	}()

	for page := int64(0); page < 24; page++ {
		if _, err := w.WriteAt(make([]byte, pageSize), page*pageSize); err != nil {
			t.Fatalf("write page %d above soft limit: %v", page, err)
		}
	}
	w.mu.Lock()
	unpublished := w.unpublished
	w.mu.Unlock()
	if unpublished <= unpublishedSoftLimit {
		t.Fatalf("unpublished = %d, want above soft limit %d", unpublished, unpublishedSoftLimit)
	}
	if got := commitCount(f); got != 0 {
		t.Fatalf("commits = %d while publish lock held, want 0", got)
	}
	w.pubMu.Unlock()
	locked = false
	w.StopMaintenance()
}

func TestCompactionAndPublishDoNotStageConcurrently(t *testing.T) {
	const size = int64(1 << 20)
	f := newFakeBlockPlatform(t, size)

	var mu sync.Mutex
	armed := false
	blockedKeys := map[string]bool{}
	uploadStarted := make(chan struct{})
	releaseUpload := make(chan struct{})
	var uploadOnce sync.Once
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stage") && r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err == nil {
				r.Body.Close()
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				var req api.BlockStageRequest
				if json.Unmarshal(body, &req) == nil {
					mu.Lock()
					if armed {
						for _, o := range req.Objects {
							blockedKeys[o.Key] = true
						}
					}
					mu.Unlock()
				}
			}
		}
		if r.URL.Path == "/upload" && r.Method == http.MethodPut {
			key := r.URL.Query().Get("key")
			mu.Lock()
			block := blockedKeys[key]
			mu.Unlock()
			if block {
				uploadOnce.Do(func() { close(uploadStarted) })
				<-releaseUpload
			}
		}
		if strings.HasPrefix(r.URL.Path, "/obj") || strings.HasPrefix(r.URL.Path, "/upload") {
			f.serveObjects(w, r)
			return
		}
		f.handle(w, r)
	})

	w, err := ForBox(context.Background(), f.client(), api.Block{
		ID: "blk_test", Name: "data", Size: api.FormatBlockSize(size), FS: api.BlockFSExt4,
	}, "w1", "t1")
	if err != nil {
		t.Fatalf("ForBox: %v", err)
	}
	defer w.Abort(context.Background())
	ctx := context.Background()
	fill := func(value byte) []byte {
		b := make([]byte, pageSize)
		for i := range b {
			b[i] = value
		}
		return b
	}
	for page := int64(0); page < 4; page++ {
		if _, err := w.WriteAt(fill(byte(0x10+page)), page*pageSize); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if err := w.Publish(ctx); err != nil {
		t.Fatalf("publish: %v", err)
	}
	for page := int64(1); page < 4; page++ {
		if _, err := w.WriteAt(fill(0x70+byte(page)), page*pageSize); err != nil {
			t.Fatalf("write overwrite: %v", err)
		}
	}
	if err := w.Publish(ctx); err != nil {
		t.Fatalf("publish overwrite: %v", err)
	}

	mu.Lock()
	armed = true
	mu.Unlock()
	compactDone := make(chan error, 1)
	go func() { compactDone <- w.maybeCompact(ctx) }()
	select {
	case <-uploadStarted:
	case err := <-compactDone:
		t.Fatalf("compaction finished before upload blocked: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("compaction did not reach its upload")
	}
	mu.Lock()
	armed = false
	mu.Unlock()

	before := commitCount(f)
	if _, err := w.WriteAt(fill(0x33), 0); err != nil {
		t.Fatalf("write during compaction: %v", err)
	}
	publishDone := make(chan error, 1)
	go func() { publishDone <- w.Publish(ctx) }()
	select {
	case err := <-publishDone:
		close(releaseUpload)
		t.Fatalf("publish staged/committed while compaction was still uploading: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(releaseUpload)
	select {
	case err := <-compactDone:
		if err != nil {
			t.Fatalf("compaction: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("compaction did not finish")
	}
	select {
	case err := <-publishDone:
		if err != nil {
			t.Fatalf("publish after compaction: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("publish did not finish after compaction")
	}
	if got := commitCount(f); got != before+2 {
		t.Fatalf("commits = %d, want %d (compaction then publish)", got, before+2)
	}
	got := make([]byte, pageSize)
	if _, err := w.ReadAt(got, 0); err != nil {
		t.Fatalf("read after compaction: %v", err)
	}
	if got[0] != 0x33 {
		t.Fatalf("page 0 byte = %#x, want 0x33", got[0])
	}
}

func TestPacingUnblocksWhenClosing(t *testing.T) {
	oldSoft, oldPace := unpublishedSoftLimit, basePaceDelay
	unpublishedSoftLimit = pageSize
	basePaceDelay = time.Hour
	defer func() {
		unpublishedSoftLimit = oldSoft
		basePaceDelay = oldPace
	}()

	const size = int64(1 << 20)
	w, _ := newFakeWriter(t, size)
	if _, err := w.WriteAt(make([]byte, 2*pageSize), 0); err != nil {
		t.Fatalf("write above soft limit: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := w.WriteAt(make([]byte, pageSize), 2*pageSize)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("write was not paced: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	w.beginClose()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("write while closing: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("write stayed blocked in pacing after close began")
	}
}
