// Package blockstore keeps block metadata.
//
// The metadata lives in the platform's SQLite database for now, behind
// the Metadata interface, so the layer can move to TiDB later without
// touching the handlers or the writer.
package blockstore

import (
	"context"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
)

// Block is one block's stored metadata.
type Block struct {
	ID              string
	Name            string
	ProjectID       string
	SizeBytes       int64
	FS              string
	Public          bool
	ParentID        string
	BoxID           string
	BoxName         string
	State           string
	LineageID       string
	HeadManifestKey string
	WriterID        string
	Ticket          string
	LeaseExpiresAt  string
	LeaseEpoch      int64
	FailedWriterID  string
	FailedTicket    string
	FailedAt        string
	FailedReason    string
	CreatedAt       string
}

// StagedObject is an object a writer staged for upload.
type StagedObject struct {
	Key          string
	Size         int64
	SHA256       string
	Kind         string
	Mode         string
	UploadID     string
	PartSize     int64
	OwnerBlockID string
}

// Opened is what the writer receives when it opens a block.
type Opened struct {
	Lease    api.BlockLease
	Manifest *api.BlockManifest
	Raw      []byte
	Size     int64
	SHA256   string
	Objects  []api.BlockObject
}

// Snapshot is the published head of a block, without a writer lease.
type Snapshot struct {
	Block    Block
	Head     string
	Manifest *api.BlockManifest
	Size     int64
	SHA256   string
	Objects  []api.BlockObject
}

// Inspect is the metadata summary of one block.
type Inspect struct {
	Block        Block
	Manifest     *api.BlockManifest
	Size         int64
	SHA256       string
	Packs        []api.BlockPackInfo
	ZeroExtents  int
	Staged       []api.BlockStagedInfo
	OldManifests int
	Readers      int
}

// Reader is a read-only pin on a published head.
type Reader struct {
	ID              string
	BlockID         string
	ProjectID       string
	HeadManifestKey string
	CreatedAt       string
	ExpiresAt       string
	Manifest        *api.BlockManifest
	Size            int64
	SHA256          string
	Objects         []api.BlockObject
}

// RecoverResult says what recovering a writer lease did.
type RecoverResult struct {
	Block          Block
	Recovered      bool
	ReleasedWriter string
	DroppedStaged  int
}

// GlobalRecoverResult says what a store-wide recovery changed.
type GlobalRecoverResult struct {
	FailedWriters  int
	ClearedReaders int
	DroppedStaged  int
	Multipart      []MultipartUpload
}

// GCObject is one unreferenced object tracked by the persistent GC.
type GCObject struct {
	Key                 string
	FirstUnreferencedAt string
	LastCheckedAt       string
	Status              string
	DeletedAt           string
}

// Retirement is the deletion record and completion proof of one block.
type Retirement struct {
	ID          string
	BlockID     string
	BlockName   string
	ProjectID   string
	DeletedAt   string
	Status      string
	CompletedAt string
	Objects     []string
}

// StoreState is the store-wide recovery epoch and fence.
type StoreState struct {
	Epoch    string
	Fenced   bool
	FencedAt string
}

// MultipartUpload is one in-flight S3 multipart upload recorded for a
// staged object.
type MultipartUpload struct {
	BlockID  string
	Ticket   string
	Key      string
	UploadID string
	PartSize int64
}

// Metadata is the narrow block-metadata contract.
type Metadata interface {
	ListVisible(ctx context.Context, projectID string) ([]Block, error)
	Get(ctx context.Context, id string) (Block, error)
	Create(ctx context.Context, projectID, name string, sizeBytes int64, fs string) (Block, error)
	Delete(ctx context.Context, projectID string, system bool, id string) error
	SetPublic(ctx context.Context, projectID string, system bool, id string, public bool) (Block, error)
	Fork(ctx context.Context, projectID, parentID, name string) (Block, error)
	PublicByName(ctx context.Context, name string) ([]Block, error)
	Bind(ctx context.Context, blockID, boxID string) (Block, error)
	UnbindBox(ctx context.Context, boxID string) error
	BlockForBox(ctx context.Context, boxID string) (Block, bool, error)
	Claim(ctx context.Context, projectID string, id, writer string) (api.BlockLease, error)
	ClaimForBox(ctx context.Context, boxID, writer string) (Block, string, error)
	ReleaseBox(ctx context.Context, boxID string) error
	Open(ctx context.Context, id, writer, ticket string) (Opened, error)
	Heartbeat(ctx context.Context, id, writer, ticket string) (api.BlockHeartbeat, error)
	Stage(ctx context.Context, id, writer, ticket string, objects []api.BlockObject) ([]StagedObject, error)
	Staged(ctx context.Context, id, ticket string) ([]StagedObject, error)
	SetStagedMultipart(ctx context.Context, id, ticket, key, uploadID string, partSize int64) error
	MultipartUploads(ctx context.Context) ([]MultipartUpload, error)
	Commit(ctx context.Context, id, writer, ticket, expectedHead string, manifestKey string, manifestSize int64, manifestSHA string, manifestJSON []byte, objects []StagedObject) (api.BlockLease, error)
	Release(ctx context.Context, id, writer, ticket string) error
	Fail(ctx context.Context, id, writer, ticket, reason string) error
	OpenReader(ctx context.Context, blockID, projectID string, ttl time.Duration) (Reader, error)
	Reader(ctx context.Context, blockID, readerID string) (Reader, error)
	RefreshReader(ctx context.Context, blockID, readerID string, ttl time.Duration) (Reader, error)
	ReleaseReader(ctx context.Context, blockID, readerID string) error
	SweepExpiredReaders(ctx context.Context, now time.Time) (int, error)
	Recover(ctx context.Context, id string, force bool) (RecoverResult, error)
	Snapshot(ctx context.Context, id string) (Snapshot, error)
	Inspect(ctx context.Context, id string) (Inspect, error)
	SweepExpired(ctx context.Context, now time.Time) (int, error)
	LiveObjectKeys(ctx context.Context) (map[string]bool, error)
	AllBlocks(ctx context.Context) ([]Block, error)
	PruneManifests(ctx context.Context) (int64, error)

	RecordGCScan(ctx context.Context, present, live map[string]bool, now time.Time) error
	ClaimGCDue(ctx context.Context, cutoff, now time.Time, limit int) ([]GCObject, error)
	FinishGCDelete(ctx context.Context, key string, success bool, now time.Time) error
	RefreshRetirements(ctx context.Context, live map[string]bool, now time.Time) (int, error)
	ListGCObjects(ctx context.Context) ([]GCObject, error)
	ListRetirements(ctx context.Context) ([]Retirement, error)

	EnsureStoreState(ctx context.Context) (StoreState, error)
	StoreState(ctx context.Context) (StoreState, error)
	SetStoreFence(ctx context.Context, epoch string, fenced bool, fencedAt string) error
	GetMeta(ctx context.Context, name string) (string, error)
	SetMeta(ctx context.Context, name, value string) error
	RecoverStoreState(ctx context.Context, epoch string, now time.Time) (GlobalRecoverResult, error)
}
