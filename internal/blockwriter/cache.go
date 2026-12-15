package blockwriter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
)

// CacheStatusInfo describes the shared on-disk range cache of this machine.
type CacheStatusInfo struct {
	Dir     string `json:"dir"`
	Entries int    `json:"entries"`
	Bytes   int64  `json:"bytes"`
}

// BlockCacheDir returns the directory holding the shared range cache.
func BlockCacheDir() string {
	if v := strings.TrimSpace(os.Getenv("TNT_BLOCK_CACHE_DIR")); v != "" {
		return v
	}
	if runtime.GOOS == "linux" {
		return "/var/cache/tnt/blocks"
	}
	if dir, err := os.UserCacheDir(); err == nil {
		return filepath.Join(dir, "tnt", "blocks")
	}
	return ""
}

func cacheRangePath(pack string, index int64) (string, bool) {
	root := BlockCacheDir()
	if root == "" {
		return "", false
	}
	sum := sha256.Sum256([]byte(pack))
	h := hex.EncodeToString(sum[:])
	return filepath.Join(root, "ranges", h[:2], fmt.Sprintf("%s-%d", h, index)), true
}

func readDiskRange(pack string, index, want int64) ([]byte, bool) {
	path, ok := cacheRangePath(pack, index)
	if !ok {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	if want > 0 && int64(len(data)) != want {
		_ = os.Remove(path)
		return nil, false
	}
	if want <= 0 && (len(data) == 0 || int64(len(data)) > rangeSize) {
		_ = os.Remove(path)
		return nil, false
	}
	return data, true
}

func writeDiskRange(pack string, index int64, data []byte) {
	path, ok := cacheRangePath(pack, index)
	if !ok || len(data) == 0 {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return
	}
	name := tmp.Name()
	cleanup := func() {
		tmp.Close()
		_ = os.Remove(name)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return
	}
	_ = os.Chmod(name, 0o644)
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
	}
}

// BlockCacheStatus reports how much the shared range cache holds.
func BlockCacheStatus() (CacheStatusInfo, error) {
	info := CacheStatusInfo{Dir: BlockCacheDir()}
	if info.Dir == "" {
		return info, nil
	}
	err := filepath.WalkDir(info.Dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".tmp-") {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		info.Entries++
		info.Bytes += fi.Size()
		return nil
	})
	if os.IsNotExist(err) {
		err = nil
	}
	return info, err
}

// ClearBlockCache removes every cached range of this machine.
func ClearBlockCache() (CacheStatusInfo, error) {
	before, err := BlockCacheStatus()
	if err != nil {
		return before, err
	}
	if before.Dir == "" {
		return before, nil
	}
	if err := os.RemoveAll(before.Dir); err != nil {
		return before, err
	}
	return before, nil
}

// PrewarmResult says how much a prewarm pass fetched.
type PrewarmResult struct {
	Packs int   `json:"packs"`
	Bytes int64 `json:"bytes"`
}

// Prewarm reads a block's live extents into the shared range cache.
func Prewarm(ctx context.Context, client *api.Client, block api.Block) (PrewarmResult, error) {
	w, err := ForRead(ctx, client, block)
	if err != nil {
		return PrewarmResult{}, err
	}
	defer func() {
		// Use a fresh context so a cancelled caller does not leak the pin.
		releaseCtx, releaseCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer releaseCancel()
		_ = w.client.ReleaseReader(releaseCtx, w.block.ID, w.readerID)
	}()
	if w.Empty() {
		return PrewarmResult{}, fmt.Errorf("block %q has no published filesystem to prewarm", block.Name)
	}
	w.mu.Lock()
	manifest := w.manifest
	w.mu.Unlock()
	packs := map[string]bool{}
	var bytes int64
	for _, e := range manifest.Extents {
		if e.Zero {
			continue
		}
		if err := w.verifyExtent(e); err != nil {
			return PrewarmResult{}, err
		}
		packs[e.Pack] = true
		for at := int64(0); at < e.Length; {
			n := minInt64(extentChunkSize, e.Length-at)
			buf := make([]byte, n)
			if err := w.readPackRange(e.Pack, e.Offset+at, n, buf); err != nil {
				return PrewarmResult{}, err
			}
			bytes += n
			at += n
		}
	}
	return PrewarmResult{Packs: len(packs), Bytes: bytes}, nil
}
