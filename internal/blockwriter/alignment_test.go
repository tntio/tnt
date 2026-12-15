package blockwriter

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
)

func setTestCache(t *testing.T, slots string) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("TNT_BLOCK_CACHE_DIR", root)
	t.Setenv("TNT_BLOCK_CACHE_SLOTS", slots)
	t.Setenv("TNT_BLOCK_CACHE_BYTES", "")
	return root
}

func slotFiles(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "slots"))
	if err != nil {
		t.Fatalf("read slots: %v", err)
	}
	out := []string{}
	for _, e := range entries {
		if !e.IsDir() && !strings.HasPrefix(e.Name(), ".tmp-") {
			out = append(out, filepath.Join(root, "slots", e.Name()))
		}
	}
	return out
}

func TestSharedCacheRefetchesCorruptAndTornEntries(t *testing.T) {
	root := setTestCache(t, "2")
	payload := []byte("abcdefghijklmnopqrstuvwxyz0123456789")
	calls := 0
	fetch := func() ([]byte, error) {
		calls++
		return append([]byte(nil), payload...), nil
	}
	got, err := fetchSharedRange("blocks/t/a.pack", 0, int64(len(payload)), fetch)
	if err != nil || string(got) != string(payload) || calls != 1 {
		t.Fatalf("first fetch = %q, %v calls=%d", got, err, calls)
	}
	files := slotFiles(t, root)
	if len(files) != 1 {
		t.Fatalf("slot files after first fetch = %v, want 1", files)
	}
	// Corrupt the data bytes; the checksum must turn the slot into a miss.
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatalf("read slot: %v", err)
	}
	raw[len(raw)-1] ^= 0xff
	if err := os.WriteFile(files[0], raw, 0600); err != nil {
		t.Fatalf("corrupt slot: %v", err)
	}
	got, err = fetchSharedRange("blocks/t/a.pack", 0, int64(len(payload)), fetch)
	if err != nil || string(got) != string(payload) || calls != 2 {
		t.Fatalf("refetch after corruption = %q, %v calls=%d", got, err, calls)
	}
	// A torn header (every slot in the set) is also a miss.
	files = slotFiles(t, root)
	if len(files) == 0 {
		t.Fatal("no slot files after refetch")
	}
	for _, file := range files {
		if err := os.WriteFile(file, []byte("torn"), 0600); err != nil {
			t.Fatalf("tear slot: %v", err)
		}
	}
	got, err = fetchSharedRange("blocks/t/a.pack", 0, int64(len(payload)), fetch)
	if err != nil || string(got) != string(payload) || calls != 3 {
		t.Fatalf("refetch after torn header = %q, %v calls=%d", got, err, calls)
	}

	// With two slots, a third range evicts one of the older slots and the
	// reported capacity stays bounded by slots * slot size.
	keyB, dataB := "blocks/t/b.pack", []byte("bbbbbbbbbbbbbbbb")
	keyC, dataC := "blocks/t/c.pack", []byte("cccccccccccccccccccccccccccccccc")
	if _, err := fetchSharedRange(keyB, 0, int64(len(dataB)), func() ([]byte, error) { return dataB, nil }); err != nil {
		t.Fatalf("fetch b: %v", err)
	}
	if _, err := fetchSharedRange(keyC, 0, int64(len(dataC)), func() ([]byte, error) { return dataC, nil }); err != nil {
		t.Fatalf("fetch c: %v", err)
	}
	if files = slotFiles(t, root); len(files) > 2 {
		t.Fatalf("slot files exceed configured slots: %v", files)
	}
	status, err := BlockCacheStatus()
	if err != nil {
		t.Fatalf("cache status: %v", err)
	}
	if status.Slots != 2 || status.CapacityBytes != 2*slotBytes || status.Entries > 2 || status.Bytes <= 0 {
		t.Fatalf("cache status = %+v", status)
	}
	before := calls
	if _, err := fetchSharedRange(keyC, 0, int64(len(dataC)), func() ([]byte, error) {
		calls++
		return nil, fmt.Errorf("unexpected refetch")
	}); err != nil {
		t.Fatalf("cached fetch c: %v", err)
	}
	if calls != before {
		t.Fatalf("cached range was refetched: calls %d -> %d", before, calls)
	}
}

func TestSharedCacheSerializesConcurrentMiss(t *testing.T) {
	setTestCache(t, "4")
	payload := []byte("concurrent payload")
	var calls atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			data, err := fetchSharedRange("blocks/t/concurrent.pack", 0, int64(len(payload)), func() ([]byte, error) {
				calls.Add(1)
				return append([]byte(nil), payload...), nil
			})
			if err != nil {
				errs <- err
				return
			}
			if string(data) != string(payload) {
				errs <- fmt.Errorf("got %q", data)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("concurrent misses fetched %d times, want 1", got)
	}
}

func TestPrewarmVerifiesEveryExtentChecksum(t *testing.T) {
	setTestCache(t, "4")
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
	w, err := ForBox(ctx, f.client(), block, "w1", "t1")
	if err != nil {
		t.Fatalf("ForBox: %v", err)
	}
	for _, page := range []int64{0, 3} {
		data := make([]byte, pageSize)
		for i := range data {
			data[i] = byte(page*10 + int64(i%7) + 1)
		}
		if _, err := w.WriteAt(data, page*pageSize); err != nil {
			t.Fatalf("write page %d: %v", page, err)
		}
	}
	if err := w.Publish(ctx); err != nil {
		t.Fatalf("publish: %v", err)
	}
	res, err := Prewarm(ctx, f.client(), block)
	if err != nil {
		t.Fatalf("prewarm: %v", err)
	}
	if res.Packs != 1 || res.Bytes != 2*pageSize || res.Extents != 2 || res.Verified != 2 {
		t.Fatalf("prewarm result = %+v", res)
	}

	if _, err := ClearBlockCache(); err != nil {
		t.Fatalf("clear cache: %v", err)
	}
	// Corrupt one byte of the pack in the object store; full extent
	// verification must catch it even with a clean cache.
	f.mu.Lock()
	manifest := f.manifests[f.head]
	packKey := ""
	for _, e := range manifest.Extents {
		if !e.Zero {
			packKey = e.Pack
			break
		}
	}
	f.objects[packKey][0] ^= 0xff
	f.mu.Unlock()
	if _, err := Prewarm(ctx, f.client(), block); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("prewarm with corrupted pack err = %v, want checksum mismatch", err)
	}
}

func TestCompactionLeavesInheritedPacksAlone(t *testing.T) {
	const size = int64(1 << 20)
	f := newFakeBlockPlatform(t, size)
	f.blockID = "blk_child"
	inheritedKey := "blocks/parent/p.pack"
	inheritedData := make([]byte, 4*pageSize)
	for page := int64(0); page < 4; page++ {
		for i := int64(0); i < pageSize; i++ {
			inheritedData[page*pageSize+i] = byte(0x20 + page*10 + i%7)
		}
	}
	f.objects[inheritedKey] = inheritedData
	f.owners[inheritedKey] = "blk_parent"
	inheritedManifest := &api.BlockManifest{
		Size: size, FS: api.BlockFSExt4,
		Extents: []api.BlockExtent{{
			Start: 0, Length: pageSize, Pack: inheritedKey, Offset: 0,
			SHA256: sha256Hex(inheritedData[:pageSize]),
		}},
	}
	f.head = "blocks/parent/m.manifest"
	f.manifests[f.head] = inheritedManifest
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/obj") || strings.HasPrefix(r.URL.Path, "/upload") {
			f.serveObjects(w, r)
			return
		}
		f.handle(w, r)
	})
	ctx := context.Background()
	block := api.Block{ID: "blk_child", Name: "data", Size: api.FormatBlockSize(size), FS: api.BlockFSExt4}
	w, err := ForBox(ctx, f.client(), block, "w1", "t1")
	if err != nil {
		t.Fatalf("ForBox: %v", err)
	}
	// The inherited pack is sparse (only one of its four pages is live),
	// but it belongs to the parent, so forced compaction must not touch it.
	res, err := w.compactPass(ctx, true)
	if err != nil {
		t.Fatalf("compact inherited: %v", err)
	}
	if res.Changed || f.commits != 0 {
		t.Fatalf("forced compaction rewrote inherited pack: result=%+v commits=%d", res, f.commits)
	}
	got := make([]byte, pageSize)
	if _, err := w.ReadAt(got, 0); err != nil {
		t.Fatalf("read inherited: %v", err)
	}
	if string(got) != string(inheritedData[:pageSize]) {
		t.Fatal("inherited page changed")
	}

	fill := func(v byte) []byte {
		b := make([]byte, pageSize)
		for i := range b {
			b[i] = v
		}
		return b
	}
	for page := int64(1); page <= 4; page++ {
		if _, err := w.WriteAt(fill(byte(0x40+page)), page*pageSize); err != nil {
			t.Fatalf("write own page %d: %v", page, err)
		}
	}
	if err := w.Publish(ctx); err != nil {
		t.Fatalf("publish own pack: %v", err)
	}
	for page := int64(2); page <= 4; page++ {
		if _, err := w.WriteAt(fill(byte(0x70+page)), page*pageSize); err != nil {
			t.Fatalf("overwrite page %d: %v", page, err)
		}
	}
	if err := w.Publish(ctx); err != nil {
		t.Fatalf("publish sparse own pack: %v", err)
	}
	before := w.manifest
	ownPacks := map[string]bool{}
	for _, e := range before.Extents {
		if !e.Zero && e.Pack != inheritedKey {
			ownPacks[e.Pack] = true
		}
	}
	if len(ownPacks) != 2 {
		t.Fatalf("own packs before compaction = %v, want 2", ownPacks)
	}
	res, err = w.compactPass(ctx, true)
	if err != nil {
		t.Fatalf("forced compact own: %v", err)
	}
	if !res.Changed || res.PacksBefore != 3 || res.PacksAfter != 2 {
		t.Fatalf("forced compact result = %+v, want 3 -> 2 packs", res)
	}
	after := w.manifest
	seenInherited := false
	newPacks := map[string]bool{}
	for _, e := range after.Extents {
		if e.Pack == inheritedKey {
			seenInherited = true
			continue
		}
		newPacks[e.Pack] = true
		if f.owners[e.Pack] != "blk_child" {
			t.Fatalf("compacted pack %s owner = %q, want blk_child", e.Pack, f.owners[e.Pack])
		}
	}
	if !seenInherited {
		t.Fatal("compaction dropped the inherited pack")
	}
	for pack := range ownPacks {
		if newPacks[pack] {
			t.Fatalf("own pack %s was not rewritten", pack)
		}
	}
	wantPages := map[int64]byte{0: 0x20, 1: 0x41, 2: 0x72, 3: 0x73, 4: 0x74}
	for page, want := range wantPages {
		got := make([]byte, pageSize)
		if _, err := w.ReadAt(got, page*pageSize); err != nil {
			t.Fatalf("read page %d: %v", page, err)
		}
		if got[0] != want {
			t.Fatalf("page %d first byte = %x, want %x", page, got[0], want)
		}
	}
}

func TestCompactionPartiallyDrainsSparsePack(t *testing.T) {
	oldBudget, oldPartial := compactBudgetBytes, compactMinPartialBytes
	compactBudgetBytes, compactMinPartialBytes = 32<<10, 16<<10
	defer func() { compactBudgetBytes, compactMinPartialBytes = oldBudget, oldPartial }()

	const size = int64(1 << 20)
	w, _ := newFakeWriter(t, size)
	ctx := context.Background()
	fill := func(v byte) []byte {
		b := make([]byte, pageSize)
		for i := range b {
			b[i] = v
		}
		return b
	}
	for page := int64(0); page < 64; page++ {
		if _, err := w.WriteAt(fill(byte(0x10+page)), page*pageSize); err != nil {
			t.Fatalf("write page %d: %v", page, err)
		}
	}
	if err := w.Publish(ctx); err != nil {
		t.Fatalf("publish old pack: %v", err)
	}
	for page := int64(16); page < 64; page++ {
		if _, err := w.WriteAt(fill(byte(0x80+page)), page*pageSize); err != nil {
			t.Fatalf("overwrite page %d: %v", page, err)
		}
	}
	if err := w.Publish(ctx); err != nil {
		t.Fatalf("publish new pack: %v", err)
	}
	before := w.manifest
	oldPack := before.Extents[0].Pack
	res, err := w.compactPass(ctx, false)
	if err != nil {
		t.Fatalf("compact: %v", err)
	}
	if !res.Changed || res.RewrittenBytes != compactBudgetBytes {
		t.Fatalf("partial drain result = %+v, want %d rewritten bytes", res, compactBudgetBytes)
	}
	if res.PacksBefore != 2 || res.PacksAfter != 3 {
		t.Fatalf("partial drain packs = %d -> %d, want 2 -> 3", res.PacksBefore, res.PacksAfter)
	}
	after := w.manifest
	oldStillLive := false
	newCompactPack := false
	for _, e := range after.Extents {
		if e.Pack == oldPack {
			oldStillLive = true
		} else if e.Pack != before.Extents[len(before.Extents)-1].Pack {
			newCompactPack = true
		}
	}
	if !oldStillLive || !newCompactPack {
		t.Fatalf("partial drain did not keep remaining old extents and add a compacted pack: %+v", after.Extents)
	}
	for page := int64(0); page < 64; page++ {
		got := make([]byte, pageSize)
		if _, err := w.ReadAt(got, page*pageSize); err != nil {
			t.Fatalf("read page %d: %v", page, err)
		}
		want := byte(0x10 + page)
		if page >= 16 {
			want = byte(0x80 + page)
		}
		if got[0] != want || got[len(got)-1] != want {
			t.Fatalf("page %d = %x..%x, want %x", page, got[0], got[len(got)-1], want)
		}
	}
}

func TestCrowdedWindowsSelectsBoundedWindows(t *testing.T) {
	extents := []api.BlockExtent{}
	for i := 0; i < 17; i++ {
		extents = append(extents, api.BlockExtent{Start: int64(i) * api.BlockExtentSize, Length: api.BlockExtentSize})
	}
	for i := 0; i < 16; i++ {
		extents = append(extents, api.BlockExtent{Start: 2<<20 + int64(i)*api.BlockExtentSize, Length: api.BlockExtentSize})
	}
	windows := crowdedWindows(extents, 4<<20, 2<<20)
	if len(windows) != 1 || windows[0].start != 0 || windows[0].end != 1<<20 {
		t.Fatalf("crowded windows = %+v", windows)
	}
	if none := crowdedWindows(extents, 4<<20, 64<<10); len(none) != 0 {
		t.Fatalf("window larger than budget was selected: %+v", none)
	}
}

func TestCompactionCopiesInheritedPackForCrowdedWindow(t *testing.T) {
	oldTrigger := compactExtentTrigger
	compactExtentTrigger = 10
	defer func() { compactExtentTrigger = oldTrigger }()

	const size = int64(1 << 20)
	f := newFakeBlockPlatform(t, size)
	f.blockID = "blk_child"
	inheritedKey := "blocks/parent/p.pack"
	packData := make([]byte, 17*api.BlockExtentSize)
	extents := make([]api.BlockExtent, 0, 17)
	for i := 0; i < 17; i++ {
		off := int64(i) * api.BlockExtentSize
		copy(packData[off:off+api.BlockExtentSize], []byte{byte(0x30 + i)})
		extents = append(extents, api.BlockExtent{
			Start: off, Length: api.BlockExtentSize, Pack: inheritedKey, Offset: off,
			SHA256: sha256Hex(packData[off : off+api.BlockExtentSize]),
		})
	}
	f.objects[inheritedKey] = packData
	f.owners[inheritedKey] = "blk_parent"
	f.head = "blocks/parent/m.manifest"
	f.manifests[f.head] = &api.BlockManifest{Size: size, FS: api.BlockFSExt4, Extents: extents}
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/obj") || strings.HasPrefix(r.URL.Path, "/upload") {
			f.serveObjects(w, r)
			return
		}
		f.handle(w, r)
	})
	ctx := context.Background()
	block := api.Block{ID: "blk_child", Name: "data", Size: api.FormatBlockSize(size), FS: api.BlockFSExt4}
	w, err := ForBox(ctx, f.client(), block, "w1", "t1")
	if err != nil {
		t.Fatalf("ForBox: %v", err)
	}
	res, err := w.compactPass(ctx, true)
	if err != nil {
		t.Fatalf("compact crowded window: %v", err)
	}
	if !res.Changed || res.PacksBefore != 1 || res.PacksAfter != 1 || res.RewrittenBytes != int64(17*api.BlockExtentSize) {
		t.Fatalf("crowded window result = %+v", res)
	}
	after := w.manifest
	if len(after.Extents) != 1 || after.Extents[0].Pack == inheritedKey {
		t.Fatalf("crowded window was not coalesced into a new pack: %+v", after.Extents)
	}
	newPack := after.Extents[0].Pack
	if f.owners[newPack] != "blk_child" {
		t.Fatalf("crowded window pack owner = %q, want blk_child", f.owners[newPack])
	}
	for page := int64(0); page < 17; page++ {
		got := make([]byte, api.BlockExtentSize)
		if _, err := w.ReadAt(got, page*api.BlockExtentSize); err != nil {
			t.Fatalf("read page %d: %v", page, err)
		}
		if got[0] != byte(0x30+page) {
			t.Fatalf("page %d first byte = %x, want %x", page, got[0], byte(0x30+page))
		}
	}
}
