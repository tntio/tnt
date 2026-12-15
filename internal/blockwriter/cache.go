package blockwriter

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
)

const (
	cacheMagic        = "TNTRNG01"
	cacheHeaderSize   = 8 + 32 + 4 + 4 // magic, identity hash, length, CRC32C
	defaultCacheSlots = 4096
	maxCacheSlots     = 1 << 16
	minCacheSlots     = 2
	// A slot holds at most one 1 MiB range plus its header.
	slotBytes = rangeSize + cacheHeaderSize
)

var cacheCRC = crc32.MakeTable(crc32.Castagnoli)

// CacheStatusInfo describes the shared on-disk range cache of this machine.
type CacheStatusInfo struct {
	Dir           string `json:"dir"`
	Entries       int    `json:"entries"`
	Bytes         int64  `json:"bytes"`
	Slots         int    `json:"slots,omitempty"`
	CapacityBytes int64  `json:"capacity_bytes,omitempty"`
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

// BlockCacheSlots returns the configured number of fixed cache slots. The
// cache capacity is bounded by slots * (1 MiB + header); the default is
// 4096 slots, about 4 GiB of range data.
func BlockCacheSlots() int {
	if raw := strings.TrimSpace(os.Getenv("TNT_BLOCK_CACHE_SLOTS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err == nil && n >= minCacheSlots && n <= maxCacheSlots {
			return n
		}
	}
	if raw := strings.TrimSpace(os.Getenv("TNT_BLOCK_CACHE_BYTES")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err == nil && n >= int64(minCacheSlots)*slotBytes {
			slots := int(n / slotBytes)
			if slots > maxCacheSlots {
				slots = maxCacheSlots
			}
			if slots >= minCacheSlots {
				return slots
			}
		}
	}
	return defaultCacheSlots
}

type cacheSlotHeader struct {
	magic        [8]byte
	identityHash [32]byte
	length       uint32
	crc          uint32
}

func encodeSlotHeader(identity []byte, data []byte) cacheSlotHeader {
	var h cacheSlotHeader
	copy(h.magic[:], cacheMagic)
	h.identityHash = sha256.Sum256(identity)
	h.length = uint32(len(data))
	h.crc = crc32.Checksum(data, cacheCRC)
	return h
}

func (h cacheSlotHeader) bytes() []byte {
	out := make([]byte, cacheHeaderSize)
	copy(out[0:8], h.magic[:])
	copy(out[8:40], h.identityHash[:])
	binary.BigEndian.PutUint32(out[40:44], h.length)
	binary.BigEndian.PutUint32(out[44:48], h.crc)
	return out
}

func decodeSlotHeader(raw []byte) (cacheSlotHeader, bool) {
	var h cacheSlotHeader
	if len(raw) < cacheHeaderSize {
		return h, false
	}
	copy(h.magic[:], raw[0:8])
	copy(h.identityHash[:], raw[8:40])
	h.length = binary.BigEndian.Uint32(raw[40:44])
	h.crc = binary.BigEndian.Uint32(raw[44:48])
	if string(h.magic[:]) != cacheMagic {
		return cacheSlotHeader{}, false
	}
	return h, true
}

func cacheIdentity(pack string, index int64) string {
	return pack + ":" + strconv.FormatInt(index, 10)
}

func cacheSlotPaths(root string, identity string, slots int) (string, [2]string, int, uint32) {
	sum := sha256.Sum256([]byte(identity))
	sets := slots / 2
	if sets < 1 {
		sets = 1
	}
	set := int(binary.LittleEndian.Uint32(sum[0:4]) % uint32(sets))
	dir := filepath.Join(root, "slots")
	paths := [2]string{
		filepath.Join(dir, fmt.Sprintf("%05x", 2*set)),
		filepath.Join(dir, fmt.Sprintf("%05x", 2*set+1)),
	}
	lock := filepath.Join(root, "locks", fmt.Sprintf("%05x.lock", set))
	return lock, paths, set, binary.LittleEndian.Uint32(sum[4:8])
}

func readSlotFile(path string, identity []byte, want int64) ([]byte, bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer f.Close()
	rawHeader := make([]byte, cacheHeaderSize)
	if _, err := io.ReadFull(f, rawHeader); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, false, nil
		}
		return nil, false, err
	}
	h, ok := decodeSlotHeader(rawHeader)
	if !ok {
		return nil, false, nil
	}
	wantHash := sha256.Sum256(identity)
	if h.identityHash != wantHash {
		return nil, false, nil
	}
	if h.length == 0 || int64(h.length) > rangeSize {
		return nil, false, nil
	}
	if want > 0 && int64(h.length) != want {
		return nil, false, nil
	}
	data := make([]byte, h.length)
	if _, err := io.ReadFull(f, data); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if crc32.Checksum(data, cacheCRC) != h.crc {
		return nil, false, nil
	}
	return data, true, nil
}

// writeSlotFile publishes a range header last, so a torn write leaves an
// invalid slot that a later reader treats as a miss.
func writeSlotFile(path string, identity []byte, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Truncate(cacheHeaderSize + int64(len(data))); err != nil {
		return err
	}
	if _, err := f.WriteAt(make([]byte, cacheHeaderSize), 0); err != nil {
		return err
	}
	if _, err := f.WriteAt(data, cacheHeaderSize); err != nil {
		return err
	}
	h := encodeSlotHeader(identity, data)
	_, err = f.WriteAt(h.bytes(), 0)
	return err
}

func lookupCacheSlot(paths [2]string, identity []byte, want int64) ([]byte, bool, int) {
	for i, path := range paths {
		data, ok, err := readSlotFile(path, identity, want)
		if err == nil && ok {
			return data, true, i
		}
	}
	return nil, false, -1
}

// fetchSharedRange reads an immutable pack range through the shared,
// checksummed slot cache. Concurrent misses across processes share one
// fill through a per-set flock; torn or corrupted entries are misses and
// are refetched from the object store.
func fetchSharedRange(pack string, index, want int64, fetch func() ([]byte, error)) ([]byte, error) {
	root := BlockCacheDir()
	if root == "" {
		return fetch()
	}
	slots := BlockCacheSlots()
	identity := cacheIdentity(pack, index)
	lockPath, paths, _, pick := cacheSlotPaths(root, identity, slots)
	identityBytes := []byte(identity)
	if err := os.MkdirAll(filepath.Dir(paths[0]), 0755); err != nil {
		return fetch()
	}
	if err := os.MkdirAll(filepath.Dir(lockPath), 0755); err != nil {
		return fetch()
	}
	// Fast path: a valid cached range needs only a shared lock.
	lock, err := cacheLock(context.Background(), lockPath, false)
	if err != nil {
		return fetch()
	}
	if data, ok, _ := lookupCacheSlot(paths, identityBytes, want); ok {
		_ = unlockCache(lock)
		return data, nil
	}
	_ = unlockCache(lock)
	// Miss: serialize filling the set across goroutines and processes.
	lock, err = cacheLock(context.Background(), lockPath, true)
	if err != nil {
		return fetch()
	}
	defer unlockCache(lock)
	if data, ok, _ := lookupCacheSlot(paths, identityBytes, want); ok {
		return data, nil
	}
	data, err := fetch()
	if err != nil {
		return nil, err
	}
	if want > 0 && int64(len(data)) != want {
		return nil, fmt.Errorf("range %s returned %d bytes, expected %d", identity, len(data), want)
	}
	if len(data) == 0 || int64(len(data)) > rangeSize {
		return nil, fmt.Errorf("range %s has invalid size %d", identity, len(data))
	}
	victim := paths[int(pick)%len(paths)]
	// Prefer a slot that is empty or holds another range.
	for _, path := range paths {
		if _, ok, err := readSlotFile(path, identityBytes, want); err == nil && ok {
			// Should not happen after the locked lookup, but keep it.
			return data, nil
		}
		if _, err := os.Stat(path); err != nil {
			victim = path
			break
		}
	}
	if err := writeSlotFile(victim, identityBytes, data); err != nil && !errors.Is(err, os.ErrNotExist) {
		// Disk full or read-only cache is not a reason to fail the read.
		return data, nil
	}
	return data, nil
}

// BlockCacheStatus reports how much the shared range cache holds.
func BlockCacheStatus() (CacheStatusInfo, error) {
	slots := BlockCacheSlots()
	info := CacheStatusInfo{
		Dir:           BlockCacheDir(),
		Slots:         slots,
		CapacityBytes: int64(slots) * slotBytes,
	}
	if info.Dir == "" {
		return info, nil
	}
	slotDir := filepath.Join(info.Dir, "slots")
	entries, err := os.ReadDir(slotDir)
	if err != nil && !os.IsNotExist(err) {
		return info, err
	}
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".tmp-") {
			continue
		}
		path := filepath.Join(slotDir, entry.Name())
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		header := make([]byte, cacheHeaderSize)
		_, readErr := io.ReadFull(f, header)
		f.Close()
		if readErr != nil {
			continue
		}
		h, ok := decodeSlotHeader(header)
		if !ok || h.length == 0 || int64(h.length) > rangeSize {
			continue
		}
		info.Entries++
		info.Bytes += cacheHeaderSize + int64(h.length)
	}
	return info, nil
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

// PrewarmResult says how much a prewarm pass fetched and verified.
type PrewarmResult struct {
	Packs    int   `json:"packs"`
	Bytes    int64 `json:"bytes"`
	Extents  int   `json:"extents"`
	Verified int   `json:"verified"`
}

// Prewarm reads a block's live extents into the shared range cache and
// verifies each extent checksum, so a trusted cache fill either validates
// completely or fails without leaving a half-trusted warm cache claim.
func Prewarm(ctx context.Context, client *api.Client, block api.Block) (PrewarmResult, error) {
	w, err := ForRead(ctx, client, block)
	if err != nil {
		return PrewarmResult{}, err
	}
	defer func() {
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
	extents, verified := 0, 0
	for _, e := range manifest.Extents {
		if e.Zero {
			continue
		}
		extents++
		packs[e.Pack] = true
		hash := sha256.New()
		var extentRead int64
		for at := int64(0); at < e.Length; {
			if err := ctx.Err(); err != nil {
				return PrewarmResult{}, err
			}
			n := minInt64(extentChunkSize, e.Length-at)
			buf := make([]byte, n)
			if err := w.readPackRange(e.Pack, e.Offset+at, n, buf); err != nil {
				return PrewarmResult{}, err
			}
			hash.Write(buf)
			bytes += n
			extentRead += n
			at += n
		}
		if e.SHA256 != "" {
			if got := hexHash(hash.Sum(nil)); got != e.SHA256 {
				return PrewarmResult{}, fmt.Errorf("checksum mismatch in pack %s at %d", e.Pack, e.Start)
			}
			verified++
		}
		if extentRead != e.Length {
			return PrewarmResult{}, fmt.Errorf("short extent %d in pack %s", e.Start, e.Pack)
		}
	}
	return PrewarmResult{Packs: len(packs), Bytes: bytes, Extents: extents, Verified: verified}, nil
}

func hexHash(data []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, len(data)*2)
	for i, b := range data {
		out[i*2] = digits[b>>4]
		out[i*2+1] = digits[b&0x0f]
	}
	return string(out)
}
