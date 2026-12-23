package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// Block states.
const (
	// BlockStateDetached means nobody is using the block.
	BlockStateDetached = "detached"
	// BlockStateAttached means a writer holds it: a running box uses it
	// as its root, or a Linux machine has it mounted through tnt.
	BlockStateAttached = "attached"
)

// Block access levels.
const (
	// BlockAccessOwner means the block belongs to the caller's project.
	BlockAccessOwner = "owner"
	// BlockAccessPublic means the block is public: everybody may see it
	// and fork it.
	BlockAccessPublic = "public"
)

// Block filesystems.
const (
	BlockFSExt4 = "ext4"
	BlockFSXFS  = "xfs"
)

// Block size limits.
const (
	// DefaultBlockSize is 10 GiB.
	DefaultBlockSize int64 = 10 << 30
	// MaxBlockSize is 16 TiB.
	MaxBlockSize int64 = 16 << 40
	// BlockExtentSize is the granularity of a manifest extent: 4 KiB.
	BlockExtentSize int64 = 4096
)

// Block is a block: a logical disk a project owns.
type Block struct {
	// ID is the block's identity: blk_... .
	ID string `json:"id"`
	// Name is the label a person gave it. It is not unique.
	Name string `json:"name"`
	// Size is the block's canonical size, like 10G.
	Size string `json:"size"`
	// FS is the filesystem: ext4 or xfs.
	FS string `json:"fs"`
	// State is detached or attached.
	State string `json:"state"`
	// Access is owner or public.
	Access string `json:"access"`
	// Parent is the id of the block this one was forked from, if any.
	Parent string `json:"parent,omitempty"`
	// Box is the name of the box this block is bound to, if any.
	Box string `json:"box,omitempty"`
	// CreatedAt is when the block was created.
	CreatedAt string `json:"created_at,omitempty"`
}

// ParseBlockSize parses a block size with a K/M/G/T suffix.
func ParseBlockSize(raw string) (int64, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return 0, fmt.Errorf("invalid size %q", raw)
	}
	suffix := text[len(text)-1]
	multiplier := int64(1)
	digits := text
	switch suffix {
	case 'K', 'k':
		multiplier = 1 << 10
		digits = text[:len(text)-1]
	case 'M', 'm':
		multiplier = 1 << 20
		digits = text[:len(text)-1]
	case 'G', 'g':
		multiplier = 1 << 30
		digits = text[:len(text)-1]
	case 'T', 't':
		multiplier = 1 << 40
		digits = text[:len(text)-1]
	case 'B', 'b':
		digits = text[:len(text)-1]
	default:
		if suffix < '0' || suffix > '9' {
			return 0, fmt.Errorf("invalid size %q", raw)
		}
	}
	if digits == "" {
		return 0, fmt.Errorf("invalid size %q", raw)
	}
	var n int64
	for _, r := range digits {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("invalid size %q", raw)
		}
		n = n*10 + int64(r-'0')
		if n > MaxBlockSize {
			return 0, fmt.Errorf("invalid size %q: the largest block is 16T", raw)
		}
	}
	size := n * multiplier
	if size <= 0 {
		return 0, fmt.Errorf("invalid size %q", raw)
	}
	if size > MaxBlockSize {
		return 0, fmt.Errorf("invalid size %q: the largest block is 16T", raw)
	}
	if size%BlockExtentSize != 0 {
		return 0, fmt.Errorf("invalid size %q: a block is a whole number of 4 KiB extents", raw)
	}
	return size, nil
}

// FormatBlockSize renders a size in the canonical form: the largest unit
// that divides it exactly, or bytes.
func FormatBlockSize(size int64) string {
	units := []struct {
		suffix string
		size   int64
	}{
		{"T", 1 << 40},
		{"G", 1 << 30},
		{"M", 1 << 20},
		{"K", 1 << 10},
	}
	for _, unit := range units {
		if size >= unit.size && size%unit.size == 0 {
			return fmt.Sprintf("%d%s", size/unit.size, unit.suffix)
		}
	}
	return fmt.Sprintf("%dB", size)
}

// ValidBlockFS says whether a filesystem name is supported.
func ValidBlockFS(fs string) bool {
	return fs == BlockFSExt4 || fs == BlockFSXFS
}

// BlockExtent is one range of a block's manifest.
type BlockExtent struct {
	// Start is the logical offset in bytes.
	Start int64 `json:"start"`
	// Length is the range length in bytes.
	Length int64 `json:"length"`
	// Pack is the object key holding the data, when Zero is false.
	Pack string `json:"pack,omitempty"`
	// Offset is where the range starts inside Pack.
	Offset int64 `json:"offset,omitempty"`
	// Zero means the range reads as zeros.
	Zero bool `json:"zero,omitempty"`
}

// BlockManifest describes the current published version of a block.
type BlockManifest struct {
	// Size is the virtual size of the block in bytes.
	Size int64 `json:"size"`
	// FS is the filesystem name.
	FS string `json:"fs"`
	// Extents are the mapped ranges, sorted by Start and non-overlapping.
	Extents []BlockExtent `json:"extents"`
}

// BlockLease is the answer to claiming or opening a block as a writer.
type BlockLease struct {
	// Block is the block as the caller sees it.
	Block Block `json:"block"`
	// Writer is the writer id holding the lease.
	Writer string `json:"writer"`
	// Ticket is the lease's ticket; object keys are scoped to it.
	Ticket string `json:"ticket"`
	// LeaseExpiresAt is when the lease expires unless renewed.
	LeaseExpiresAt string `json:"lease_expires_at"`
	// Head is the manifest key of the published head, empty for an
	// empty block.
	Head string `json:"head,omitempty"`
	// Epoch is the block's writer lease epoch when this lease was granted.
	Epoch int64 `json:"lease_epoch,omitempty"`
}

// BlockObject is one object the platform signed a URL for.
type BlockObject struct {
	Key  string `json:"key"`
	Size int64  `json:"size"`
	URL  string `json:"url,omitempty"`
}

// BlockOpen is the answer to opening a block as the writer.
type BlockOpen struct {
	BlockLease
	// Manifest is the current manifest; nil when the block is empty.
	Manifest *BlockManifest `json:"manifest,omitempty"`
	// ManifestURL is a signed GET URL for the manifest object.
	ManifestURL string `json:"manifest_url,omitempty"`
	// Objects are signed GET URLs for the packs the manifest refers to.
	Objects []BlockObject `json:"objects,omitempty"`
}

// BlockPackInfo describes one pack object a manifest refers to.
type BlockPackInfo struct {
	Key       string `json:"key"`
	Size      int64  `json:"size"`
	LiveBytes int64  `json:"live_bytes"`
}

// BlockStagedInfo describes one object a writer staged for upload.
type BlockStagedInfo struct {
	Key  string `json:"key"`
	Size int64  `json:"size"`
}

// BlockIntegrity says whether a block's published head is complete: the
// head manifest and every pack it refers to are in the object store, and
// their sizes are what the manifest says. A block with no published head
// has nothing to read and is complete.
type BlockIntegrity struct {
	OK      bool   `json:"ok"`
	Problem string `json:"problem,omitempty"`
}

// BlockInspect is the read-only metadata view of one block.
type BlockInspect struct {
	Block          Block             `json:"block"`
	Head           string            `json:"head,omitempty"`
	HeadSize       int64             `json:"head_size,omitempty"`
	Manifest       *BlockManifest    `json:"manifest,omitempty"`
	Packs          []BlockPackInfo   `json:"packs"`
	ZeroExtents    int               `json:"zero_extents"`
	Integrity      BlockIntegrity    `json:"integrity"`
	Writer         string            `json:"writer,omitempty"`
	Ticket         string            `json:"ticket,omitempty"`
	LeaseExpiresAt string            `json:"lease_expires_at,omitempty"`
	Staged         []BlockStagedInfo `json:"staged"`
	LeaseEpoch     int64             `json:"lease_epoch,omitempty"`
	FailedWriter   string            `json:"failed_writer,omitempty"`
	FailedAt       string            `json:"failed_at,omitempty"`
	FailedReason   string            `json:"failed_reason,omitempty"`
	Readers        int               `json:"readers"`
}

// BlockSnapshot is a read-only view of a block's published head with
// signed read URLs for its packs. It takes no writer lease.
type BlockSnapshot struct {
	Block       Block          `json:"block"`
	Head        string         `json:"head,omitempty"`
	Manifest    *BlockManifest `json:"manifest,omitempty"`
	ManifestURL string         `json:"manifest_url,omitempty"`
	Objects     []BlockObject  `json:"objects,omitempty"`
	// ReaderID names a pin that keeps this head and its packs alive.
	ReaderID string `json:"reader_id,omitempty"`
}

// BlockRecoverRequest asks the platform to release a writer lease.
type BlockRecoverRequest struct {
	Force bool `json:"force"`
}

// BlockRecover is the answer to recovering a block's writer lease.
type BlockRecover struct {
	Block          Block  `json:"block"`
	Recovered      bool   `json:"recovered"`
	ReleasedWriter string `json:"released_writer,omitempty"`
	DroppedStaged  int    `json:"dropped_staged"`
}

// BlockStageRequest records the objects a writer is about to upload.
type BlockStageRequest struct {
	Writer  string        `json:"writer"`
	Ticket  string        `json:"ticket"`
	Epoch   int64         `json:"lease_epoch,omitempty"`
	Objects []BlockObject `json:"objects"`
}

// BlockUpload is one signed upload URL or multipart upload target.
type BlockUpload struct {
	Key       string `json:"key"`
	URL       string `json:"url,omitempty"`
	Mode      string `json:"mode,omitempty"`
	UploadID  string `json:"upload_id,omitempty"`
	PartSize  int64  `json:"part_size,omitempty"`
	PartCount int64  `json:"part_count,omitempty"`
}

// BlockStage is the answer to staging objects.
type BlockStage struct {
	Uploads []BlockUpload `json:"uploads"`
}

// BlockPartRequest asks for presigned URLs for multipart parts.
type BlockPartRequest struct {
	Writer      string  `json:"writer"`
	Ticket      string  `json:"ticket"`
	Epoch       int64   `json:"lease_epoch,omitempty"`
	Key         string  `json:"key"`
	UploadID    string  `json:"upload_id"`
	PartNumbers []int32 `json:"part_numbers"`
}

// BlockPart is one signed multipart part URL.
type BlockPart struct {
	PartNumber int32  `json:"part_number"`
	URL        string `json:"url"`
}

// BlockParts is the answer to a part URL request.
type BlockParts struct {
	Parts []BlockPart `json:"parts"`
}

// BlockCompletedPart names one uploaded multipart part.
type BlockCompletedPart struct {
	PartNumber    int32  `json:"part_number"`
	ETag          string `json:"etag"`
	ChecksumCRC32 string `json:"checksum_crc32,omitempty"`
}

// BlockCompleteRequest asks the server to finish one multipart upload.
type BlockCompleteRequest struct {
	Writer   string               `json:"writer"`
	Ticket   string               `json:"ticket"`
	Epoch    int64                `json:"lease_epoch,omitempty"`
	Key      string               `json:"key"`
	UploadID string               `json:"upload_id"`
	Parts    []BlockCompletedPart `json:"parts"`
}

// BlockComplete is the answer to completing a multipart upload.
type BlockComplete struct {
	Key  string `json:"key"`
	Size int64  `json:"size"`
}

// BlockAbortUploadRequest asks the server to abort one multipart upload.
type BlockAbortUploadRequest struct {
	Writer   string `json:"writer"`
	Ticket   string `json:"ticket"`
	Epoch    int64  `json:"lease_epoch,omitempty"`
	Key      string `json:"key"`
	UploadID string `json:"upload_id"`
}

// BlockCommitRequest asks the platform to make a staged version the head.
type BlockCommitRequest struct {
	Writer       string `json:"writer"`
	Ticket       string `json:"ticket"`
	Epoch        int64  `json:"lease_epoch,omitempty"`
	ExpectedHead string `json:"expected_head"`
	ManifestKey  string `json:"manifest_key"`
	ManifestSize int64  `json:"manifest_size"`
}

// BlockWriterRequest names the writer and its ticket.
type BlockWriterRequest struct {
	Writer string `json:"writer"`
	Ticket string `json:"ticket"`
	Epoch  int64  `json:"lease_epoch,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// BlockHeartbeat is the answer to heartbeat.
type BlockHeartbeat struct {
	LeaseExpiresAt string `json:"lease_expires_at"`
}

// Block list.

func (c *Client) ListBlocks(ctx context.Context) ([]Block, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, pathListBlocks, nil, &raw); err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return []Block{}, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var blocks []Block
		if err := json.Unmarshal(raw, &blocks); err != nil {
			return nil, fmt.Errorf("decode block list: %w", err)
		}
		if blocks == nil {
			return []Block{}, nil
		}
		return blocks, nil
	}
	var env struct {
		Blocks []Block `json:"blocks"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode block list: %w", err)
	}
	if env.Blocks == nil {
		return []Block{}, nil
	}
	return env.Blocks, nil
}

func (c *Client) GetBlock(ctx context.Context, id string) (*Block, error) {
	var b Block
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf(pathBlock, url.PathEscape(id)), nil, &b); err != nil {
		return nil, err
	}
	return &b, nil
}

type BlockCreateRequest struct {
	Name string `json:"name"`
	Size string `json:"size,omitempty"`
	FS   string `json:"fs,omitempty"`
}

// BlockResizeRequest asks the platform to grow a block.
type BlockResizeRequest struct {
	Size string `json:"size"`
}

func (c *Client) CreateBlock(ctx context.Context, name, size, fs string) (*Block, error) {
	body, err := json.Marshal(BlockCreateRequest{Name: name, Size: size, FS: fs})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	var b Block
	if err := c.do(ctx, http.MethodPost, pathCreateBlock, body, &b); err != nil {
		return nil, err
	}
	return &b, nil
}

// ResizeBlock grows a block to size. The filesystem is grown to fill the new
// virtual size the next time the block is mounted or its box starts.
func (c *Client) ResizeBlock(ctx context.Context, id, size string) (*Block, error) {
	body, err := json.Marshal(BlockResizeRequest{Size: size})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	var b Block
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathBlockResize, url.PathEscape(id)), body, &b); err != nil {
		return nil, err
	}
	return &b, nil
}

func (c *Client) DeleteBlock(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf(pathBlock, url.PathEscape(id)), nil, nil)
}

func (c *Client) ForkBlock(ctx context.Context, parentID, name string) (*Block, error) {
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	var b Block
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathBlockFork, url.PathEscape(parentID)), body, &b); err != nil {
		return nil, err
	}
	return &b, nil
}

func (c *Client) SetBlockPublic(ctx context.Context, id string, public bool) (*Block, error) {
	body, err := json.Marshal(map[string]bool{"public": public})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	var b Block
	if err := c.do(ctx, http.MethodPatch, fmt.Sprintf(pathBlock, url.PathEscape(id)), body, &b); err != nil {
		return nil, err
	}
	return &b, nil
}

// Writer calls.

func (c *Client) ClaimBlock(ctx context.Context, id, writer string) (*BlockLease, error) {
	body, err := json.Marshal(map[string]string{"writer": writer})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	var lease BlockLease
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathBlockClaim, url.PathEscape(id)), body, &lease); err != nil {
		return nil, err
	}
	return &lease, nil
}

func (c *Client) HeartbeatBlock(ctx context.Context, id, writer, ticket string, epoch int64) (*BlockHeartbeat, error) {
	body, err := json.Marshal(BlockWriterRequest{Writer: writer, Ticket: ticket, Epoch: epoch})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	var hb BlockHeartbeat
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathBlockHeartbeat, url.PathEscape(id)), body, &hb); err != nil {
		return nil, err
	}
	return &hb, nil
}

func (c *Client) OpenBlock(ctx context.Context, id, writer, ticket string, epoch int64) (*BlockOpen, error) {
	body, err := json.Marshal(BlockWriterRequest{Writer: writer, Ticket: ticket, Epoch: epoch})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	var open BlockOpen
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathBlockOpen, url.PathEscape(id)), body, &open); err != nil {
		return nil, err
	}
	return &open, nil
}

func (c *Client) StageBlock(ctx context.Context, id, writer, ticket string, epoch int64, objects []BlockObject) (*BlockStage, error) {
	body, err := json.Marshal(BlockStageRequest{Writer: writer, Ticket: ticket, Epoch: epoch, Objects: objects})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	var stage BlockStage
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathBlockStage, url.PathEscape(id)), body, &stage); err != nil {
		return nil, err
	}
	return &stage, nil
}

func (c *Client) CommitBlock(ctx context.Context, id string, req BlockCommitRequest) (*BlockLease, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	var lease BlockLease
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathBlockCommit, url.PathEscape(id)), body, &lease); err != nil {
		return nil, err
	}
	return &lease, nil
}

func (c *Client) ReleaseBlock(ctx context.Context, id, writer, ticket string, epoch int64) error {
	body, err := json.Marshal(BlockWriterRequest{Writer: writer, Ticket: ticket, Epoch: epoch})
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}
	return c.do(ctx, http.MethodPost, fmt.Sprintf(pathBlockRelease, url.PathEscape(id)), body, nil)
}

func (c *Client) FailBlock(ctx context.Context, id, writer, ticket string, epoch int64, reason string) error {
	body, err := json.Marshal(BlockWriterRequest{Writer: writer, Ticket: ticket, Epoch: epoch, Reason: reason})
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}
	return c.do(ctx, http.MethodPost, fmt.Sprintf(pathBlockFail, url.PathEscape(id)), body, nil)
}

// InspectBlock returns the metadata view of a block without touching it.
func (c *Client) InspectBlock(ctx context.Context, id string) (*BlockInspect, error) {
	var out BlockInspect
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf(pathBlockInspect, url.PathEscape(id)), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SnapshotBlock returns the current published head and signed read URLs
// without claiming a writer lease.
func (c *Client) SnapshotBlock(ctx context.Context, id string) (*BlockSnapshot, error) {
	var out BlockSnapshot
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf(pathBlockSnapshot, url.PathEscape(id)), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RecoverBlock releases a stale writer lease, or any lease when force is set.
func (c *Client) RecoverBlock(ctx context.Context, id string, force bool) (*BlockRecover, error) {
	body, err := json.Marshal(BlockRecoverRequest{Force: force})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	var out BlockRecover
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathBlockRecover, url.PathEscape(id)), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateReader pins the block's current published head for reading.
func (c *Client) CreateReader(ctx context.Context, id string) (*BlockSnapshot, error) {
	var out BlockSnapshot
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathBlockReaders, url.PathEscape(id)), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RefreshReader extends a reader pin and re-signs its read URLs.
func (c *Client) RefreshReader(ctx context.Context, id, readerID string) (*BlockSnapshot, error) {
	var out BlockSnapshot
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathBlockReader, url.PathEscape(id), url.PathEscape(readerID)), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReleaseReader drops a reader pin.
func (c *Client) ReleaseReader(ctx context.Context, id, readerID string) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf(pathBlockReader, url.PathEscape(id), url.PathEscape(readerID)), nil, nil)
}

// BlockPartURLs returns presigned URLs for multipart parts.
func (c *Client) BlockPartURLs(ctx context.Context, id, writer, ticket string, epoch int64, key, uploadID string, parts []int32) (*BlockParts, error) {
	body, err := json.Marshal(BlockPartRequest{Writer: writer, Ticket: ticket, Epoch: epoch, Key: key, UploadID: uploadID, PartNumbers: parts})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	var out BlockParts
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathBlockParts, url.PathEscape(id)), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CompleteBlockUpload completes one multipart upload.
func (c *Client) CompleteBlockUpload(ctx context.Context, id, writer, ticket string, epoch int64, key, uploadID string, parts []BlockCompletedPart) (*BlockComplete, error) {
	body, err := json.Marshal(BlockCompleteRequest{Writer: writer, Ticket: ticket, Epoch: epoch, Key: key, UploadID: uploadID, Parts: parts})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	var out BlockComplete
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathBlockComplete, url.PathEscape(id)), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AbortBlockUpload aborts one multipart upload.
func (c *Client) AbortBlockUpload(ctx context.Context, id, writer, ticket string, epoch int64, key, uploadID string) error {
	body, err := json.Marshal(BlockAbortUploadRequest{Writer: writer, Ticket: ticket, Epoch: epoch, Key: key, UploadID: uploadID})
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}
	return c.do(ctx, http.MethodPost, fmt.Sprintf(pathBlockAbort, url.PathEscape(id)), body, nil)
}

// SortBlocks orders a list deterministically.
func SortBlocks(blocks []Block) {
	sort.SliceStable(blocks, func(i, j int) bool {
		if blocks[i].Name != blocks[j].Name {
			return blocks[i].Name < blocks[j].Name
		}
		return blocks[i].ID < blocks[j].ID
	})
}
