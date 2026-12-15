package blockstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/sign"
	"gitea.com/tnthub/tnt/internal/store"
)

func TestCommitRejectsManifestsOverCountAndByteBounds(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	st := store.NewStore(path)
	key, err := sign.Generate()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	p, err := st.CreateProject(ctx, "main", key.PublicKeyBase64(), "")
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	bs, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer bs.Close()
	const size = int64(1 << 20)
	b, err := bs.Create(ctx, p.ID, "data", size, api.BlockFSExt4)
	if err != nil {
		t.Fatalf("create block: %v", err)
	}
	lease, err := bs.Claim(ctx, p.ID, b.ID, "client_test")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	packKey := "blocks/" + lease.Ticket + "/p1.pack"
	packData := make([]byte, 3*api.BlockExtentSize)
	for i := range packData {
		packData[i] = byte(i)
	}
	packSHA := sha256.Sum256(packData)
	extents := []api.BlockExtent{
		{Start: 0, Length: api.BlockExtentSize, Pack: packKey, Offset: 0},
		{Start: api.BlockExtentSize, Length: api.BlockExtentSize, Pack: packKey, Offset: api.BlockExtentSize},
		{Start: 2 * api.BlockExtentSize, Length: api.BlockExtentSize, Pack: packKey, Offset: 2 * api.BlockExtentSize},
	}
	manifest := api.BlockManifest{Size: size, FS: api.BlockFSExt4, Extents: extents}
	raw, err := json.Marshal(&manifest)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	manifestKey := "blocks/" + lease.Ticket + "/m1.manifest"
	manifestSHA := sha256.Sum256(raw)
	objs := []api.BlockObject{
		{Key: packKey, Size: int64(len(packData)), SHA256: hex.EncodeToString(packSHA[:])},
		{Key: manifestKey, Size: int64(len(raw)), SHA256: hex.EncodeToString(manifestSHA[:])},
	}
	if _, err := bs.Stage(ctx, b.ID, lease.Writer, lease.Ticket, objs); err != nil {
		t.Fatalf("stage: %v", err)
	}
	staged, _ := bs.Staged(ctx, b.ID, lease.Ticket)

	oldExtents, oldBytes := maxManifestExtents, maxManifestBytes
	defer func() {
		maxManifestExtents, maxManifestBytes = oldExtents, oldBytes
	}()
	maxManifestExtents, maxManifestBytes = 2, oldBytes
	_, err = bs.Commit(ctx, b.ID, lease.Writer, lease.Ticket, "", manifestKey,
		int64(len(raw)), hex.EncodeToString(manifestSHA[:]), raw, staged)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("over-count commit err = %v, want too large", err)
	}

	maxManifestExtents, maxManifestBytes = oldExtents, len(raw)-1
	_, err = bs.Commit(ctx, b.ID, lease.Writer, lease.Ticket, "", manifestKey,
		int64(len(raw)), hex.EncodeToString(manifestSHA[:]), raw, staged)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("over-byte commit err = %v, want too large", err)
	}

	maxManifestExtents, maxManifestBytes = oldExtents, oldBytes
	if _, err := bs.Commit(ctx, b.ID, lease.Writer, lease.Ticket, "", manifestKey,
		int64(len(raw)), hex.EncodeToString(manifestSHA[:]), raw, staged); err != nil {
		t.Fatalf("valid manifest commit: %v", err)
	}
}
