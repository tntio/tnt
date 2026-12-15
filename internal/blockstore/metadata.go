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
	Key    string
	Size   int64
	SHA256 string
	Kind   string
}

// Open is what the writer receives when it opens a block.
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
	Commit(ctx context.Context, id, writer, ticket, expectedHead string, manifestKey string, manifestSize int64, manifestSHA string, manifestJSON []byte, objects []StagedObject) (api.BlockLease, error)
	Release(ctx context.Context, id, writer, ticket string) error
	Fail(ctx context.Context, id, writer, ticket, reason string) error
	OpenReader(ctx context.Context, blockID string, ttl time.Duration) (Reader, error)
	RefreshReader(ctx context.Context, blockID, readerID string, ttl time.Duration) (Reader, error)
	ReleaseReader(ctx context.Context, blockID, readerID string) error
	SweepExpiredReaders(ctx context.Context, now time.Time) (int, error)
	Recover(ctx context.Context, id string, force bool) (RecoverResult, error)
	Snapshot(ctx context.Context, id string) (Snapshot, error)
	Inspect(ctx context.Context, id string) (Inspect, error)
	SweepExpired(ctx context.Context, now time.Time) (int, error)
	LiveObjectKeys(ctx context.Context) (map[string]bool, error)
	AllBlocks(ctx context.Context) ([]Block, error)
}
