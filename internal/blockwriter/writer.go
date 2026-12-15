package blockwriter

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
)

const (
	pageSize          = api.BlockExtentSize
	checkpointEvery   = 10 * time.Second
	checkpointDirty   = int64(64 << 20)
	checkpointAge     = time.Minute
	heartbeatEvery    = 10 * time.Second
	stageUploadTTLMax = 5 * time.Minute
)

// Writer is one block's writer: a sparse local write layer over the
// published head, with checkpoints straight to the object store.
type Writer struct {
	client *api.Client
	block  api.Block
	size   int64
	fs     string
	writer string
	ticket string
	head   string
	lease  api.BlockLease

	manifest   *api.BlockManifest
	objectURLs map[string]string
	cache      map[string][]byte
	// verified records extents whose checksum has already been checked.
	// A pack is immutable, so one check is good for the rest of the
	// writer's life; hashing a large extent on every 4K read would make
	// the NBD device miss its request timeout.
	verified map[string]bool

	tmp         *os.File
	dirty       map[int64]bool
	dirtyBytes  int64
	lastPublish time.Time

	mu       sync.Mutex
	stopOnce sync.Once
	stop     chan struct{}
	wg       sync.WaitGroup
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
		_ = client.FailBlock(context.Background(), block.ID, lease.Writer, lease.Ticket)
		return nil, err
	}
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
	tmp, err := os.CreateTemp("", "tnt-block-*")
	if err != nil {
		return nil, fmt.Errorf("make the write layer: %w", err)
	}
	if err := tmp.Truncate(size); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return nil, fmt.Errorf("size the write layer: %w", err)
	}
	w := &Writer{
		client: client, block: block, size: size, fs: block.FS,
		writer: writer, ticket: ticket,
		objectURLs: map[string]string{}, cache: map[string][]byte{},
		verified: map[string]bool{},
		tmp:      tmp, dirty: map[int64]bool{}, stop: make(chan struct{}),
	}
	if err := w.refreshOpenLocked(ctx); err != nil {
		w.cleanupTemp()
		return nil, err
	}
	return w, nil
}

func (w *Writer) cleanupTemp() {
	if w.tmp != nil {
		name := w.tmp.Name()
		w.tmp.Close()
		os.Remove(name)
		w.tmp = nil
	}
}

// StartMaintenance starts the heartbeat and background checkpoint loop.
func (w *Writer) StartMaintenance(ctx context.Context) {
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		ticker := time.NewTicker(checkpointEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-w.stop:
				return
			case <-ticker.C:
				w.mu.Lock()
				needHeartbeat := w.writer != "" && w.ticket != ""
				_ = needHeartbeat
				w.mu.Unlock()
				if w.writer != "" && w.ticket != "" {
					if _, err := w.client.HeartbeatBlock(ctx, w.block.ID, w.writer, w.ticket); err != nil {
						// A lost lease is fatal for the writer; the
						// command's next checkpoint will say why.
						continue
					}
				}
				w.mu.Lock()
				dirtyBytes := w.dirtyBytes
				dirty := len(w.dirty) > 0
				age := time.Since(w.lastPublish)
				w.mu.Unlock()
				if dirty && (dirtyBytes >= checkpointDirty || age >= checkpointAge) {
					if err := w.Publish(ctx); err != nil {
						fmt.Fprintf(os.Stderr, "tnt block: background checkpoint failed: %v\n", err)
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

// refreshOpenLocked fetches the head manifest and signed URLs.
func (w *Writer) refreshOpenLocked(ctx context.Context) error {
	open, err := w.client.OpenBlock(ctx, w.block.ID, w.writer, w.ticket)
	if err != nil {
		return err
	}
	w.lease = open.BlockLease
	w.head = open.Head
	w.manifest = open.Manifest
	w.objectURLs = map[string]string{}
	if open.ManifestURL != "" {
		w.objectURLs[open.Head] = open.ManifestURL
	}
	for _, o := range open.Objects {
		if o.URL != "" {
			w.objectURLs[o.Key] = o.URL
		}
	}
	return nil
}

// Refresh re-signs the read URLs before they expire.
func (w *Writer) Refresh(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.refreshOpenLocked(ctx)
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
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.readAtLocked(p, off)
}

func (w *Writer) readAtLocked(p []byte, off int64) (int, error) {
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
		var buf [pageSize]byte
		if err := w.readPageLocked(page, buf[:]); err != nil {
			return total, err
		}
		copy(p[:chunk], buf[pageOff:pageOff+chunk])
		total += int(chunk)
		p = p[chunk:]
		off += chunk
	}
	return total, nil
}

func (w *Writer) readPageLocked(page int64, out []byte) error {
	// The write layer is authoritative for dirty pages.
	if w.dirty[page] {
		n, err := w.tmp.ReadAt(out, page*pageSize)
		if err != nil && err != io.EOF {
			return err
		}
		for i := n; i < len(out); i++ {
			out[i] = 0
		}
		return nil
	}
	for i := range out {
		out[i] = 0
	}
	if w.manifest == nil {
		return nil
	}
	start := page * pageSize
	end := start + pageSize
	for _, e := range w.manifest.Extents {
		if e.Start >= end {
			break
		}
		if e.Start+e.Length <= start {
			continue
		}
		// Fill the part of this page covered by the extent.
		from := start
		if e.Start > from {
			from = e.Start
		}
		to := end
		if e.Start+e.Length < to {
			to = e.Start + e.Length
		}
		length := to - from
		if length <= 0 {
			continue
		}
		if e.Zero {
			continue
		}
		pack, err := w.fetchPackLocked(e.Pack)
		if err != nil {
			return err
		}
		packOff := e.Offset + (from - e.Start)
		if packOff < 0 || packOff+length > int64(len(pack)) {
			return fmt.Errorf("manifest extent points outside pack %s", e.Pack)
		}
		data := pack[packOff : packOff+length]
		if err := w.verifyExtentLocked(e, pack); err != nil {
			return err
		}
		copy(out[from-start:from-start+length], data)
	}
	return nil
}

// verifyExtentLocked checks an extent's checksum once. Packs are
// immutable and the result is kept in the writer, so a large extent is
// not hashed again on every page read.
func (w *Writer) verifyExtentLocked(e api.BlockExtent, pack []byte) error {
	if e.SHA256 == "" || e.Offset < 0 || e.Offset+e.Length > int64(len(pack)) {
		return nil
	}
	key := fmt.Sprintf("%s:%d:%d:%s", e.Pack, e.Offset, e.Length, e.SHA256)
	if w.verified[key] {
		return nil
	}
	if sha256Hex(pack[e.Offset:e.Offset+e.Length]) != e.SHA256 {
		return fmt.Errorf("checksum mismatch in pack %s", e.Pack)
	}
	w.verified[key] = true
	return nil
}

func (w *Writer) fetchPackLocked(key string) ([]byte, error) {
	if data, ok := w.cache[key]; ok {
		return data, nil
	}
	url := w.objectURLs[key]
	if url == "" {
		return nil, fmt.Errorf("no read URL for pack %s", key)
	}
	data, status, err := httpGet(url)
	if err != nil || status >= 400 {
		// The signed URL may have expired. Re-open once to re-sign it.
		if err2 := w.refreshOpenLocked(context.Background()); err2 == nil {
			if url2 := w.objectURLs[key]; url2 != "" && url2 != url {
				data, status, err = httpGet(url2)
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("read pack %s: %w", key, err)
	}
	if status >= 400 {
		return nil, fmt.Errorf("read pack %s: object store answered %d", key, status)
	}
	w.cache[key] = data
	return data, nil
}

func httpGet(url string) ([]byte, int, error) {
	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return data, resp.StatusCode, err
}

// WriteAt writes to the block's virtual disk, into the write layer.
func (w *Writer) WriteAt(p []byte, off int64) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if off < 0 || off >= w.size {
		return 0, fmt.Errorf("write outside the block")
	}
	if int64(len(p)) > w.size-off {
		return 0, fmt.Errorf("write outside the block")
	}
	total := 0
	for len(p) > 0 {
		page := off / pageSize
		pageOff := off % pageSize
		chunk := pageSize - pageOff
		if int64(len(p)) < chunk {
			chunk = int64(len(p))
		}
		if !w.dirty[page] && (pageOff != 0 || chunk != pageSize) {
			// Partial overwrite of a clean page: start from the
			// current page contents.
			var base [pageSize]byte
			if err := w.readPageCleanLocked(page, base[:]); err != nil {
				return total, err
			}
			if _, err := w.tmp.WriteAt(base[:], page*pageSize); err != nil {
				return total, err
			}
		}
		if _, err := w.tmp.WriteAt(p[:chunk], off); err != nil {
			return total, err
		}
		if !w.dirty[page] {
			w.dirty[page] = true
			w.dirtyBytes += pageSize
		}
		total += int(chunk)
		p = p[chunk:]
		off += chunk
	}
	return total, nil
}

// readPageCleanLocked reads a page from the published head, ignoring
// the write layer (used to seed a partially written clean page).
func (w *Writer) readPageCleanLocked(page int64, out []byte) error {
	for i := range out {
		out[i] = 0
	}
	if w.manifest == nil {
		return nil
	}
	start := page * pageSize
	end := start + pageSize
	for _, e := range w.manifest.Extents {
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
		if to <= from || e.Zero {
			continue
		}
		pack, err := w.fetchPackLocked(e.Pack)
		if err != nil {
			return err
		}
		length := to - from
		packOff := e.Offset + (from - e.Start)
		if packOff < 0 || packOff+length > int64(len(pack)) {
			return fmt.Errorf("manifest extent points outside pack %s", e.Pack)
		}
		if err := w.verifyExtentLocked(e, pack); err != nil {
			return err
		}
		copy(out[from-start:from-start+length], pack[packOff:packOff+length])
	}
	return nil
}

// Flush publishes the dirty write layer as a new head.
func (w *Writer) Publish(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.publishLocked(ctx)
}

func (w *Writer) publishLocked(ctx context.Context) error {
	if len(w.dirty) == 0 {
		w.lastPublish = time.Now()
		return nil
	}
	pages := make([]int64, 0, len(w.dirty))
	for p := range w.dirty {
		pages = append(pages, p)
	}
	sort.Slice(pages, func(i, j int) bool { return pages[i] < pages[j] })
	groups := [][]int64{}
	for _, p := range pages {
		if len(groups) == 0 || groups[len(groups)-1][len(groups[len(groups)-1])-1]+1 != p {
			groups = append(groups, []int64{p})
		} else {
			groups[len(groups)-1] = append(groups[len(groups)-1], p)
		}
	}
	uuid, err := randomID("", 8)
	if err != nil {
		return err
	}
	packKey := "blocks/" + w.ticket + "/" + uuid + ".pack"
	manifestKey := "blocks/" + w.ticket + "/" + uuid + ".manifest"

	var pack bytes.Buffer
	newExtents := make([]api.BlockExtent, 0, len(groups))
	for _, group := range groups {
		start := group[0] * pageSize
		length := int64(len(group)) * pageSize
		offset := int64(pack.Len())
		buf := make([]byte, length)
		for i, p := range group {
			n, err := w.tmp.ReadAt(buf[i*int(pageSize):(i+1)*int(pageSize)], p*pageSize)
			if err != nil && err != io.EOF {
				return fmt.Errorf("read write layer: %w", err)
			}
			for j := n; j < int(pageSize); j++ {
				buf[i*int(pageSize)+j] = 0
			}
		}
		pack.Write(buf)
		newExtents = append(newExtents, api.BlockExtent{
			Start: start, Length: length, Pack: packKey, Offset: offset,
			SHA256: sha256Hex(buf),
		})
	}
	baseExtents := []api.BlockExtent{}
	if w.manifest != nil {
		baseExtents = w.manifest.Extents
	}
	extents := subtractExtents(baseExtents, newExtents)
	extents = append(extents, newExtents...)
	sort.Slice(extents, func(i, j int) bool { return extents[i].Start < extents[j].Start })
	manifest := api.BlockManifest{Size: w.size, FS: w.fs, Extents: extents}
	manifestJSON, err := json.Marshal(&manifest)
	if err != nil {
		return err
	}
	packData := pack.Bytes()
	manifestSHA := sha256Hex(manifestJSON)
	objs := []api.BlockObject{
		{Key: packKey, Size: int64(len(packData)), SHA256: sha256Hex(packData)},
		{Key: manifestKey, Size: int64(len(manifestJSON)), SHA256: manifestSHA},
	}
	stage, err := w.client.StageBlock(ctx, w.block.ID, w.writer, w.ticket, objs)
	if err != nil {
		return err
	}
	uploads := map[string]string{}
	for _, u := range stage.Uploads {
		uploads[u.Key] = u.URL
	}
	if err := httpPut(uploads[packKey], packData); err != nil {
		return fmt.Errorf("upload pack: %w", err)
	}
	if err := httpPut(uploads[manifestKey], manifestJSON); err != nil {
		return fmt.Errorf("upload manifest: %w", err)
	}
	lease, err := w.client.CommitBlock(ctx, w.block.ID, api.BlockCommitRequest{
		Writer: w.writer, Ticket: w.ticket, ExpectedHead: w.head,
		ManifestKey: manifestKey, ManifestSize: int64(len(manifestJSON)),
		ManifestSHA256: manifestSHA,
	})
	if err != nil {
		return err
	}
	w.lease = *lease
	w.head = manifestKey
	w.manifest = &manifest
	w.dirty = map[int64]bool{}
	w.dirtyBytes = 0
	w.lastPublish = time.Now()
	// Refresh the signed URLs so the new pack can be read back.
	_ = w.refreshOpenLocked(ctx)
	return nil
}

func httpPut(url string, data []byte) error {
	if url == "" {
		return fmt.Errorf("no upload URL was signed")
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	req, err := http.NewRequest(http.MethodPut, url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.ContentLength = int64(len(data))
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("upload answered %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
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

// Final publishes the last checkpoint and releases the writer.
func (w *Writer) Final(ctx context.Context) error {
	w.StopMaintenance()
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.publishLocked(ctx); err != nil {
		_ = w.client.FailBlock(context.Background(), w.block.ID, w.writer, w.ticket)
		w.cleanupTemp()
		return err
	}
	if err := w.client.ReleaseBlock(ctx, w.block.ID, w.writer, w.ticket); err != nil {
		w.cleanupTemp()
		return err
	}
	w.cleanupTemp()
	return nil
}

// Abort releases the writer without publishing.
func (w *Writer) Abort(ctx context.Context) {
	w.StopMaintenance()
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.client.FailBlock(context.Background(), w.block.ID, w.writer, w.ticket)
	w.cleanupTemp()
}
