package blockwriter

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
)

// CompactResult describes one compaction pass.
type CompactResult struct {
	PacksBefore int   `json:"packs_before"`
	PacksAfter  int   `json:"packs_after"`
	LiveBytes   int64 `json:"live_bytes"`
	Changed     bool  `json:"changed"`
}

// maybeCompact runs one bounded background compaction pass when the manifest
// has accumulated enough packs or has a sparse pack worth rewriting. The pass
// never blocks writes: it reads immutable packs and files a new manifest with
// the latest head, while active writes stay in their local layer.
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
	selected := map[string]bool{}
	var selectedBytes int64
	add := func(pack string, n int64) {
		if selected[pack] || selectedBytes+n > compactBudgetBytes {
			return
		}
		selected[pack] = true
		selectedBytes += n
	}
	packList := make([]string, 0, packCount)
	for pack := range live {
		packList = append(packList, pack)
	}
	sort.Slice(packList, func(i, j int) bool {
		if live[packList[i]] != live[packList[j]] {
			return live[packList[i]] < live[packList[j]]
		}
		return packList[i] < packList[j]
	})
	if force {
		// An explicit compact rewrites every pack that fits the budget, even
		// when the manifest is below the background thresholds.
		for _, pack := range packList {
			n := live[pack]
			if selectedBytes+n > compactBudgetBytes {
				break
			}
			add(pack, n)
		}
	} else {
		// First reclaim sparse packs: a pack whose live bytes are at most half its
		// stored size has at least half of its bytes dead.
		for _, pack := range packList {
			size, ok := sizes[pack]
			if !ok || size <= 0 {
				continue
			}
			if live[pack]*2 <= size {
				add(pack, live[pack])
			}
		}
		// If there are still many packs, merge the smallest ones within budget.
		if packCount-len(selected) > compactMinPacks {
			for _, pack := range packList {
				if packCount-len(selected) <= compactMinPacks {
					break
				}
				add(pack, live[pack])
			}
		}
	}
	if len(selected) == 0 {
		return stats, nil
	}
	// A merge needs to touch at least two packs unless it is reclaiming a
	// sparse pack.
	anySparse := false
	for pack := range selected {
		if size, ok := sizes[pack]; ok && size > 0 && live[pack]*2 <= size {
			anySparse = true
			break
		}
	}
	if len(selected) < 2 && !anySparse {
		return stats, nil
	}

	uuid, err := randomID("", 8)
	if err != nil {
		return stats, err
	}
	packKey := "blocks/" + w.ticket + "/" + uuid + ".pack"
	manifestKey := "blocks/" + w.ticket + "/" + uuid + ".manifest"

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
	packHash := sha256.New()
	var packOffset int64
	newExtents := make([]api.BlockExtent, 0, len(base.Extents))
	baseExtents := append([]api.BlockExtent(nil), base.Extents...)
	sort.SliceStable(baseExtents, func(i, j int) bool { return baseExtents[i].Start < baseExtents[j].Start })

	for _, e := range baseExtents {
		if e.Zero || !selected[e.Pack] {
			newExtents = append(newExtents, e)
			continue
		}
		for at := int64(0); at < e.Length; {
			if err := ctx.Err(); err != nil {
				return stats, err
			}
			n := minInt64(extentChunkSize, e.Length-at)
			buf := make([]byte, n)
			if err := w.readPackRange(e.Pack, e.Offset+at, n, buf); err != nil {
				return stats, err
			}
			if _, err := bw.Write(buf); err != nil {
				return stats, err
			}
			packHash.Write(buf)
			newExtents = append(newExtents, api.BlockExtent{
				Start: e.Start + at, Length: n, Pack: packKey,
				Offset: packOffset, SHA256: sha256Hex(buf),
			})
			packOffset += n
			at += n
		}
	}
	if err := bw.Flush(); err != nil {
		return stats, err
	}
	if err := packFile.Sync(); err != nil {
		return stats, err
	}
	if _, err := packFile.Seek(0, io.SeekStart); err != nil {
		return stats, err
	}
	sort.SliceStable(newExtents, func(i, j int) bool { return newExtents[i].Start < newExtents[j].Start })
	manifest := &api.BlockManifest{Size: base.Size, FS: base.FS, Extents: newExtents}
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return stats, err
	}
	manifestSHA := sha256Hex(manifestJSON)
	packSHA := hex.EncodeToString(packHash.Sum(nil))
	objs := []api.BlockObject{}
	if packOffset > 0 {
		objs = append(objs, api.BlockObject{Key: packKey, Size: packOffset, SHA256: packSHA})
	}
	objs = append(objs, api.BlockObject{Key: manifestKey, Size: int64(len(manifestJSON)), SHA256: manifestSHA})

	stage, err := w.client.StageBlock(ctx, w.block.ID, w.writer, w.ticket, w.epoch, objs)
	if err != nil {
		return stats, err
	}
	uploads := map[string]string{}
	for _, u := range stage.Uploads {
		uploads[u.Key] = u.URL
	}
	if packOffset > 0 {
		if err := httpPutReader(uploads[packKey], packFile, packOffset); err != nil {
			return stats, fmt.Errorf("upload compacted pack: %w", err)
		}
	}
	if err := httpPutBytes(uploads[manifestKey], manifestJSON); err != nil {
		return stats, fmt.Errorf("upload compacted manifest: %w", err)
	}
	lease, err := w.client.CommitBlock(ctx, w.block.ID, api.BlockCommitRequest{
		Writer: w.writer, Ticket: w.ticket, Epoch: w.epoch, ExpectedHead: baseHead,
		ManifestKey: manifestKey, ManifestSize: int64(len(manifestJSON)),
		ManifestSHA256: manifestSHA,
	})
	committed := err == nil
	if err != nil {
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
		return stats, err
	}
	w.mu.Lock()
	if w.head == baseHead && w.frozen == nil {
		if lease != nil {
			w.lease = *lease
			if lease.Epoch != 0 {
				w.epoch = lease.Epoch
			}
		}
		w.head = manifestKey
		w.manifest = manifest
		w.objectSize[manifestKey] = int64(len(manifestJSON))
		if packOffset > 0 {
			w.objectSize[packKey] = packOffset
		}
	}
	w.mu.Unlock()
	_ = w.refreshURLs(ctx)
	// Keep the verified map from growing forever across compactions.
	w.mu.Lock()
	if len(w.verified) > 4096 {
		w.verified = map[string]bool{}
	}
	w.mu.Unlock()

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
