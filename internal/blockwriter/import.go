package blockwriter

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
)

// ImportResult is what an import produced.
type ImportResult struct {
	// Size is the block's virtual disk size in bytes.
	Size int64 `json:"size"`
	// Written is the number of image bytes written into the block.
	Written int64 `json:"written"`
}

// Import restores a raw sparse image produced by Export into a block.
//
// The image must be exactly the block's virtual size and contain the
// block's filesystem, matching what Export writes. A newly created empty
// block is imported into directly; an existing published filesystem is
// replaced only when force is true.
func Import(ctx context.Context, client *api.Client, block api.Block, path string, force bool) (ImportResult, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return ImportResult{}, fmt.Errorf("the import image is empty")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return ImportResult{}, fmt.Errorf("resolve the import image: %w", err)
	}
	size, err := validateImportImage(abs, block)
	if err != nil {
		return ImportResult{}, err
	}
	if !force {
		inspect, err := client.InspectBlock(ctx, block.ID)
		if err != nil {
			return ImportResult{}, err
		}
		if inspect.Head != "" || inspect.Manifest != nil {
			return ImportResult{}, fmt.Errorf("block %q already has a published filesystem; pass --force to import into it", block.Name)
		}
	}

	w, err := ForLocal(ctx, client, block)
	if err != nil {
		return ImportResult{}, err
	}
	if w.isPublishDeferred() {
		abortCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		w.Abort(abortCtx)
		return ImportResult{}, fmt.Errorf("block %q has a resized filesystem waiting to grow; mount it writable before importing", block.Name)
	}
	if !force && !w.Empty() {
		abortCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		w.Abort(abortCtx)
		return ImportResult{}, fmt.Errorf("block %q already has a published filesystem; pass --force to import into it", block.Name)
	}

	w.StartMaintenance(ctx)
	res, err := importImage(ctx, w, abs, size)
	if err != nil {
		abortCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		w.Abort(abortCtx)
		cancel()
		return ImportResult{}, err
	}
	finalCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := w.Final(finalCtx); err != nil {
		return ImportResult{}, err
	}
	return res, nil
}

// validateImportImage checks that path is the kind of raw image Export
// produces for a block with this size and filesystem.
func validateImportImage(path string, block api.Block) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, fmt.Errorf("open the import image: %w", err)
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("the import image %s is not a regular file", path)
	}
	size, err := api.ParseBlockSize(block.Size)
	if err != nil {
		return 0, err
	}
	if info.Size() != size {
		return 0, fmt.Errorf("the import image is %d bytes, but block %q is %s (%d bytes); import only accepts a raw image exported by tnt block export for a block of the same size", info.Size(), block.Name, block.Size, size)
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("open the import image: %w", err)
	}
	defer f.Close()
	buf := make([]byte, pageSize)
	if _, err := io.ReadFull(f, buf); err != nil {
		return 0, fmt.Errorf("read the import image header: %w", err)
	}
	switch block.FS {
	case api.BlockFSExt4:
		// The ext4 superblock starts at byte 1024; its magic is 0xef53 at
		// superblock offset 0x38.
		if buf[1024+0x38] != 0x53 || buf[1024+0x39] != 0xef {
			return 0, fmt.Errorf("the import image is not an ext4 filesystem image; import only accepts a raw image exported by tnt block export")
		}
	case api.BlockFSXFS:
		if string(buf[:4]) != "XFSB" {
			return 0, fmt.Errorf("the import image is not an xfs filesystem image; import only accepts a raw image exported by tnt block export")
		}
	default:
		return 0, fmt.Errorf("unsupported filesystem %q", block.FS)
	}
	return size, nil
}

// importImage streams the raw image into a fresh writer as a full disk
// replacement. The base manifest is dropped before writing, so holes in the
// image (and skipped all-zero pages) become sparse zeros rather than falling
// through to the previous block contents.
func importImage(ctx context.Context, w *Writer, path string, size int64) (ImportResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return ImportResult{}, fmt.Errorf("open the import image: %w", err)
	}
	defer f.Close()

	w.mu.Lock()
	w.manifest = nil
	w.mu.Unlock()

	const chunkSize = int64(1 << 20)
	if chunkSize%pageSize != 0 {
		return ImportResult{}, fmt.Errorf("import chunk size is not page aligned")
	}
	buf := make([]byte, chunkSize)
	var written int64
	for off := int64(0); off < size; {
		if err := ctx.Err(); err != nil {
			return ImportResult{}, err
		}
		n := size - off
		if n > chunkSize {
			n = chunkSize
		}
		if _, err := f.ReadAt(buf[:n], off); err != nil {
			return ImportResult{}, fmt.Errorf("read the import image at %d: %w", off, err)
		}
		pos := 0
		for pos < int(n) {
			pageEnd := pos + int(pageSize)
			if pageEnd > int(n) {
				pageEnd = int(n)
			}
			if allZero(buf[pos:pageEnd]) {
				pos = pageEnd
				continue
			}
			runStart := pos
			pos = pageEnd
			for pos < int(n) {
				nextEnd := pos + int(pageSize)
				if nextEnd > int(n) {
					nextEnd = int(n)
				}
				if allZero(buf[pos:nextEnd]) {
					break
				}
				pos = nextEnd
			}
			if _, err := w.WriteAt(buf[runStart:pos], off+int64(runStart)); err != nil {
				return ImportResult{}, fmt.Errorf("write the import image at %d: %w", off+int64(runStart), err)
			}
			written += int64(pos - runStart)
		}
		off += n
	}
	return ImportResult{Size: size, Written: written}, nil
}

func allZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}
