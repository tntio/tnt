package blockwriter

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockmanifest"
)

const (
	compactMinPacks       = 32
	compactWindowBytes    = int64(1 << 20)
	compactWindowRowLimit = 16
	compactChunkSize      = api.BlockExtentSize * 256 // 1 MiB
)

// Variables so tests can exercise partial drains and manifest pressure
// without large packs or manifests.
var (
	compactBudgetBytes     = int64(64 << 20)
	compactMinPartialBytes = int64(48 << 20)
	compactExtentTrigger   = 8192
	compactManifestTrigger = int64(8 << 20)
)

// CompactResult describes one compaction pass.
type CompactResult struct {
	PacksBefore    int   `json:"packs_before"`
	PacksAfter     int   `json:"packs_after"`
	LiveBytes      int64 `json:"live_bytes"`
	RewrittenBytes int64 `json:"rewritten_bytes,omitempty"`
	Changed        bool  `json:"changed"`
}

type logicalRange struct {
	start int64
	end   int64
}

type compactSelection struct {
	full      map[string]bool
	partial   map[string]int64
	windows   []logicalRange
	anySparse bool
}

func (p compactSelection) empty() bool {
	return len(p.full) == 0 && len(p.partial) == 0 && len(p.windows) == 0
}

// crowdedWindows selects 1 MiB logical windows with many small extent
// boundaries, up to budget bytes. Copying these windows into one new pack
// coalesces rows without rewriting the whole disk.
func crowdedWindows(extents []api.BlockExtent, size, budget int64) []logicalRange {
	if budget < api.BlockExtentSize {
		return nil
	}
	out := []logicalRange{}
	var windowStart int64 = -1
	rows := 0
	for _, e := range extents {
		start := e.Start / compactWindowBytes * compactWindowBytes
		if start != windowStart {
			windowStart = start
			rows = 0
		}
		rows++
		if rows != compactWindowRowLimit+1 {
			continue
		}
		end := minInt64(start+compactWindowBytes, size)
		if end-start <= budget {
			out = append(out, logicalRange{start: start, end: end})
			budget -= end - start
		}
	}
	return out
}

// maybeCompact runs one bounded background compaction pass when the
// manifest has accumulated enough packs, sparse packs, or crowded
// extent windows. The pass never blocks writes: it reads immutable packs
// and files a new manifest with the latest head, while active writes stay
// in their local layer.
func (w *Writer) maybeCompact(ctx context.Context) error {
	_, err := w.compactPass(ctx, false)
	return err
}

// Compact takes a short writer lease, forces one compaction pass and releases
// the block. The block must be detached.
func Compact(ctx context.Context, client *api.Client, block api.Block) (CompactResult, error) {
	w, err := ForLocal(ctx, client, block)
	if err != nil {
		return CompactResult{}, err
	}
	res, err := w.compactPass(ctx, true)
	if err != nil {
		w.Abort(context.Background())
		return res, err
	}
	if err := w.Final(ctx); err != nil {
		return res, err
	}
	return res, nil
}

func (w *Writer) compactPass(ctx context.Context, force bool) (CompactResult, error) {
	if w.readOnly {
		return CompactResult{}, nil
	}
	if w.isPublishDeferred() {
		if force {
			return CompactResult{}, fmt.Errorf("block %q has a resized filesystem waiting to grow; mount it writable before compacting", w.block.Name)
		}
		return CompactResult{}, nil
	}
	// Staged objects are scoped to the writer's ticket: a commit verifies
	// and deletes every staged object for that ticket. Compaction and a
	// checkpoint therefore must not stage or commit at the same time.
	// Writes do not take pubMu, so they keep running (and pacing) while
	// compaction waits for its object-store round trip.
	w.pubMu.Lock()
	defer w.pubMu.Unlock()
	w.mu.Lock()
	if w.failed != nil {
		err := w.failed
		w.mu.Unlock()
		return CompactResult{}, err
	}
	if w.frozen != nil || w.manifest == nil {
		w.mu.Unlock()
		return CompactResult{}, nil
	}
	base := w.manifest
	baseHead := w.head
	token := writerLease{writer: w.writer, ticket: w.ticket, epoch: w.epoch}
	sizes := make(map[string]int64, len(w.objectSize))
	for k, v := range w.objectSize {
		sizes[k] = v
	}
	w.mu.Unlock()

	live := map[string]int64{}
	var liveTotal int64
	for _, e := range base.Extents {
		if e.Zero {
			continue
		}
		live[e.Pack] += e.Length
		liveTotal += e.Length
	}
	packCount := len(live)
	stats := CompactResult{PacksBefore: packCount, PacksAfter: packCount, LiveBytes: liveTotal}
	if packCount == 0 {
		return stats, nil
	}
	packs := make([]string, 0, packCount)
	for pack := range live {
		packs = append(packs, pack)
	}
	sort.Slice(packs, func(i, j int) bool {
		if live[packs[i]] != live[packs[j]] {
			return live[packs[i]] < live[packs[j]]
		}
		return packs[i] < packs[j]
	})
	plan := compactSelection{full: map[string]bool{}, partial: map[string]int64{}}
	budget := compactBudgetBytes
	selectFull := func(pack string) {
		if plan.full[pack] || plan.partial[pack] > 0 {
			return
		}
		n := live[pack]
		if n > budget {
			return
		}
		plan.full[pack] = true
		budget -= n
	}
	selectPartial := func(pack string) bool {
		if budget < compactMinPartialBytes {
			return false
		}
		chunk := budget / api.BlockExtentSize * api.BlockExtentSize
		if chunk < compactMinPartialBytes {
			return false
		}
		plan.partial[pack] = chunk
		budget -= chunk
		return true
	}
	// Sparse packs are rewritten first; a pack whose live bytes are at
	// most half its stored size has at least half dead bytes.
	for _, pack := range packs {
		size, ok := sizes[pack]
		if !ok || size <= 0 || live[pack]*2 > size {
			continue
		}
		plan.anySparse = true
		if live[pack] <= budget {
			selectFull(pack)
		} else if selectPartial(pack) {
			break
		}
	}
	if force {
		for _, pack := range packs {
			if len(plan.full)+len(plan.partial) > 0 && budget < api.BlockExtentSize {
				break
			}
			selectFull(pack)
		}
	} else {
		remaining := len(packs) - len(plan.full) - len(plan.partial)
		if remaining > compactMinPacks {
			for _, pack := range packs {
				if remaining <= compactMinPacks {
					break
				}
				if plan.full[pack] || plan.partial[pack] > 0 {
					continue
				}
				before := len(plan.full)
				selectFull(pack)
				if len(plan.full) > before {
					remaining--
				}
			}
		}
	}
	// Row/size pressure: rewrite crowded windows even if they contain
	// inherited packs; inherited packs stay untouched outside these windows.
	manifestBytes := int64(len(mustMarshalManifest(base)))
	if len(base.Extents) > compactExtentTrigger || manifestBytes > compactManifestTrigger {
		plan.windows = crowdedWindows(base.Extents, base.Size, budget)
	}
	if plan.empty() {
		return stats, nil
	}
	if len(plan.full) == 1 && len(plan.partial) == 0 && len(plan.windows) == 0 && !plan.anySparse {
		return stats, nil
	}

	uuid, err := randomID("", 8)
	if err != nil {
		return stats, err
	}
	packKey := "blocks/" + token.ticket + "/" + uuid + ".pack"
	manifestKey := "blocks/" + token.ticket + "/" + uuid + ".manifest"

	packFile, err := os.CreateTemp("", "tnt-compact-*")
	if err != nil {
		return stats, err
	}
	cleanup := func() {
		if packFile != nil {
			name := packFile.Name()
			packFile.Close()
			os.Remove(name)
			packFile = nil
		}
	}
	defer cleanup()
	bw := bufio.NewWriterSize(packFile, 1<<20)
	var packOffset int64
	newExtents := make([]api.BlockExtent, 0, len(base.Extents))
	baseExtents := append([]api.BlockExtent(nil), base.Extents...)
	sort.SliceStable(baseExtents, func(i, j int) bool { return baseExtents[i].Start < baseExtents[j].Start })
	windows := plan.windows
	windowIdx := 0
	windowEndAt := func(pos int64) int64 {
		for windowIdx < len(windows) && windows[windowIdx].end <= pos {
			windowIdx++
		}
		if windowIdx < len(windows) && windows[windowIdx].start <= pos && pos < windows[windowIdx].end {
			return windows[windowIdx].end
		}
		return pos
	}
	nextWindowStart := func(pos int64) int64 {
		for windowIdx < len(windows) && windows[windowIdx].end <= pos {
			windowIdx++
		}
		if windowIdx < len(windows) && windows[windowIdx].start > pos {
			return windows[windowIdx].start
		}
		return 0
	}
	for _, e := range baseExtents {
		if e.Zero {
			newExtents = append(newExtents, e)
			continue
		}
		for at := int64(0); at < e.Length; {
			if err := ctx.Err(); err != nil {
				return stats, err
			}
			pos := e.Start + at
			remaining := e.Length - at
			copyLen := int64(0)
			if plan.full[e.Pack] {
				copyLen = remaining
			}
			if copyLen == 0 && plan.partial[e.Pack] > 0 {
				copyLen = minInt64(remaining, plan.partial[e.Pack])
			}
			if copyLen == 0 && len(windows) > 0 {
				if end := windowEndAt(pos); end > pos {
					copyLen = minInt64(remaining, end-pos)
				}
			}
			if copyLen > compactChunkSize {
				copyLen = compactChunkSize
			}
			if copyLen > 0 {
				buf := make([]byte, copyLen)
				if err := w.readPackRange(e.Pack, e.Offset+at, copyLen, buf); err != nil {
					return stats, err
				}
				if _, err := bw.Write(buf); err != nil {
					return stats, err
				}
				newExtents = append(newExtents, api.BlockExtent{
					Start: pos, Length: copyLen, Pack: packKey,
					Offset: packOffset,
				})
				if plan.partial[e.Pack] > 0 {
					plan.partial[e.Pack] -= copyLen
					if plan.partial[e.Pack] <= 0 {
						delete(plan.partial, e.Pack)
					}
				}
				packOffset += copyLen
				stats.RewrittenBytes += copyLen
				at += copyLen
				continue
			}
			keepLen := remaining
			if len(windows) > 0 && copyLen == 0 {
				if start := nextWindowStart(pos); start > pos && start < pos+keepLen {
					keepLen = start - pos
				}
			}
			piece := e
			piece.Start = pos
			piece.Length = keepLen
			piece.Offset = e.Offset + at
			newExtents = append(newExtents, piece)
			at += keepLen
		}
	}
	if err := bw.Flush(); err != nil {
		return stats, err
	}
	if err := packFile.Sync(); err != nil {
		return stats, err
	}
	if packOffset == 0 {
		return stats, nil
	}
	// Merge adjacent copied chunks up to the extent chunk size.
	merged := make([]api.BlockExtent, 0, len(newExtents))
	for _, e := range newExtents {
		if len(merged) > 0 {
			last := &merged[len(merged)-1]
			if e.Pack == packKey && last.Pack == packKey &&
				last.Start+last.Length == e.Start &&
				last.Offset+last.Length == e.Offset &&
				last.Length+e.Length <= compactChunkSize {
				last.Length += e.Length
				continue
			}
		}
		merged = append(merged, e)
	}
	if _, err := packFile.Seek(0, io.SeekStart); err != nil {
		return stats, err
	}
	manifest := &api.BlockManifest{Size: base.Size, FS: base.FS, Extents: merged}
	manifestRaw, err := blockmanifest.Encode(manifest)
	if err != nil {
		return stats, err
	}
	objs := []api.BlockObject{{Key: packKey, Size: packOffset}}
	objs = append(objs, api.BlockObject{Key: manifestKey, Size: int64(len(manifestRaw))})

	stage, err := w.client.StageBlock(ctx, w.block.ID, token.writer, token.ticket, token.epoch, objs)
	if err != nil {
		return stats, err
	}
	uploads := map[string]api.BlockUpload{}
	for _, u := range stage.Uploads {
		uploads[u.Key] = u
	}
	if err := w.uploadStagedFile(ctx, token, uploads[packKey], packFile, packOffset); err != nil {
		return stats, fmt.Errorf("upload compacted pack: %w", err)
	}
	if err := w.uploadStagedBytes(ctx, token, uploads[manifestKey], manifestRaw); err != nil {
		return stats, fmt.Errorf("upload compacted manifest: %w", err)
	}
	abandoned := false
	commitErr := func() error {
		w.mu.Lock()
		if w.failed != nil {
			err := w.failed
			w.mu.Unlock()
			return err
		}
		if w.head != baseHead || w.frozen != nil {
			// A checkpoint or another compaction advanced the head while
			// this pass was uploading. Leave the new head alone.
			w.mu.Unlock()
			abandoned = true
			return nil
		}
		w.mu.Unlock()
		leased, err := w.client.CommitBlock(ctx, w.block.ID, api.BlockCommitRequest{
			Writer: token.writer, Ticket: token.ticket, Epoch: token.epoch, ExpectedHead: baseHead,
			ManifestKey: manifestKey, ManifestSize: int64(len(manifestRaw)),
		})
		committed := err == nil
		if err != nil {
			probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			probeOpen, probeErr := w.openState(probeCtx)
			cancel()
			if probeErr == nil && probeOpen.Head == manifestKey && probeOpen.Manifest != nil {
				committed = true
				leased = &probeOpen.BlockLease
				manifest = probeOpen.Manifest
				err = nil
			}
		}
		if !committed {
			return err
		}
		w.mu.Lock()
		if w.head == baseHead && w.frozen == nil {
			if leased != nil {
				w.lease = *leased
				if leased.Epoch != 0 {
					w.epoch = leased.Epoch
				}
			}
			w.head = manifestKey
			w.manifest = manifest
			w.objectSize[manifestKey] = int64(len(manifestRaw))
			if packOffset > 0 {
				w.objectSize[packKey] = packOffset
			}
		}
		w.mu.Unlock()
		return nil
	}()
	if commitErr != nil {
		return stats, commitErr
	}
	if abandoned {
		return stats, nil
	}
	_ = w.refreshURLs(ctx)

	after := map[string]int64{}
	var afterTotal int64
	for _, e := range manifest.Extents {
		if e.Zero {
			continue
		}
		after[e.Pack] += e.Length
		afterTotal += e.Length
	}
	stats.PacksAfter = len(after)
	stats.LiveBytes = afterTotal
	stats.Changed = true
	return stats, nil
}
