package blockwriter

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockmanifest"
)

const (
	pageSize           = api.BlockExtentSize
	checkpointEvery    = 10 * time.Second
	checkpointDirty    = int64(64 << 20)
	checkpointAge      = time.Minute
	stageUploadTTLMax  = 5 * time.Minute
	rangeSize          = int64(1 << 20)
	rangeCacheSlots    = 64
	extentChunkSize    = int64(1 << 20)
	heartbeatFailLimit = 3
	heartbeatTimeout   = 15 * time.Second
	readerRefreshEvery = 30 * time.Second
)

// heartbeatEvery is how often the writer renews its lease. It is a
// variable so tests can use a shorter interval.
var heartbeatEvery = 10 * time.Second

// basePaceDelay is the scaling unit for exponential pacing above the
// unpublished soft limit. It is a variable so tests can shorten it.
var basePaceDelay = 200 * time.Millisecond

// unpublishedSoftLimit is the number of bytes a writer may leave unpublished
// before writes are paced. Above it writes slow down exponentially instead of
// waiting for a hard cap, so backpressure never turns into a block-device
// ENOSPC. It is a variable so tests can lower it without touching filesystem
// limits.
var unpublishedSoftLimit int64 = 1 << 30

var (
	// ErrLeaseLost says the platform no longer accepts this writer.
	ErrLeaseLost = errors.New("block writer lease lost")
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

func newWriteLayer(size int64, dir string) (*writeLayer, error) {
	f, err := os.CreateTemp(dir, "tnt-block-*")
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

// writerLease is the lease fields needed for one staged object operation.
// Capturing them lets compaction upload objects without holding pubMu.
type writerLease struct {
	writer string
	ticket string
	epoch  int64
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
	// layerDir is where this writer's write layers live; empty means the
	// temporary directory. A local mount gives each mount a directory of its
	// own, so that a forced unmount can take away every layer the mount
	// made, including ones rotated after the mount recorded its state.
	layerDir string
	readerID string
	epoch    int64
	writer   string
	ticket   string
	head     string
	lease    api.BlockLease

	mu         sync.Mutex
	manifest   *api.BlockManifest
	objectURLs map[string]string
	objectSize map[string]int64
	// active receives new writes. frozen is a cut being published or waiting
	// to be folded back after a failed publication.
	active *writeLayer
	frozen *writeLayer

	unpublished int64
	lastPublish time.Time
	failed      error
	// closing says the writer is shutting down: device flushes sync the
	// local write layer and the final checkpoint is deferred to Final.
	closing     bool
	closingCh   chan struct{}
	closingOnce sync.Once
	// publishDeferred pauses object-store checkpoints while a mount grows a
	// resized filesystem, so no manifest claims the new size before the grow
	// has succeeded.
	publishDeferred bool

	// writeMu serializes writes and layer rotations, so a page is never split
	// across a cut. Network I/O never holds writeMu or mu.
	writeMu sync.Mutex
	// pubMu serializes publications and compaction passes.
	pubMu sync.Mutex

	stop       chan struct{}
	stopOnce   sync.Once
	bgStop     chan struct{}
	bgStopOnce sync.Once
	wg         sync.WaitGroup
	bgWG       sync.WaitGroup
	wake       chan struct{}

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

// ForLocal claims the block as a local writer and opens its head.
func ForLocal(ctx context.Context, client *api.Client, block api.Block) (*Writer, error) {
	return forLocal(ctx, client, block, "")
}

// ForLocalDir is ForLocal with the write layers in a directory of the
// caller's choosing, so that a mount can own everything its layers live in.
func ForLocalDir(ctx context.Context, client *api.Client, block api.Block, layerDir string) (*Writer, error) {
	return forLocal(ctx, client, block, layerDir)
}

func forLocal(ctx context.Context, client *api.Client, block api.Block, layerDir string) (*Writer, error) {
	writerID, err := randomID("client_", 6)
	if err != nil {
		return nil, err
	}
	lease, err := client.ClaimBlock(ctx, block.ID, writerID)
	if err != nil {
		return nil, err
	}
	w, err := newWriter(ctx, client, lease.Block, lease.Writer, lease.Ticket, layerDir)
	if err != nil {
		_ = client.FailBlock(context.Background(), block.ID, lease.Writer, lease.Ticket, lease.Epoch, "could not open the block")
		return nil, err
	}
	return w, nil
}

// ForRead opens a block's published head for reading only. It does not claim
// a writer lease and does not modify any block metadata.
func ForRead(ctx context.Context, client *api.Client, block api.Block) (*Writer, error) {
	return newReadWriter(ctx, client, block, false, "")
}

// ForReadMount opens a read-only mount of a block's published head. Kernel
// filesystem journal replay may write to a temporary local overlay so a live
// snapshot becomes consistent; the overlay is never uploaded or published.
func ForReadMount(ctx context.Context, client *api.Client, block api.Block) (*Writer, error) {
	return newReadWriter(ctx, client, block, true, "")
}

// ForReadMountDir is ForReadMount with the overlay in a directory of the
// caller's choosing.
func ForReadMountDir(ctx context.Context, client *api.Client, block api.Block, layerDir string) (*Writer, error) {
	return newReadWriter(ctx, client, block, true, layerDir)
}

func newReadWriter(ctx context.Context, client *api.Client, block api.Block, localWrites bool, layerDir string) (*Writer, error) {
	size, err := api.ParseBlockSize(block.Size)
	if err != nil {
		return nil, err
	}
	var active *writeLayer
	if localWrites {
		active, err = newWriteLayer(size, layerDir)
		if err != nil {
			return nil, fmt.Errorf("make the read overlay: %w", err)
		}
	}
	w := &Writer{
		client: client, block: block, size: size, fs: block.FS,
		readOnly: true, localWrites: localWrites, layerDir: layerDir, active: active,
		objectURLs: map[string]string{}, objectSize: map[string]int64{},
		stop: make(chan struct{}), closingCh: make(chan struct{}),
		bgStop: make(chan struct{}), wake: make(chan struct{}, 1),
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
	return newWriter(ctx, client, block, writer, ticket, "")
}

func newWriter(ctx context.Context, client *api.Client, block api.Block, writer, ticket, layerDir string) (*Writer, error) {
	size, err := api.ParseBlockSize(block.Size)
	if err != nil {
		return nil, err
	}
	active, err := newWriteLayer(size, layerDir)
	if err != nil {
		return nil, fmt.Errorf("make the write layer: %w", err)
	}
	w := &Writer{
		client: client, block: block, size: size, fs: block.FS,
		writer: writer, ticket: ticket, layerDir: layerDir,
		objectURLs: map[string]string{}, objectSize: map[string]int64{},
		active:      active,
		lastPublish: time.Now(),
		stop:        make(chan struct{}),
		closingCh:   make(chan struct{}),
		bgStop:      make(chan struct{}),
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

func (w *Writer) urlsFromOpen(open *api.BlockOpen) (map[string]string, map[string]int64) {
	urls := map[string]string{}
	sizes := map[string]int64{}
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
	}
	return urls, sizes
}

func mustMarshalManifest(m *api.BlockManifest) []byte {
	if m == nil {
		return nil
	}
	raw, _ := blockmanifest.Encode(m)
	return raw
}

func snapshotObjects(snap *api.BlockSnapshot) (map[string]string, map[string]int64) {
	urls := map[string]string{}
	sizes := map[string]int64{}
	if snap == nil {
		return urls, sizes
	}
	for _, o := range snap.Objects {
		if o.URL != "" {
			urls[o.Key] = o.URL
		}
		sizes[o.Key] = o.Size
	}
	return urls, sizes
}

func (w *Writer) applySnapshot(snap *api.BlockSnapshot) {
	urls, sizes := snapshotObjects(snap)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.head = snap.Head
	w.manifest = snap.Manifest
	w.objectURLs = urls
	w.objectSize = sizes
}

func (w *Writer) applyOpen(open *api.BlockOpen) {
	urls, sizes := w.urlsFromOpen(open)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lease = open.BlockLease
	w.epoch = open.BlockLease.Epoch
	w.head = open.Head
	w.manifest = open.Manifest
	w.objectURLs = urls
	w.objectSize = sizes
	if w.manifest != nil && w.manifest.Size < w.size {
		w.publishDeferred = true
	}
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
//
// The heartbeat runs in its own goroutine: a slow checkpoint upload must
// never stop the writer from renewing its lease. The checkpoint and
// compaction loop is separate and can be stopped before a final publish
// while the heartbeat keeps running until the lease is released.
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
			case <-w.stop:
				return
			case <-ticker.C:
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
					refreshCtx, cancel := context.WithTimeout(context.Background(), heartbeatTimeout)
					err := w.refreshURLs(refreshCtx)
					cancel()
					if err != nil {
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
				hbCtx, cancel := context.WithTimeout(context.Background(), heartbeatTimeout)
				_, err := w.client.HeartbeatBlock(hbCtx, w.block.ID, w.writer, w.ticket, w.epoch)
				cancel()
				if err != nil {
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
		}
	}()

	w.bgWG.Add(1)
	w.wg.Add(1)
	go func() {
		defer w.bgWG.Done()
		defer w.wg.Done()
		ticker := time.NewTicker(heartbeatEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-w.stop:
				return
			case <-w.bgStop:
				return
			case <-ticker.C:
			case <-w.wake:
			}
			if ctx.Err() != nil {
				return
			}
			w.mu.Lock()
			failed := w.failed
			w.mu.Unlock()
			if failed != nil {
				return
			}
			if w.readOnly {
				continue
			}
			w.mu.Lock()
			dirty := w.active != nil && w.active.pages() > 0
			unpublished := w.unpublished
			age := time.Since(w.lastPublish)
			activeBytes := int64(w.active.pages()) * pageSize
			closing := w.closing
			deferred := w.publishDeferred
			w.mu.Unlock()
			// While closing, leave the checkpoint to Final. Only publish if
			// the unpublished layer reaches the soft limit, so shutdown writes
			// cannot outgrow the local scratch disk.
			due := unpublished >= unpublishedSoftLimit
			if !closing {
				due = due || age >= checkpointAge || activeBytes >= checkpointDirty
			}
			if dirty && due && !deferred {
				if err := w.Publish(ctx); err != nil && ctx.Err() == nil {
					if !errors.Is(err, ErrLeaseLost) {
						fmt.Fprintf(os.Stderr, "tnt block: background checkpoint failed: %v\n", err)
					}
				}
			}
			if !closing && !deferred && ctx.Err() == nil {
				if err := w.maybeCompact(ctx); err != nil && ctx.Err() == nil {
					if !errors.Is(err, ErrLeaseLost) {
						fmt.Fprintf(os.Stderr, "tnt block: background compaction failed: %v\n", err)
					}
				}
			}
		}
	}()
}

// StopMaintenance stops the background loop and the heartbeat and waits for
// both to finish.
func (w *Writer) StopMaintenance() {
	w.stopOnce.Do(func() { close(w.stop) })
	w.wg.Wait()
}

// stopBackground stops checkpoints and compaction but keeps the heartbeat
// running, so a slow final publish still renews the lease.
func (w *Writer) stopBackground() {
	w.bgStopOnce.Do(func() { close(w.bgStop) })
	w.bgWG.Wait()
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
	urls, sizes := w.urlsFromOpen(open)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lease = open.BlockLease
	w.head = open.Head
	w.manifest = open.Manifest
	w.objectURLs = urls
	w.objectSize = sizes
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
		urls, sizes := snapshotObjects(snap)
		w.mu.Lock()
		for k, v := range urls {
			w.objectURLs[k] = v
		}
		for k, v := range sizes {
			w.objectSize[k] = v
		}
		w.mu.Unlock()
		return nil
	}
	open, err := w.client.OpenBlock(ctx, w.block.ID, w.writer, w.ticket, w.epoch)
	if err != nil {
		return err
	}
	urls, sizes := w.urlsFromOpen(open)
	w.mu.Lock()
	for k, v := range urls {
		w.objectURLs[k] = v
	}
	for k, v := range sizes {
		w.objectSize[k] = v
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

// NeedsGrow says whether the block is larger than its published filesystem
// size, so the next writable mount must grow the filesystem and publish a
// new manifest.
func (w *Writer) NeedsGrow() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.manifest != nil && w.manifest.Size < w.size
}

// DeferPublish pauses object-store checkpoints until AllowPublish.
func (w *Writer) DeferPublish() {
	w.mu.Lock()
	w.publishDeferred = true
	w.mu.Unlock()
}

// AllowPublish resumes object-store checkpoints after DeferPublish.
func (w *Writer) AllowPublish() {
	w.mu.Lock()
	w.publishDeferred = false
	w.mu.Unlock()
	w.signalWake()
}

func (w *Writer) isPublishDeferred() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.publishDeferred
}

// LocalFiles lists the writer's local write-layer files, so that a forced
// unmount can take them away when the writer never got to clean up.
func (w *Writer) LocalFiles() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, l := range []*writeLayer{w.active, w.frozen} {
		if l != nil && l.file != nil {
			out = append(out, l.file.Name())
		}
	}
	return out
}

// WriterID is the writer id this writer holds its lease with.
func (w *Writer) WriterID() string { return w.writer }

// ReaderID is the reader pin a read-only writer holds; a writer has none.
func (w *Writer) ReaderID() string { return w.readerID }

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
		packOff := e.Offset + (from - e.Start)
		if err := w.readPackRange(e.Pack, packOff, length, out[from-start:from-start+length]); err != nil {
			return err
		}
	}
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

// paceDelay slows writes above the soft threshold with exponentially growing
// delays. There is no hard write limit: backpressure delays a write instead
// of failing it with ENOSPC.
func paceDelay(unpublished, soft int64) time.Duration {
	if soft <= 0 || unpublished <= soft {
		return 0
	}
	excess := float64(unpublished-soft) / float64(soft)
	delay := math.Pow(excess, math.E) * float64(basePaceDelay)
	const maxDuration = time.Duration(1<<63 - 1)
	if delay >= float64(maxDuration) {
		return maxDuration
	}
	return time.Duration(delay)
}

// pace waits while the current unpublished write layer is above the soft
// limit. It is called outside the write locks so pacing never blocks Publish.
func (w *Writer) pace() error {
	w.mu.Lock()
	if w.failed != nil {
		err := w.failed
		w.mu.Unlock()
		return err
	}
	unpublished := w.unpublished
	w.mu.Unlock()
	delay := paceDelay(unpublished, unpublishedSoftLimit)
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-w.closingCh:
		// The box is shutting down: let already-submitted writes finish so
		// NBD can drain and Final can publish them in one checkpoint.
		return nil
	case <-w.stop:
		if err := w.failedErr(); err != nil {
			return err
		}
		return context.Canceled
	}
}

// lockWritePage takes writeMu and returns with it held for one page-sized
// write, after checking whether the writer has failed.
func (w *Writer) lockWritePage() error {
	w.writeMu.Lock()
	w.mu.Lock()
	if w.failed != nil {
		err := w.failed
		w.mu.Unlock()
		w.writeMu.Unlock()
		return err
	}
	w.mu.Unlock()
	return nil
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
	if unpublished >= unpublishedSoftLimit {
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

	if err := w.pace(); err != nil {
		return 0, err
	}

	total := 0
	for len(p) > 0 {
		page := off / pageSize
		pageOff := off % pageSize
		chunk := pageSize - pageOff
		if int64(len(p)) < chunk {
			chunk = int64(len(p))
		}
		if err := w.lockWritePage(); err != nil {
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
		if unpublished >= unpublishedSoftLimit {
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
	if unpublished >= unpublishedSoftLimit {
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
	// Discarding a brand-new, untouched block is a no-op: with no manifest
	// and no staged layer pages, every page already reads as zero. Tools
	// such as mkfs.ext4 discard the whole device before formatting, and
	// expanding that into millions of zero pages would blow the
	// unpublished soft limit for no reason.
	w.mu.Lock()
	untouched := w.manifest == nil && w.frozen == nil && w.active != nil && w.active.pages() == 0
	w.mu.Unlock()
	if untouched {
		return nil
	}
	if err := w.pace(); err != nil {
		return err
	}
	for lenLeft := length; lenLeft > 0; {
		page := off / pageSize
		pageOff := off % pageSize
		chunk := pageSize - pageOff
		if lenLeft < chunk {
			chunk = lenLeft
		}
		if err := w.lockWritePage(); err != nil {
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

// beginClose puts the writer into its closing phase.
//
// The filesystem is unmounting and will issue many flush barriers. Once
// closing, Flush syncs only the local write layer and the background loop
// leaves checkpoints to Final, which publishes the last checkpoint once.
func (w *Writer) beginClose() {
	w.mu.Lock()
	w.closing = true
	w.mu.Unlock()
	w.closingOnce.Do(func() { close(w.closingCh) })
}

// isClosing says whether the writer has entered its closing phase.
func (w *Writer) isClosing() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closing
}

// Flush makes the writes so far durable for a device flush.
//
// Before closing, a flush publishes a checkpoint to the object store.
// Once closing, the final checkpoint is deferred to Final: publishing
// every unmount barrier separately makes a shutdown wait for a full
// object-store round trip per barrier. A closing flush syncs the local
// write layer instead.
func (w *Writer) Flush(ctx context.Context) error {
	if w.readOnly {
		return nil
	}
	if !w.isClosing() && !w.isPublishDeferred() {
		return w.Publish(ctx)
	}
	return w.syncLocal()
}

// syncLocal writes the active local layer to its backing file without
// publishing a checkpoint.
func (w *Writer) syncLocal() error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	w.mu.Lock()
	if w.failed != nil {
		err := w.failed
		w.mu.Unlock()
		return err
	}
	active := w.active
	w.mu.Unlock()
	if active == nil || active.file == nil {
		return nil
	}
	if err := active.file.Sync(); err != nil {
		return fmt.Errorf("sync the local write layer: %w", err)
	}
	return nil
}

// Publish publishes the active write layer as a new head.
//
// The active layer is rotated into an immutable frozen layer first. Uploads
// and the commit run without holding the read/write locks, so NBD reads and
// new writes continue while a checkpoint is in flight.
func (w *Writer) Publish(ctx context.Context) error {
	return w.publish(ctx, false)
}

// PublishSize publishes the active writes and makes sure the new head
// manifest records the writer's current block size, even when there are no
// dirty pages to upload.
func (w *Writer) PublishSize(ctx context.Context) error {
	return w.publish(ctx, true)
}

func (w *Writer) publish(ctx context.Context, forceSize bool) error {
	if w.readOnly {
		if w.localWrites {
			return nil
		}
		return syscall.EROFS
	}
	w.pubMu.Lock()
	defer w.pubMu.Unlock()
	return w.publishLocked(ctx, forceSize)
}

type pageGroup struct {
	startPage int64
	endPage   int64
	zero      bool
}

func (w *Writer) publishLocked(ctx context.Context, forceSize bool) error {
	w.writeMu.Lock()
	w.mu.Lock()
	if w.failed != nil {
		err := w.failed
		w.mu.Unlock()
		w.writeMu.Unlock()
		return err
	}
	if w.publishDeferred {
		w.mu.Unlock()
		w.writeMu.Unlock()
		return fmt.Errorf("block %q has a resized filesystem waiting to grow; mount it writable before publishing", w.block.Name)
	}
	if w.active == nil {
		w.lastPublish = time.Now()
		w.mu.Unlock()
		w.writeMu.Unlock()
		return nil
	}
	if w.active.pages() == 0 {
		noSizeUpdate := !forceSize || w.manifest == nil || w.manifest.Size >= w.size
		if noSizeUpdate {
			w.lastPublish = time.Now()
			w.mu.Unlock()
			w.writeMu.Unlock()
			return nil
		}
	}
	frozen := w.active
	next, err := newWriteLayer(w.size, w.layerDir)
	if err != nil {
		w.mu.Unlock()
		w.writeMu.Unlock()
		return fmt.Errorf("rotate write layer: %w", err)
	}
	w.active = next
	w.frozen = frozen
	baseManifest := w.manifest
	baseHead := w.head
	lease := writerLease{writer: w.writer, ticket: w.ticket, epoch: w.epoch}
	w.mu.Unlock()
	w.writeMu.Unlock()

	// snapshot extents and build new pack outside all locks
	manifest, packFile, packKey, packSize, err := w.buildPack(frozen, baseManifest)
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

	manifestRaw, err := blockmanifest.Encode(manifest)
	if err != nil {
		w.foldFrozen()
		return err
	}
	manifestKey := "blocks/" + lease.ticket + "/" + trimKeyUuid(packKey) + ".manifest"
	if packKey == "" {
		manifestKey = "blocks/" + lease.ticket + "/" + randomSuffix() + ".manifest"
	}
	objs := []api.BlockObject{}
	if packSize > 0 {
		objs = append(objs, api.BlockObject{Key: packKey, Size: packSize})
	}
	objs = append(objs, api.BlockObject{Key: manifestKey, Size: int64(len(manifestRaw))})

	stage, err := w.client.StageBlock(ctx, w.block.ID, lease.writer, lease.ticket, lease.epoch, objs)
	if err != nil {
		w.foldFrozen()
		return err
	}
	uploads := map[string]api.BlockUpload{}
	for _, u := range stage.Uploads {
		uploads[u.Key] = u
	}
	if packSize > 0 {
		if err := w.uploadStagedFile(ctx, lease, uploads[packKey], packFile, packSize); err != nil {
			w.foldFrozen()
			return fmt.Errorf("upload pack: %w", err)
		}
	}
	if err := w.uploadStagedBytes(ctx, lease, uploads[manifestKey], manifestRaw); err != nil {
		w.foldFrozen()
		return fmt.Errorf("upload manifest: %w", err)
	}
	committedLease, err := w.client.CommitBlock(ctx, w.block.ID, api.BlockCommitRequest{
		Writer: lease.writer, Ticket: lease.ticket, Epoch: lease.epoch, ExpectedHead: baseHead,
		ManifestKey: manifestKey, ManifestSize: int64(len(manifestRaw)),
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
			committedLease = &probeOpen.BlockLease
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
	if committedLease != nil {
		w.lease = *committedLease
		if committedLease.Epoch != 0 {
			w.epoch = committedLease.Epoch
		}
	}
	w.head = manifestKey
	w.manifest = manifest
	w.objectSize[manifestKey] = int64(len(manifestRaw))
	if packSize > 0 {
		w.objectSize[packKey] = packSize
	}
	w.lastPublish = time.Now()
	frozen.close()
	w.recountUnpublishedLocked()
	w.mu.Unlock()
	w.writeMu.Unlock()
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

func (w *Writer) buildPack(frozen *writeLayer, base *api.BlockManifest) (*api.BlockManifest, *os.File, string, int64, error) {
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
		return nil, nil, "", 0, err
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
	var packOffset int64
	uuid, err := randomID("", 8)
	if err != nil {
		return nil, nil, "", 0, err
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
					return nil, nil, "", 0, fmt.Errorf("read frozen layer: %w", err)
				}
				for i := n; i < int(pageSize); i++ {
					buf[pi*int(pageSize)+i] = 0
				}
			}
			if _, err := bw.Write(buf); err != nil {
				return nil, nil, "", 0, err
			}
			newExtents = append(newExtents, api.BlockExtent{
				Start: chunkStartPage * pageSize, Length: chunkLen,
				Pack: packKey, Offset: packOffset,
			})
			packOffset += chunkLen
			chunkStartPage = chunkEndPage + 1
		}
	}
	if err := bw.Flush(); err != nil {
		return nil, nil, "", 0, err
	}
	if err := packFile.Sync(); err != nil {
		return nil, nil, "", 0, err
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
		return nil, nil, "", 0, err
	}
	ok = true
	if packOffset == 0 {
		name := packFile.Name()
		packFile.Close()
		os.Remove(name)
		return manifest, nil, "", 0, nil
	}
	return manifest, packFile, packKey, packOffset, nil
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

func (w *Writer) uploadStagedFile(ctx context.Context, lease writerLease, target api.BlockUpload, file *os.File, size int64) error {
	if target.Mode == "multipart" {
		return w.uploadMultipart(ctx, lease, target, size, func(offset, length int64) ([]byte, error) {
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

func (w *Writer) uploadStagedBytes(ctx context.Context, lease writerLease, target api.BlockUpload, data []byte) error {
	if target.Mode == "multipart" {
		return w.uploadMultipart(ctx, lease, target, int64(len(data)), func(offset, length int64) ([]byte, error) {
			if offset < 0 || length < 0 || offset > int64(len(data)) || length > int64(len(data))-offset {
				return nil, io.ErrUnexpectedEOF
			}
			return append([]byte(nil), data[offset:offset+length]...), nil
		})
	}
	return httpPutBytes(target.URL, data)
}

func (w *Writer) uploadMultipart(ctx context.Context, lease writerLease, target api.BlockUpload, size int64, readPart func(offset, length int64) ([]byte, error)) error {
	if target.UploadID == "" || target.PartSize <= 0 || target.PartCount <= 0 {
		return fmt.Errorf("server returned an invalid multipart target for %s", target.Key)
	}
	abort := func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = w.client.AbortBlockUpload(cleanup, w.block.ID, lease.writer, lease.ticket, lease.epoch, target.Key, target.UploadID)
	}
	completed := make([]api.BlockCompletedPart, 0, target.PartCount)
	for first := int64(1); first <= target.PartCount; first += 64 {
		last := minInt64(first+63, target.PartCount)
		numbers := make([]int32, 0, last-first+1)
		for n := first; n <= last; n++ {
			numbers = append(numbers, int32(n))
		}
		resp, err := w.client.BlockPartURLs(ctx, w.block.ID, lease.writer, lease.ticket, lease.epoch, target.Key, target.UploadID, numbers)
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
	done, err := w.client.CompleteBlockUpload(ctx, w.block.ID, lease.writer, lease.ticket, lease.epoch, target.Key, target.UploadID, completed)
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
	w.stopBackground()
	w.pubMu.Lock()
	err := w.publishLocked(ctx, false)
	w.pubMu.Unlock()
	if err != nil {
		_ = w.client.FailBlock(context.Background(), w.block.ID, w.writer, w.ticket, w.epoch, "final checkpoint failed: "+err.Error())
		w.StopMaintenance()
		w.cleanupLayers()
		return err
	}
	if err := w.client.ReleaseBlock(ctx, w.block.ID, w.writer, w.ticket, w.epoch); err != nil {
		w.StopMaintenance()
		w.cleanupLayers()
		return err
	}
	w.StopMaintenance()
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
