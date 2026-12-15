package blockwriter

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
)

const (
	pageSize           = api.BlockExtentSize
	checkpointEvery    = 10 * time.Second
	checkpointDirty    = int64(64 << 20)
	checkpointAge      = time.Minute
	heartbeatEvery     = 10 * time.Second
	stageUploadTTLMax  = 5 * time.Minute
	rangeSize          = int64(1 << 20)
	rangeCacheSlots    = 64
	extentChunkSize    = int64(1 << 20)
	heartbeatFailLimit = 3
	readerRefreshEvery = 30 * time.Second
)

var (
	// unpublishedSoftLimit and unpublishedHardLimit bound the bytes a writer
	// may leave unpublished. The soft limit slows writes down; the hard limit
	// makes them wait for a durable checkpoint. Variables rather than constants
	// so tests can lower them without touching filesystem limits.
	unpublishedSoftLimit int64 = 1 << 30
	unpublishedHardLimit int64 = 2 << 30
)

var (
	// ErrLeaseLost says the platform no longer accepts this writer.
	ErrLeaseLost = errors.New("block writer lease lost")
	// ErrNoSpace says the unpublished write layer is full and no checkpoint is
	// making progress.
	ErrNoSpace = errors.New("too many unpublished block writes")
)

// rangeKey identifies one 1 MiB range of a pack object.
type rangeKey struct {
	pack  string
	index int64
}

// rangeCall joins concurrent misses of the same range.
type rangeCall struct {
	done chan struct{}
	data []byte
	err  error
}

// rangeCache is a bounded, per-writer cache of immutable pack ranges.
type rangeCache struct {
	mu       sync.Mutex
	max      int
	entries  map[rangeKey]*list.Element
	lru      *list.List
	inflight map[rangeKey]*rangeCall
}

type rangeEntry struct {
	key  rangeKey
	data []byte
}

func newRangeCache(max int) *rangeCache {
	if max <= 0 {
		max = rangeCacheSlots
	}
	return &rangeCache{
		max: max, entries: map[rangeKey]*list.Element{}, lru: list.New(),
		inflight: map[rangeKey]*rangeCall{},
	}
}

func (c *rangeCache) get(key rangeKey, fetch func() ([]byte, error)) ([]byte, error) {
	c.mu.Lock()
	if el, ok := c.entries[key]; ok {
		c.lru.MoveToFront(el)
		data := el.Value.(*rangeEntry).data
		c.mu.Unlock()
		return data, nil
	}
	if call, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		<-call.done
		return call.data, call.err
	}
	call := &rangeCall{done: make(chan struct{})}
	c.inflight[key] = call
	c.mu.Unlock()

	data, err := fetch()

	c.mu.Lock()
	delete(c.inflight, key)
	if err == nil {
		el := c.lru.PushFront(&rangeEntry{key: key, data: data})
		c.entries[key] = el
		for c.lru.Len() > c.max {
			back := c.lru.Back()
			if back == nil {
				break
			}
			c.lru.Remove(back)
			delete(c.entries, back.Value.(*rangeEntry).key)
		}
	}
	call.data, call.err = data, err
	close(call.done)
	c.mu.Unlock()
	return data, err
}

// writeLayer is one local COW layer of sparse 4 KiB pages.
type writeLayer struct {
	file  *os.File
	dirty map[int64]bool // page contents live in file
	zero  map[int64]bool // page reads as zero and is not uploaded
}

func newWriteLayer(size int64) (*writeLayer, error) {
	f, err := os.CreateTemp("", "tnt-block-*")
	if err != nil {
		return nil, err
	}
	if err := f.Truncate(size); err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	return &writeLayer{file: f, dirty: map[int64]bool{}, zero: map[int64]bool{}}, nil
}

func (l *writeLayer) pages() int {
	if l == nil {
		return 0
	}
	return len(l.dirty) + len(l.zero)
}

func (l *writeLayer) close() {
	if l == nil {
		return
	}
	if l.file != nil {
		name := l.file.Name()
		l.file.Close()
		os.Remove(name)
		l.file = nil
	}
}

// Writer is one block's writer: a sparse local write layer over the
// published head, with checkpoints straight to the object store.
type Writer struct {
	client      *api.Client
	block       api.Block
	size        int64
	fs          string
	readOnly    bool
	localWrites bool
	readerID    string
	epoch       int64
	writer      string
	ticket      string
	head        string
	lease       api.BlockLease

	mu          sync.Mutex
	manifest    *api.BlockManifest
	objectURLs  map[string]string
	objectSize  map[string]int64
	objectOwner map[string]string
	// verified records extent checksums already checked. Packs are immutable,
	// so one check is good for the rest of the writer's life.
	verified map[string]bool

	// active receives new writes. frozen is a cut being published or waiting
	// to be folded back after a failed publication.
	active *writeLayer
	frozen *writeLayer

	unpublished int64
	lastPublish time.Time
	failed      error
	durableCh   chan struct{}

	// writeMu serializes writes and layer rotations, so a page is never split
	// across a cut. Network I/O never holds writeMu or mu.
	writeMu sync.Mutex
	// pubMu serializes publications and compaction passes.
	pubMu sync.Mutex

	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
	wake     chan struct{}

	rangeCache *rangeCache
	prefetchMu sync.Mutex
	prefetch   map[rangeKey]bool
	lastRange  map[string]int64
}

func randomID(prefix string, n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(buf), nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ForLocal claims the block as a local writer and opens its head.
func ForLocal(ctx context.Context, client *api.Client, block api.Block) (*Writer, error) {
	writerID, err := randomID("client_", 6)
	if err != nil {
		return nil, err
	}
	lease, err := client.ClaimBlock(ctx, block.ID, writerID)
	if err != nil {
		return nil, err
	}
	w, err := newWriter(ctx, client, lease.Block, lease.Writer, lease.Ticket)
	if err != nil {
		_ = client.FailBlock(context.Background(), block.ID, lease.Writer, lease.Ticket, lease.Epoch, "could not open the block")
		return nil, err
	}
	return w, nil
}

// ForRead opens a block's published head for reading only. It does not claim
// a writer lease and does not modify any block metadata.
func ForRead(ctx context.Context, client *api.Client, block api.Block) (*Writer, error) {
	return newReadWriter(ctx, client, block, false)
}

// ForReadMount opens a read-only mount of a block's published head. Kernel
// filesystem journal replay may write to a temporary local overlay so a live
// snapshot becomes consistent; the overlay is never uploaded or published.
func ForReadMount(ctx context.Context, client *api.Client, block api.Block) (*Writer, error) {
	return newReadWriter(ctx, client, block, true)
}

func newReadWriter(ctx context.Context, client *api.Client, block api.Block, localWrites bool) (*Writer, error) {
	size, err := api.ParseBlockSize(block.Size)
	if err != nil {
		return nil, err
	}
	var active *writeLayer
	if localWrites {
		active, err = newWriteLayer(size)
		if err != nil {
			return nil, fmt.Errorf("make the read overlay: %w", err)
		}
	}
	w := &Writer{
		client: client, block: block, size: size, fs: block.FS,
		readOnly: true, localWrites: localWrites, active: active,
		objectURLs: map[string]string{}, objectSize: map[string]int64{}, objectOwner: map[string]string{},
		verified: map[string]bool{}, durableCh: make(chan struct{}),
		stop: make(chan struct{}), wake: make(chan struct{}, 1),
		rangeCache: newRangeCache(rangeCacheSlots),
		prefetch:   map[rangeKey]bool{}, lastRange: map[string]int64{},
	}
	snap, err := client.CreateReader(ctx, block.ID)
	if err != nil {
		w.cleanupLayers()
		return nil, err
	}
	w.readerID = snap.ReaderID
	w.applySnapshot(snap)
	return w, nil
}

// ForBox opens a block with the lease the platform gave the box.
func ForBox(ctx context.Context, client *api.Client, block api.Block, writer, ticket string) (*Writer, error) {
	return newWriter(ctx, client, block, writer, ticket)
}

func newWriter(ctx context.Context, client *api.Client, block api.Block, writer, ticket string) (*Writer, error) {
	size, err := api.ParseBlockSize(block.Size)
	if err != nil {
		return nil, err
	}
	active, err := newWriteLayer(size)
	if err != nil {
		return nil, fmt.Errorf("make the write layer: %w", err)
	}
	w := &Writer{
		client: client, block: block, size: size, fs: block.FS,
		writer: writer, ticket: ticket,
		objectURLs: map[string]string{}, objectSize: map[string]int64{}, objectOwner: map[string]string{},
		verified:    map[string]bool{},
		active:      active,
		lastPublish: time.Now(),
		durableCh:   make(chan struct{}),
		stop:        make(chan struct{}),
		wake:        make(chan struct{}, 1),
		rangeCache:  newRangeCache(rangeCacheSlots),
		prefetch:    map[rangeKey]bool{},
		lastRange:   map[string]int64{},
	}
	open, err := w.openState(ctx)
	if err != nil {
		w.cleanupLayers()
		return nil, err
	}
	w.applyOpen(open)
	return w, nil
}

func (w *Writer) cleanupLayers() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.active != nil {
		w.active.close()
		w.active = nil
	}
	if w.frozen != nil {
		w.frozen.close()
		w.frozen = nil
	}
}

func (w *Writer) recountUnpublishedLocked() {
	w.unpublished = int64(w.active.pages()+w.frozen.pages()) * pageSize
}

// openState fetches the head manifest and signed URLs without touching the
// writer's current state, so a read URL can be refreshed while writes continue.
func (w *Writer) openState(ctx context.Context) (*api.BlockOpen, error) {
	open, err := w.client.OpenBlock(ctx, w.block.ID, w.writer, w.ticket, w.epoch)
	if err != nil {
		return nil, err
	}
	return open, nil
}

func (w *Writer) urlsFromOpen(open *api.BlockOpen) (map[string]string, map[string]int64, map[string]string) {
	urls := map[string]string{}
	sizes := map[string]int64{}
	owners := map[string]string{}
	if open.Head != "" {
		if open.ManifestURL != "" {
			urls[open.Head] = open.ManifestURL
		}
		sizes[open.Head] = int64(len(mustMarshalManifest(open.Manifest)))
	}
	for _, o := range open.Objects {
		if o.URL != "" {
			urls[o.Key] = o.URL
		}
		sizes[o.Key] = o.Size
		if o.Owner != "" {
			owners[o.Key] = o.Owner
		}
	}
	return urls, sizes, owners
}

func mustMarshalManifest(m *api.BlockManifest) []byte {
	if m == nil {
		return nil
	}
	raw, _ := json.Marshal(m)
	return raw
}

func snapshotObjects(snap *api.BlockSnapshot) (map[string]string, map[string]int64, map[string]string) {
	urls := map[string]string{}
	sizes := map[string]int64{}
	owners := map[string]string{}
	if snap == nil {
		return urls, sizes, owners
	}
	for _, o := range snap.Objects {
		if o.URL != "" {
			urls[o.Key] = o.URL
		}
		sizes[o.Key] = o.Size
		if o.Owner != "" {
			owners[o.Key] = o.Owner
		}
	}
	return urls, sizes, owners
}

func (w *Writer) applySnapshot(snap *api.BlockSnapshot) {
	urls, sizes, owners := snapshotObjects(snap)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.head = snap.Head
	w.manifest = snap.Manifest
	w.objectURLs = urls
	w.objectSize = sizes
	w.objectOwner = owners
}

func (w *Writer) applyOpen(open *api.BlockOpen) {
	urls, sizes, owners := w.urlsFromOpen(open)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lease = open.BlockLease
	w.epoch = open.BlockLease.Epoch
	w.head = open.Head
	w.manifest = open.Manifest
	w.objectURLs = urls
	w.objectSize = sizes
	w.objectOwner = owners
}

func (w *Writer) setFailedLocked(err error) {
	if w.failed == nil {
		w.failed = err
	}
	w.stopOnce.Do(func() { close(w.stop) })
}

func (w *Writer) failedErr() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.failed
}

func (w *Writer) signalWake() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// StartMaintenance starts the heartbeat and background checkpoint loop.
func (w *Writer) StartMaintenance(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		ticker := time.NewTicker(heartbeatEvery)
		defer ticker.Stop()
		lastHeartbeat := time.Now()
		consecutiveFailures := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-w.stop:
				return
			case <-ticker.C:
			case <-w.wake:
			}
			if ctx.Err() != nil {
				return
			}
			w.mu.Lock()
			failed := w.failed
			hasLease := w.writer != "" && w.ticket != ""
			w.mu.Unlock()
			if failed != nil {
				return
			}
			if w.readOnly {
				if time.Since(lastHeartbeat) >= readerRefreshEvery {
					lastHeartbeat = time.Now()
					if err := w.refreshURLs(ctx); err != nil {
						if ctx.Err() != nil {
							return
						}
						consecutiveFailures++
						if consecutiveFailures >= heartbeatFailLimit {
							w.mu.Lock()
							w.setFailedLocked(fmt.Errorf("%w: %v", ErrLeaseLost, err))
							w.mu.Unlock()
							return
						}
					} else {
						consecutiveFailures = 0
					}
				}
				continue
			}
			if hasLease && time.Since(lastHeartbeat) >= heartbeatEvery {
				lastHeartbeat = time.Now()
				if _, err := w.client.HeartbeatBlock(ctx, w.block.ID, w.writer, w.ticket, w.epoch); err != nil {
					if ctx.Err() != nil {
						return
					}
					consecutiveFailures++
					if consecutiveFailures >= heartbeatFailLimit {
						w.mu.Lock()
						w.setFailedLocked(fmt.Errorf("%w: %v", ErrLeaseLost, err))
						w.mu.Unlock()
						return
					}
				} else {
					consecutiveFailures = 0
				}
			}
			w.mu.Lock()
			dirty := w.active != nil && w.active.pages() > 0
			unpublished := w.unpublished
			age := time.Since(w.lastPublish)
			activeBytes := int64(w.active.pages()) * pageSize
			w.mu.Unlock()
			if dirty && (unpublished >= unpublishedHardLimit/2 || age >= checkpointAge || activeBytes >= checkpointDirty) {
				if err := w.Publish(ctx); err != nil && ctx.Err() == nil {
					if !errors.Is(err, ErrLeaseLost) {
						fmt.Fprintf(os.Stderr, "tnt block: background checkpoint failed: %v\n", err)
					}
				}
			}
			if ctx.Err() == nil {
				if err := w.maybeCompact(ctx); err != nil && ctx.Err() == nil {
					if !errors.Is(err, ErrLeaseLost) {
						fmt.Fprintf(os.Stderr, "tnt block: background compaction failed: %v\n", err)
					}
				}
			}
		}
	}()
}

// StopMaintenance stops the background loop and waits for it.
func (w *Writer) StopMaintenance() {
	w.stopOnce.Do(func() { close(w.stop) })
	w.wg.Wait()
}

// Refresh re-signs the read URLs before they expire.
func (w *Writer) Refresh(ctx context.Context) error {
	if w.readOnly {
		return w.refreshURLs(ctx)
	}
	open, err := w.client.OpenBlock(ctx, w.block.ID, w.writer, w.ticket, w.epoch)
	if err != nil {
		return err
	}
	urls, sizes, owners := w.urlsFromOpen(open)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lease = open.BlockLease
	w.head = open.Head
	w.manifest = open.Manifest
	w.objectURLs = urls
	w.objectSize = sizes
	w.objectOwner = owners
	return nil
}

func (w *Writer) refreshURLs(ctx context.Context) error {
	if w.readOnly {
		var snap *api.BlockSnapshot
		var err error
		if w.readerID != "" {
			snap, err = w.client.RefreshReader(ctx, w.block.ID, w.readerID)
		} else {
			snap, err = w.client.SnapshotBlock(ctx, w.block.ID)
		}
		if err != nil {
			return err
		}
		urls, sizes, owners := snapshotObjects(snap)
		w.mu.Lock()
		for k, v := range urls {
			w.objectURLs[k] = v
		}
		for k, v := range sizes {
			w.objectSize[k] = v
		}
		for k, v := range owners {
			w.objectOwner[k] = v
		}
		w.mu.Unlock()
		return nil
	}
	open, err := w.client.OpenBlock(ctx, w.block.ID, w.writer, w.ticket, w.epoch)
	if err != nil {
		return err
	}
	urls, sizes, owners := w.urlsFromOpen(open)
	w.mu.Lock()
	for k, v := range urls {
		w.objectURLs[k] = v
	}
	for k, v := range sizes {
		w.objectSize[k] = v
	}
	for k, v := range owners {
		w.objectOwner[k] = v
	}
	w.mu.Unlock()
	return nil
}

// Head returns the manifest key the writer is based on.
func (w *Writer) Head() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.head
}

// Block returns the block metadata.
func (w *Writer) Block() api.Block { return w.block }

// Empty says whether the block has no published filesystem yet.
func (w *Writer) Empty() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.manifest == nil
}

// ReadAt reads from the block's virtual disk.
func (w *Writer) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= w.size {
		return 0, io.EOF
	}
	if int64(len(p)) > w.size-off {
		p = p[:w.size-off]
	}
	total := 0
	for len(p) > 0 {
		page := off / pageSize
		pageOff := off % pageSize
		chunk := pageSize - pageOff
		if int64(len(p)) < chunk {
			chunk = int64(len(p))
		}
		buf := make([]byte, pageSize)
		if err := w.readPage(page, buf); err != nil {
			return total, err
		}
		copy(p[:chunk], buf[pageOff:pageOff+chunk])
		total += int(chunk)
		p = p[chunk:]
		off += chunk
	}
	return total, nil
}

func (w *Writer) readPage(page int64, out []byte) error {
	w.mu.Lock()
	if w.failed != nil {
		err := w.failed
		w.mu.Unlock()
		return err
	}
	readLayer := func(l *writeLayer) (bool, error) {
		if l == nil {
			return false, nil
		}
		if l.zero[page] {
			for i := range out {
				out[i] = 0
			}
			return true, nil
		}
		if l.dirty[page] {
			n, err := l.file.ReadAt(out, page*pageSize)
			if err != nil && err != io.EOF {
				return true, err
			}
			for i := n; i < len(out); i++ {
				out[i] = 0
			}
			return true, nil
		}
		return false, nil
	}
	if ok, err := readLayer(w.active); ok || err != nil {
		w.mu.Unlock()
		return err
	}
	if ok, err := readLayer(w.frozen); ok || err != nil {
		w.mu.Unlock()
		return err
	}
	manifest := w.manifest
	w.mu.Unlock()

	for i := range out {
		out[i] = 0
	}
	if manifest == nil {
		return nil
	}
	start := page * pageSize
	end := start + pageSize
	for _, e := range manifest.Extents {
		if e.Start >= end {
			break
		}
		if e.Start+e.Length <= start {
			continue
		}
		from := start
		if e.Start > from {
			from = e.Start
		}
		to := end
		if e.Start+e.Length < to {
			to = e.Start + e.Length
		}
		length := to - from
		if length <= 0 || e.Zero {
			continue
		}
		if err := w.verifyExtent(e); err != nil {
			return err
		}
		packOff := e.Offset + (from - e.Start)
		if err := w.readPackRange(e.Pack, packOff, length, out[from-start:from-start+length]); err != nil {
			return err
		}
	}
	return nil
}

// verifyExtent checks an extent's checksum once. New manifests split large
// extents into at most extentChunkSize pieces, so verifying one piece only
// touches its ranges rather than downloading a whole legacy pack extent.
func (w *Writer) verifyExtent(e api.BlockExtent) error {
	if e.SHA256 == "" || e.Length <= 0 || e.Length > extentChunkSize {
		return nil
	}
	key := fmt.Sprintf("%s:%d:%d:%s", e.Pack, e.Offset, e.Length, e.SHA256)
	w.mu.Lock()
	if w.verified[key] {
		w.mu.Unlock()
		return nil
	}
	w.mu.Unlock()
	data := make([]byte, e.Length)
	if err := w.readPackRange(e.Pack, e.Offset, e.Length, data); err != nil {
		return err
	}
	if sha256Hex(data) != e.SHA256 {
		return fmt.Errorf("checksum mismatch in pack %s", e.Pack)
	}
	w.mu.Lock()
	w.verified[key] = true
	w.mu.Unlock()
	return nil
}

func (w *Writer) packURLAndSize(pack string) (string, int64, error) {
	w.mu.Lock()
	url := w.objectURLs[pack]
	size, ok := w.objectSize[pack]
	w.mu.Unlock()
	if url != "" && ok {
		return url, size, nil
	}
	if err := w.refreshURLs(context.Background()); err != nil {
		if url == "" {
			return "", 0, fmt.Errorf("no read URL for pack %s", pack)
		}
	}
	w.mu.Lock()
	url = w.objectURLs[pack]
	size, ok = w.objectSize[pack]
	w.mu.Unlock()
	if url == "" {
		return "", 0, fmt.Errorf("no read URL for pack %s", pack)
	}
	if !ok {
		return "", 0, fmt.Errorf("no size for pack %s", pack)
	}
	return url, size, nil
}

func (w *Writer) fetchRange(pack string, index int64) ([]byte, error) {
	key := rangeKey{pack: pack, index: index}
	return w.rangeCache.get(key, func() ([]byte, error) {
		url, size, err := w.packURLAndSize(pack)
		if err != nil {
			return nil, err
		}
		start := index * rangeSize
		if start < 0 || start >= size {
			return nil, fmt.Errorf("range %d outside pack %s", index, pack)
		}
		end := start + rangeSize - 1
		if end >= size {
			end = size - 1
		}
		want := end - start + 1
		return fetchSharedRange(pack, index, want, func() ([]byte, error) {
			data, err := w.httpGetRange(url, start, end, size)
			if err != nil {
				// The signed URL may have expired. Re-sign and try once.
				if err2 := w.refreshURLs(context.Background()); err2 == nil {
					if url2, _, e := w.packURLAndSize(pack); e == nil && url2 != url {
						data, err = w.httpGetRange(url2, start, end, size)
					}
				}
			}
			if err != nil {
				return nil, fmt.Errorf("read range %d of pack %s: %w", index, pack, err)
			}
			return data, nil
		})
	})
}

func (w *Writer) httpGetRange(url string, start, end, size int64) ([]byte, error) {
	client := &http.Client{Timeout: 2 * time.Minute}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("object store answered %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	want := end - start + 1
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusOK {
		if int64(len(data)) < end+1 || int64(len(data)) != size {
			return nil, fmt.Errorf("object store answered %d bytes for range %d-%d of %d", len(data), start, end, size)
		}
		return data[start : end+1], nil
	}
	if int64(len(data)) != want {
		cr := resp.Header.Get("Content-Range")
		if cr != "" {
			return nil, fmt.Errorf("invalid range response %s, want %d bytes", cr, want)
		}
		return nil, fmt.Errorf("object store returned %d bytes for range %d-%d", len(data), start, end)
	}
	return data, nil
}

func (w *Writer) readPackRange(pack string, off, length int64, out []byte) error {
	if off < 0 || length < 0 || int64(len(out)) < length {
		return fmt.Errorf("invalid pack read range")
	}
	if length == 0 {
		return nil
	}
	first := off / rangeSize
	last := (off + length - 1) / rangeSize
	for index := first; index <= last; index++ {
		data, err := w.fetchRange(pack, index)
		if err != nil {
			return err
		}
		rangeStart := index * rangeSize
		copyStart := maxInt64(off, rangeStart)
		copyEnd := minInt64(off+length, rangeStart+int64(len(data)))
		if copyEnd <= copyStart {
			continue
		}
		copy(out[copyStart-off:copyEnd-off], data[copyStart-rangeStart:copyEnd-rangeStart])
	}
	w.observeSequential(pack, first, last)
	return nil
}

func (w *Writer) observeSequential(pack string, first, last int64) {
	w.prefetchMu.Lock()
	prev, seen := w.lastRange[pack]
	w.lastRange[pack] = last
	seq := seen && last == prev+1
	var fetch []int64
	if seq {
		for i := last + 1; i <= last+4; i++ {
			key := rangeKey{pack: pack, index: i}
			if w.prefetch[key] {
				continue
			}
			w.mu.Lock()
			size := w.objectSize[pack]
			w.mu.Unlock()
			if size <= 0 || i*rangeSize >= size {
				break
			}
			w.prefetch[key] = true
			fetch = append(fetch, i)
		}
	}
	w.prefetchMu.Unlock()
	for _, index := range fetch {
		index := index
		go func() {
			defer func() {
				w.prefetchMu.Lock()
				delete(w.prefetch, rangeKey{pack: pack, index: index})
				w.prefetchMu.Unlock()
			}()
			select {
			case <-w.stop:
				return
			default:
			}
			_, _ = w.fetchRange(pack, index)
		}()
	}
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// paceDelay slows writes above the soft threshold so they converge to the
// upload rate instead of hitting the hard limit in a burst.
func paceDelay(unpublished, limit int64) time.Duration {
	if limit <= 0 || unpublished*2 <= limit || unpublished >= limit {
		return 0
	}
	soft := limit / 2
	return time.Duration(int64(200*time.Millisecond) * (unpublished - soft) / (limit - soft))
}

func (w *Writer) waitForRoom() error {
	for {
		w.mu.Lock()
		if w.failed != nil {
			err := w.failed
			w.mu.Unlock()
			return err
		}
		if w.unpublished < unpublishedHardLimit {
			w.mu.Unlock()
			return nil
		}
		durable := w.durableCh
		publishing := w.frozen != nil
		w.mu.Unlock()
		w.signalWake()
		if !publishing {
			timer := time.NewTimer(2 * time.Second)
			select {
			case <-durable:
				timer.Stop()
			case <-w.stop:
				timer.Stop()
				if err := w.failedErr(); err != nil {
					return err
				}
				return context.Canceled
			case <-timer.C:
				w.mu.Lock()
				publishing = w.frozen != nil
				w.mu.Unlock()
				if !publishing {
					return ErrNoSpace
				}
			}
			continue
		}
		timer := time.NewTimer(15 * time.Second)
		select {
		case <-durable:
			timer.Stop()
		case <-w.stop:
			timer.Stop()
			if err := w.failedErr(); err != nil {
				return err
			}
			return context.Canceled
		case <-timer.C:
			timer.Stop()
		}
	}
}

// lockWritePage waits for unpublished room outside writeMu, then takes writeMu
// and returns with it held for one page-sized write. Waiting while holding
// writeMu deadlocks with Publish, which needs writeMu to rotate the layer.
func (w *Writer) lockWritePage(page int64) error {
	for {
		w.mu.Lock()
		if w.failed != nil {
			err := w.failed
			w.mu.Unlock()
			return err
		}
		tracked := w.active != nil && (w.active.dirty[page] || w.active.zero[page])
		full := !tracked && w.unpublished >= unpublishedHardLimit
		w.mu.Unlock()
		if full {
			if err := w.waitForRoom(); err != nil {
				return err
			}
			continue
		}
		w.writeMu.Lock()
		w.mu.Lock()
		if w.failed != nil {
			err := w.failed
			w.mu.Unlock()
			w.writeMu.Unlock()
			return err
		}
		tracked = w.active != nil && (w.active.dirty[page] || w.active.zero[page])
		full = !tracked && w.unpublished >= unpublishedHardLimit
		w.mu.Unlock()
		if full {
			w.writeMu.Unlock()
			if err := w.waitForRoom(); err != nil {
				return err
			}
			continue
		}
		return nil
	}
}

// writePageLocked writes one page slice while holding writeMu, then releases it.
func (w *Writer) writePageLocked(data []byte, page, pageOff int64) error {
	defer w.writeMu.Unlock()
	chunk := int64(len(data))
	fullPage := pageOff == 0 && chunk == pageSize
	var base []byte
	if !fullPage {
		base = make([]byte, pageSize)
		// A page already written in this layer can be read directly.
		w.mu.Lock()
		isZero := w.active.zero[page]
		isDirty := w.active.dirty[page]
		if isDirty {
			n, err := w.active.file.ReadAt(base, page*pageSize)
			if err != nil && err != io.EOF {
				w.mu.Unlock()
				return err
			}
			for i := n; i < len(base); i++ {
				base[i] = 0
			}
			w.mu.Unlock()
		} else {
			w.mu.Unlock()
			if !isZero {
				if err := w.readPage(page, base); err != nil {
					return err
				}
			}
		}
		copy(base[pageOff:pageOff+chunk], data)
	}
	w.mu.Lock()
	if w.failed != nil {
		err := w.failed
		w.mu.Unlock()
		return err
	}
	if !w.active.dirty[page] {
		if err := reserveFile(w.active.file, page*pageSize, pageSize); err != nil {
			w.mu.Unlock()
			return err
		}
	}
	if !fullPage {
		if _, err := w.active.file.WriteAt(base, page*pageSize); err != nil {
			w.mu.Unlock()
			return err
		}
	} else {
		if _, err := w.active.file.WriteAt(data, page*pageSize); err != nil {
			w.mu.Unlock()
			return err
		}
	}
	delete(w.active.zero, page)
	w.active.dirty[page] = true
	w.recountUnpublishedLocked()
	unpublished := w.unpublished
	w.mu.Unlock()
	if unpublished >= unpublishedHardLimit/2 {
		w.signalWake()
	}
	return nil
}

// WriteAt writes to the block's virtual disk, into the active write layer.
func (w *Writer) WriteAt(p []byte, off int64) (int, error) {
	if w.readOnly && !w.localWrites {
		return 0, syscall.EROFS
	}
	if off < 0 || off >= w.size {
		return 0, fmt.Errorf("write outside the block")
	}
	if int64(len(p)) > w.size-off {
		return 0, fmt.Errorf("write outside the block")
	}
	if len(p) == 0 {
		return 0, nil
	}

	w.mu.Lock()
	unpublished := w.unpublished
	w.mu.Unlock()
	if delay := paceDelay(unpublished, unpublishedHardLimit); delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-w.stop:
			timer.Stop()
			if err := w.failedErr(); err != nil {
				return 0, err
			}
			return 0, context.Canceled
		}
	}

	total := 0
	for len(p) > 0 {
		page := off / pageSize
		pageOff := off % pageSize
		chunk := pageSize - pageOff
		if int64(len(p)) < chunk {
			chunk = int64(len(p))
		}
		if err := w.lockWritePage(page); err != nil {
			return total, err
		}
		if err := w.writePageLocked(p[:chunk], page, pageOff); err != nil {
			return total, err
		}
		total += int(chunk)
		p = p[chunk:]
		off += chunk
	}
	return total, nil
}

// zeroPageLocked zeroes one page slice while holding writeMu, then releases it.
func (w *Writer) zeroPageLocked(page, pageOff, chunk int64) error {
	defer w.writeMu.Unlock()
	fullPage := pageOff == 0 && chunk == pageSize
	if fullPage {
		w.mu.Lock()
		if w.failed != nil {
			err := w.failed
			w.mu.Unlock()
			return err
		}
		delete(w.active.dirty, page)
		w.active.zero[page] = true
		w.recountUnpublishedLocked()
		unpublished := w.unpublished
		w.mu.Unlock()
		if unpublished >= unpublishedHardLimit/2 {
			w.signalWake()
		}
		return nil
	}
	base := make([]byte, pageSize)
	w.mu.Lock()
	isZero := w.active.zero[page]
	isDirty := w.active.dirty[page]
	if isDirty {
		n, err := w.active.file.ReadAt(base, page*pageSize)
		if err != nil && err != io.EOF {
			w.mu.Unlock()
			return err
		}
		for i := n; i < len(base); i++ {
			base[i] = 0
		}
		w.mu.Unlock()
	} else {
		w.mu.Unlock()
		if !isZero {
			if err := w.readPage(page, base); err != nil {
				return err
			}
		}
	}
	for i := int(pageOff); i < int(pageOff+chunk); i++ {
		base[i] = 0
	}
	w.mu.Lock()
	if w.failed != nil {
		err := w.failed
		w.mu.Unlock()
		return err
	}
	if !w.active.dirty[page] {
		if err := reserveFile(w.active.file, page*pageSize, pageSize); err != nil {
			w.mu.Unlock()
			return err
		}
	}
	if _, err := w.active.file.WriteAt(base, page*pageSize); err != nil {
		w.mu.Unlock()
		return err
	}
	delete(w.active.zero, page)
	w.active.dirty[page] = true
	w.recountUnpublishedLocked()
	unpublished := w.unpublished
	w.mu.Unlock()
	if unpublished >= unpublishedHardLimit/2 {
		w.signalWake()
	}
	return nil
}

// WriteZeroesAt marks a range as zero without storing its bytes. Full pages
// become sparse zero extents; a partial page is read/modified/written like a
// normal write so the bytes outside the range are kept.
func (w *Writer) WriteZeroesAt(off, length int64) error {
	if w.readOnly && !w.localWrites {
		return syscall.EROFS
	}
	if off < 0 || length < 0 || off > w.size-length {
		return fmt.Errorf("zero range outside the block")
	}
	if length == 0 {
		return nil
	}
	for lenLeft := length; lenLeft > 0; {
		page := off / pageSize
		pageOff := off % pageSize
		chunk := pageSize - pageOff
		if lenLeft < chunk {
			chunk = lenLeft
		}
		if err := w.lockWritePage(page); err != nil {
			return err
		}
		if err := w.zeroPageLocked(page, pageOff, chunk); err != nil {
			return err
		}
		off += chunk
		lenLeft -= chunk
	}
	return nil
}

// Publish publishes the active write layer as a new head.
//
// The active layer is rotated into an immutable frozen layer first. Uploads
// and the commit run without holding the read/write locks, so NBD reads and
// new writes continue while a checkpoint is in flight.
func (w *Writer) Publish(ctx context.Context) error {
	if w.readOnly {
		if w.localWrites {
			return nil
		}
		return syscall.EROFS
	}
	w.pubMu.Lock()
	defer w.pubMu.Unlock()
	return w.publishLocked(ctx)
}

type pageGroup struct {
	startPage int64
	endPage   int64
	zero      bool
}

func (w *Writer) publishLocked(ctx context.Context) error {
	w.writeMu.Lock()
	w.mu.Lock()
	if w.failed != nil {
		err := w.failed
		w.mu.Unlock()
		w.writeMu.Unlock()
		return err
	}
	if w.active == nil || w.active.pages() == 0 {
		w.lastPublish = time.Now()
		w.mu.Unlock()
		w.writeMu.Unlock()
		return nil
	}
	frozen := w.active
	next, err := newWriteLayer(w.size)
	if err != nil {
		w.mu.Unlock()
		w.writeMu.Unlock()
		return fmt.Errorf("rotate write layer: %w", err)
	}
	w.active = next
	w.frozen = frozen
	baseManifest := w.manifest
	baseHead := w.head
	w.mu.Unlock()
	w.writeMu.Unlock()

	// snapshot extents and build new pack outside all locks
	manifest, packFile, packKey, packSize, packSHA, err := w.buildPack(frozen, baseManifest)
	if err != nil {
		w.foldFrozen()
		return err
	}
	cleanupPack := func() {
		if packFile != nil {
			name := packFile.Name()
			packFile.Close()
			os.Remove(name)
		}
	}
	defer cleanupPack()

	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		w.foldFrozen()
		return err
	}
	manifestKey := "blocks/" + w.ticket + "/" + trimKeyUuid(packKey) + ".manifest"
	if packKey == "" {
		manifestKey = "blocks/" + w.ticket + "/" + randomSuffix() + ".manifest"
	}
	manifestSHA := sha256Hex(manifestJSON)
	objs := []api.BlockObject{}
	if packSize > 0 {
		objs = append(objs, api.BlockObject{Key: packKey, Size: packSize, SHA256: packSHA})
	}
	objs = append(objs, api.BlockObject{Key: manifestKey, Size: int64(len(manifestJSON)), SHA256: manifestSHA})

	stage, err := w.client.StageBlock(ctx, w.block.ID, w.writer, w.ticket, w.epoch, objs)
	if err != nil {
		w.foldFrozen()
		return err
	}
	uploads := map[string]api.BlockUpload{}
	for _, u := range stage.Uploads {
		uploads[u.Key] = u
	}
	if packSize > 0 {
		if err := w.uploadStagedFile(ctx, uploads[packKey], packFile, packSize); err != nil {
			w.foldFrozen()
			return fmt.Errorf("upload pack: %w", err)
		}
	}
	if err := w.uploadStagedBytes(ctx, uploads[manifestKey], manifestJSON); err != nil {
		w.foldFrozen()
		return fmt.Errorf("upload manifest: %w", err)
	}
	lease, err := w.client.CommitBlock(ctx, w.block.ID, api.BlockCommitRequest{
		Writer: w.writer, Ticket: w.ticket, Epoch: w.epoch, ExpectedHead: baseHead,
		ManifestKey: manifestKey, ManifestSize: int64(len(manifestJSON)),
		ManifestSHA256: manifestSHA,
	})
	committed := err == nil
	if err != nil {
		// A lost COMMIT reply must not lose the checkpoint. Probe the head
		// before folding the frozen layer back.
		probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		probeOpen, probeErr := w.openState(probeCtx)
		cancel()
		if probeErr == nil && probeOpen.Head == manifestKey && probeOpen.Manifest != nil {
			committed = true
			lease = &probeOpen.BlockLease
			manifest = probeOpen.Manifest
			err = nil
		}
	}
	if !committed {
		w.foldFrozen()
		return err
	}
	w.writeMu.Lock()
	w.mu.Lock()
	if w.frozen == frozen {
		w.frozen = nil
	}
	if lease != nil {
		w.lease = *lease
		if lease.Epoch != 0 {
			w.epoch = lease.Epoch
		}
	}
	w.head = manifestKey
	w.manifest = manifest
	w.objectSize[manifestKey] = int64(len(manifestJSON))
	if packSize > 0 {
		w.objectSize[packKey] = packSize
		w.objectOwner[packKey] = w.block.ID
	}
	w.lastPublish = time.Now()
	frozen.close()
	oldDurable := w.durableCh
	w.durableCh = make(chan struct{})
	w.recountUnpublishedLocked()
	w.mu.Unlock()
	w.writeMu.Unlock()
	close(oldDurable)
	// Re-sign URLs so the new pack can be read back. A failure here only
	// means a later read will ask for fresh URLs.
	_ = w.refreshURLs(ctx)
	return nil
}

func trimKeyUuid(packKey string) string {
	base := packKey
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	return strings.TrimSuffix(base, ".pack")
}

func randomSuffix() string {
	id, err := randomID("", 8)
	if err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return id
}

func (w *Writer) foldFrozen() {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	frozen := w.frozen
	if frozen == nil {
		return
	}
	if w.active == nil {
		w.active = frozen
		w.frozen = nil
		w.recountUnpublishedLocked()
		return
	}
	// Fold frozen pages into active, keeping newer active writes.
	for p := range frozen.zero {
		if w.active.dirty[p] || w.active.zero[p] {
			continue
		}
		w.active.zero[p] = true
	}
	for p := range frozen.dirty {
		if w.active.dirty[p] || w.active.zero[p] {
			continue
		}
		buf := make([]byte, pageSize)
		n, err := frozen.file.ReadAt(buf, p*pageSize)
		if err != nil && err != io.EOF {
			continue
		}
		for i := n; i < len(buf); i++ {
			buf[i] = 0
		}
		if _, err := w.active.file.WriteAt(buf, p*pageSize); err != nil {
			continue
		}
		w.active.dirty[p] = true
	}
	frozen.close()
	w.frozen = nil
	w.recountUnpublishedLocked()
}

func (w *Writer) buildPack(frozen *writeLayer, base *api.BlockManifest) (*api.BlockManifest, *os.File, string, int64, string, error) {
	pagesSet := map[int64]bool{}
	for p := range frozen.dirty {
		pagesSet[p] = true
	}
	for p := range frozen.zero {
		pagesSet[p] = true
	}
	pages := make([]int64, 0, len(pagesSet))
	for p := range pagesSet {
		pages = append(pages, p)
	}
	sort.Slice(pages, func(i, j int) bool { return pages[i] < pages[j] })
	groups := []pageGroup{}
	for _, p := range pages {
		isZero := frozen.zero[p]
		if len(groups) > 0 {
			g := &groups[len(groups)-1]
			if g.zero == isZero && g.endPage+1 == p {
				g.endPage = p
				continue
			}
		}
		groups = append(groups, pageGroup{startPage: p, endPage: p, zero: isZero})
	}

	packFile, err := os.CreateTemp("", "tnt-pack-*")
	if err != nil {
		return nil, nil, "", 0, "", err
	}
	ok := false
	defer func() {
		if !ok {
			name := packFile.Name()
			packFile.Close()
			os.Remove(name)
		}
	}()
	bw := bufio.NewWriterSize(packFile, 1<<20)
	packHash := sha256.New()
	var packOffset int64
	uuid, err := randomID("", 8)
	if err != nil {
		return nil, nil, "", 0, "", err
	}
	packKey := "blocks/" + w.ticket + "/" + uuid + ".pack"
	newExtents := []api.BlockExtent{}
	holes := []api.BlockExtent{}
	const pagesPerChunk = int64(extentChunkSize / pageSize)

	for _, g := range groups {
		start := g.startPage * pageSize
		length := (g.endPage - g.startPage + 1) * pageSize
		holes = append(holes, api.BlockExtent{Start: start, Length: length})
		if g.zero {
			newExtents = append(newExtents, api.BlockExtent{Start: start, Length: length, Zero: true})
			continue
		}
		chunkStartPage := g.startPage
		firstChunk := true
		for chunkStartPage <= g.endPage {
			chunkEndPage := chunkStartPage + pagesPerChunk - 1
			if chunkEndPage > g.endPage {
				chunkEndPage = g.endPage
			}
			chunkLen := (chunkEndPage - chunkStartPage + 1) * pageSize
			buf := make([]byte, chunkLen)
			for pi, p := 0, chunkStartPage; p <= chunkEndPage; p, pi = p+1, pi+1 {
				n, err := frozen.file.ReadAt(buf[pi*int(pageSize):(pi+1)*int(pageSize)], p*pageSize)
				if err != nil && err != io.EOF {
					return nil, nil, "", 0, "", fmt.Errorf("read frozen layer: %w", err)
				}
				for i := n; i < int(pageSize); i++ {
					buf[pi*int(pageSize)+i] = 0
				}
			}
			if _, err := bw.Write(buf); err != nil {
				return nil, nil, "", 0, "", err
			}
			packHash.Write(buf)
			key := packKey
			_ = firstChunk
			firstChunk = false
			newExtents = append(newExtents, api.BlockExtent{
				Start: chunkStartPage * pageSize, Length: chunkLen,
				Pack: key, Offset: packOffset, SHA256: sha256Hex(buf),
			})
			packOffset += chunkLen
			chunkStartPage = chunkEndPage + 1
		}
	}
	if err := bw.Flush(); err != nil {
		return nil, nil, "", 0, "", err
	}
	if err := packFile.Sync(); err != nil {
		return nil, nil, "", 0, "", err
	}
	baseExtents := []api.BlockExtent{}
	if base != nil {
		baseExtents = append(baseExtents, base.Extents...)
		sort.SliceStable(baseExtents, func(i, j int) bool { return baseExtents[i].Start < baseExtents[j].Start })
	}
	sort.SliceStable(holes, func(i, j int) bool { return holes[i].Start < holes[j].Start })
	extents := subtractExtents(baseExtents, holes)
	extents = append(extents, newExtents...)
	sort.SliceStable(extents, func(i, j int) bool { return extents[i].Start < extents[j].Start })
	manifest := &api.BlockManifest{Size: w.size, FS: w.fs, Extents: extents}
	if _, err := packFile.Seek(0, io.SeekStart); err != nil {
		return nil, nil, "", 0, "", err
	}
	packSHA := hex.EncodeToString(packHash.Sum(nil))
	ok = true
	if packOffset == 0 {
		name := packFile.Name()
		packFile.Close()
		os.Remove(name)
		return manifest, nil, "", 0, "", nil
	}
	return manifest, packFile, packKey, packOffset, packSHA, nil
}

// subtractExtents removes the ranges covered by holes from base.
func subtractExtents(base, holes []api.BlockExtent) []api.BlockExtent {
	if len(holes) == 0 {
		return append([]api.BlockExtent{}, base...)
	}
	out := []api.BlockExtent{}
	for _, e := range base {
		start, end := e.Start, e.Start+e.Length
		cur := start
		for _, h := range holes {
			hs, he := h.Start, h.Start+h.Length
			if he <= cur || hs >= end {
				continue
			}
			if hs > cur {
				piece := e
				piece.Start = cur
				piece.Length = hs - cur
				if !e.Zero {
					piece.Offset = e.Offset + (cur - start)
					piece.SHA256 = "" // the original checksum covers the whole extent
				}
				out = append(out, piece)
			}
			if he > cur {
				cur = he
			}
		}
		if cur < end {
			piece := e
			piece.Start = cur
			piece.Length = end - cur
			if !e.Zero {
				piece.Offset = e.Offset + (cur - start)
				if cur != start || piece.Length != e.Length {
					piece.SHA256 = ""
				}
			}
			out = append(out, piece)
		}
	}
	return out
}

func httpPutReaderETag(url string, r io.Reader, size int64) (string, error) {
	if url == "" {
		return "", fmt.Errorf("no upload URL was signed")
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	req, err := http.NewRequest(http.MethodPut, url, r)
	if err != nil {
		return "", err
	}
	req.ContentLength = size
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("upload answered %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resp.Header.Get("ETag"), nil
}

func httpPutReader(url string, r io.Reader, size int64) error {
	_, err := httpPutReaderETag(url, r, size)
	return err
}

func httpPutBytes(url string, data []byte) error {
	return httpPutReader(url, bytes.NewReader(data), int64(len(data)))
}

func (w *Writer) uploadStagedFile(ctx context.Context, target api.BlockUpload, file *os.File, size int64) error {
	if target.Mode == "multipart" {
		return w.uploadMultipart(ctx, target, size, func(offset, length int64) ([]byte, error) {
			buf := make([]byte, length)
			if _, err := file.ReadAt(buf, offset); err != nil {
				return nil, err
			}
			return buf, nil
		})
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return httpPutReader(target.URL, file, size)
}

func (w *Writer) uploadStagedBytes(ctx context.Context, target api.BlockUpload, data []byte) error {
	if target.Mode == "multipart" {
		return w.uploadMultipart(ctx, target, int64(len(data)), func(offset, length int64) ([]byte, error) {
			if offset < 0 || length < 0 || offset > int64(len(data)) || length > int64(len(data))-offset {
				return nil, io.ErrUnexpectedEOF
			}
			return append([]byte(nil), data[offset:offset+length]...), nil
		})
	}
	return httpPutBytes(target.URL, data)
}

func (w *Writer) uploadMultipart(ctx context.Context, target api.BlockUpload, size int64, readPart func(offset, length int64) ([]byte, error)) error {
	if target.UploadID == "" || target.PartSize <= 0 || target.PartCount <= 0 {
		return fmt.Errorf("server returned an invalid multipart target for %s", target.Key)
	}
	abort := func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = w.client.AbortBlockUpload(cleanup, w.block.ID, w.writer, w.ticket, w.epoch, target.Key, target.UploadID)
	}
	completed := make([]api.BlockCompletedPart, 0, target.PartCount)
	for first := int64(1); first <= target.PartCount; first += 64 {
		last := minInt64(first+63, target.PartCount)
		numbers := make([]int32, 0, last-first+1)
		for n := first; n <= last; n++ {
			numbers = append(numbers, int32(n))
		}
		resp, err := w.client.BlockPartURLs(ctx, w.block.ID, w.writer, w.ticket, w.epoch, target.Key, target.UploadID, numbers)
		if err != nil {
			abort()
			return err
		}
		urls := map[int32]string{}
		for _, p := range resp.Parts {
			urls[p.PartNumber] = p.URL
		}
		if len(urls) != len(numbers) {
			abort()
			return fmt.Errorf("server returned an invalid multipart part list")
		}
		for _, number := range numbers {
			offset := int64(number-1) * target.PartSize
			if offset < 0 || offset >= size {
				abort()
				return fmt.Errorf("multipart part %d is outside the object", number)
			}
			length := minInt64(target.PartSize, size-offset)
			data, err := readPart(offset, length)
			if err != nil {
				abort()
				return err
			}
			etag, err := httpPutReaderETag(urls[number], bytes.NewReader(data), length)
			if err != nil {
				abort()
				return err
			}
			if strings.TrimSpace(etag) == "" {
				abort()
				return fmt.Errorf("object store returned no ETag for part %d", number)
			}
			completed = append(completed, api.BlockCompletedPart{PartNumber: number, ETag: etag})
		}
	}
	done, err := w.client.CompleteBlockUpload(ctx, w.block.ID, w.writer, w.ticket, w.epoch, target.Key, target.UploadID, completed)
	if err != nil {
		abort()
		return err
	}
	if done.Size != size {
		return fmt.Errorf("completed multipart upload has size %d, expected %d", done.Size, size)
	}
	return nil
}

// Final publishes the last checkpoint and releases the writer.
func (w *Writer) Final(ctx context.Context) error {
	if w.readOnly {
		w.StopMaintenance()
		if w.readerID != "" {
			_ = w.client.ReleaseReader(ctx, w.block.ID, w.readerID)
		}
		w.cleanupLayers()
		return nil
	}
	w.StopMaintenance()
	w.pubMu.Lock()
	err := w.publishLocked(ctx)
	w.pubMu.Unlock()
	if err != nil {
		_ = w.client.FailBlock(context.Background(), w.block.ID, w.writer, w.ticket, w.epoch, "final checkpoint failed: "+err.Error())
		w.cleanupLayers()
		return err
	}
	if err := w.client.ReleaseBlock(ctx, w.block.ID, w.writer, w.ticket, w.epoch); err != nil {
		w.cleanupLayers()
		return err
	}
	w.cleanupLayers()
	return nil
}

// Abort releases the writer without publishing.
func (w *Writer) Abort(ctx context.Context) {
	if w.readOnly {
		w.StopMaintenance()
		if w.readerID != "" {
			_ = w.client.ReleaseReader(context.Background(), w.block.ID, w.readerID)
		}
		w.cleanupLayers()
		return
	}
	w.StopMaintenance()
	_ = w.client.FailBlock(context.Background(), w.block.ID, w.writer, w.ticket, w.epoch, "writer aborted")
	w.cleanupLayers()
}
