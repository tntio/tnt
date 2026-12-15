package blockwriter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
)

// ExportResult is what an export produced.
type ExportResult struct {
	Size    int64 `json:"size"`
	Written int64 `json:"written"`
}

// Export writes the block's current published head as a sparse raw image.
// It takes a reader pin, not the writer lease, so it also works on a block
// another writer is using.
func Export(ctx context.Context, client *api.Client, block api.Block, path string, force bool) (ExportResult, error) {
	if path == "" {
		return ExportResult{}, fmt.Errorf("the export destination is empty")
	}
	if !force {
		if _, err := os.Stat(path); err == nil {
			return ExportResult{}, fmt.Errorf("destination %s already exists; pass --force to overwrite", path)
		} else if !os.IsNotExist(err) {
			return ExportResult{}, err
		}
	}
	w, err := ForRead(ctx, client, block)
	if err != nil {
		return ExportResult{}, err
	}
	defer func() {
		relCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = w.Final(relCtx)
	}()
	if w.Empty() {
		return ExportResult{}, fmt.Errorf("block %q has no published filesystem to export", block.Name)
	}
	w.mu.Lock()
	extents := append([]api.BlockExtent(nil), w.manifest.Extents...)
	w.mu.Unlock()

	dir := filepath.Dir(path)
	base := filepath.Base(path)
	tmp, err := os.CreateTemp(dir, "."+base+".tnt-export-*")
	if err != nil {
		return ExportResult{}, fmt.Errorf("create the export file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Truncate(w.size); err != nil {
		cleanup()
		return ExportResult{}, fmt.Errorf("size the export file: %w", err)
	}
	var written int64
	for _, e := range extents {
		if err := ctx.Err(); err != nil {
			cleanup()
			return ExportResult{}, err
		}
		if e.Zero {
			continue
		}
		if err := w.verifyExtent(e); err != nil {
			cleanup()
			return ExportResult{}, err
		}
		for at := int64(0); at < e.Length; {
			n := minInt64(extentChunkSize, e.Length-at)
			buf := make([]byte, n)
			if err := w.readPackRange(e.Pack, e.Offset+at, n, buf); err != nil {
				cleanup()
				return ExportResult{}, err
			}
			if _, err := tmp.WriteAt(buf, e.Start+at); err != nil {
				cleanup()
				return ExportResult{}, fmt.Errorf("write the export file: %w", err)
			}
			written += n
			at += n
		}
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return ExportResult{}, err
	}
	if err := tmp.Chmod(0o644); err != nil {
		cleanup()
		return ExportResult{}, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return ExportResult{}, err
	}
	if !force {
		if _, err := os.Lstat(path); err == nil {
			_ = os.Remove(tmpName)
			return ExportResult{}, fmt.Errorf("destination %s already exists; pass --force to overwrite", path)
		}
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return ExportResult{}, fmt.Errorf("finish the export file: %w", err)
	}
	return ExportResult{Size: w.size, Written: written}, nil
}
