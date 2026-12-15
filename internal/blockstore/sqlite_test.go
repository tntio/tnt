package blockstore_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockstore"
	"gitea.com/tnthub/tnt/internal/sign"
	"gitea.com/tnthub/tnt/internal/store"
)

func sum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

func openTestStore(t *testing.T) (*blockstore.SQLite, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	st := store.NewStore(path)
	key, err := sign.Generate()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	p, err := st.CreateProject(context.Background(), "main", key.PublicKeyBase64(), "")
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	bs, err := blockstore.Open(path)
	if err != nil {
		t.Fatalf("open blockstore: %v", err)
	}
	t.Cleanup(func() { bs.Close() })
	return bs, p.ID
}

func stageVersion(t *testing.T, bs *blockstore.SQLite, blockID, writer, ticket, tag string, size int64, extents []api.BlockExtent, packs map[string][]byte) (string, []byte, string) {
	t.Helper()
	ctx := context.Background()
	objs := []api.BlockObject{}
	for key, data := range packs {
		objs = append(objs, api.BlockObject{Key: key, Size: int64(len(data)), SHA256: sum(data)})
	}
	m := api.BlockManifest{Size: size, FS: api.BlockFSExt4, Extents: extents}
	raw, err := json.Marshal(&m)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	manifestKey := "blocks/" + ticket + "/" + tag + ".manifest"
	objs = append(objs, api.BlockObject{Key: manifestKey, Size: int64(len(raw)), SHA256: sum(raw)})
	if _, err := bs.Stage(ctx, blockID, writer, ticket, objs); err != nil {
		t.Fatalf("stage %s: %v", tag, err)
	}
	return manifestKey, raw, sum(raw)
}

func TestStageAndCommitExtendsPublishedHead(t *testing.T) {
	ctx := context.Background()
	bs, projectID := openTestStore(t)
	const size = int64(1 << 20)
	b, err := bs.Create(ctx, projectID, "data", size, api.BlockFSExt4)
	if err != nil {
		t.Fatalf("create block: %v", err)
	}
	lease, err := bs.Claim(ctx, projectID, b.ID, "client_test")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	writer, ticket := lease.Writer, lease.Ticket
	p1key := "blocks/" + ticket + "/p1.pack"
	p1data := make([]byte, api.BlockExtentSize)
	p1data[0] = 0xAA
	ext1 := []api.BlockExtent{{Start: 0, Length: api.BlockExtentSize, Pack: p1key, Offset: 0, SHA256: sum(p1data)}}
	m1, raw1, sha1 := stageVersion(t, bs, b.ID, writer, ticket, "m1", size, ext1, map[string][]byte{p1key: p1data})

	// A heartbeat and a repeated stage call must not throw away the
	// objects staged by the same, still-live ticket.
	if _, err := bs.Stage(ctx, b.ID, writer, ticket, []api.BlockObject{
		{Key: "blocks/" + ticket + "/extra.pack", Size: 1, SHA256: sum([]byte{1})},
	}); err != nil {
		t.Fatalf("stage extra: %v", err)
	}
	if _, err := bs.Heartbeat(ctx, b.ID, writer, ticket); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	staged, err := bs.Staged(ctx, b.ID, ticket)
	if err != nil {
		t.Fatalf("staged: %v", err)
	}
	if len(staged) != 3 {
		t.Fatalf("staged objects = %d, want 3 (unexpired ticket must keep its staged objects)", len(staged))
	}

	stagedNow, err := bs.Staged(ctx, b.ID, ticket)
	if err != nil {
		t.Fatalf("staged: %v", err)
	}
	lease2, err := bs.Commit(ctx, b.ID, writer, ticket, "", m1, int64(len(raw1)), sha1, raw1, stagedNow)
	if err != nil {
		t.Fatalf("first commit: %v", err)
	}
	if lease2.Head != m1 {
		t.Fatalf("head = %q, want %q", lease2.Head, m1)
	}
	opened, err := bs.Open(ctx, b.ID, writer, ticket)
	if err != nil {
		t.Fatalf("open first head: %v", err)
	}
	if opened.Manifest == nil || len(opened.Objects) != 1 || opened.Objects[0].Key != p1key {
		t.Fatalf("first head objects = %+v, want just %s", opened.Objects, p1key)
	}

	// A new writer (a fresh lease with a new ticket) extends the head and
	// refers to both the old published pack — which keeps its old
	// ticket's key — and a newly staged pack under the new ticket.
	if err := bs.Release(ctx, b.ID, writer, ticket); err != nil {
		t.Fatalf("release: %v", err)
	}
	lease2b, err := bs.Claim(ctx, projectID, b.ID, "client_next")
	if err != nil {
		t.Fatalf("claim next: %v", err)
	}
	writer, ticket = lease2b.Writer, lease2b.Ticket
	p2key := "blocks/" + ticket + "/p2.pack"
	p2data := make([]byte, api.BlockExtentSize)
	p2data[0] = 0xBB
	ext2 := []api.BlockExtent{
		{Start: 0, Length: api.BlockExtentSize, Pack: p1key, Offset: 0, SHA256: sum(p1data)},
		{Start: api.BlockExtentSize, Length: api.BlockExtentSize, Pack: p2key, Offset: 0, SHA256: sum(p2data)},
	}
	m2, raw2, sha2 := stageVersion(t, bs, b.ID, writer, ticket, "m2", size, ext2, map[string][]byte{p2key: p2data})
	staged2, err := bs.Staged(ctx, b.ID, ticket)
	if err != nil {
		t.Fatalf("staged2: %v", err)
	}
	lease3, err := bs.Commit(ctx, b.ID, writer, ticket, m1, m2, int64(len(raw2)), sha2, raw2, staged2)
	if err != nil {
		t.Fatalf("second commit referring to a published pack: %v", err)
	}
	if lease3.Head != m2 {
		t.Fatalf("head = %q, want %q", lease3.Head, m2)
	}
	opened, err = bs.Open(ctx, b.ID, writer, ticket)
	if err != nil {
		t.Fatalf("open second head: %v", err)
	}
	if len(opened.Objects) != 2 {
		t.Fatalf("second head objects = %+v, want both packs", opened.Objects)
	}
	live, err := bs.LiveObjectKeys(ctx)
	if err != nil {
		t.Fatalf("live keys: %v", err)
	}
	for _, key := range []string{p1key, p2key, m2} {
		if !live[key] {
			t.Fatalf("live keys miss %s: %v", key, live)
		}
	}
}

func TestExpiredLeaseReleasesWriterAndStagedObjects(t *testing.T) {
	ctx := context.Background()
	bs, projectID := openTestStore(t)
	b, err := bs.Create(ctx, projectID, "data", 1<<20, api.BlockFSExt4)
	if err != nil {
		t.Fatalf("create block: %v", err)
	}
	lease, err := bs.Claim(ctx, projectID, b.ID, "client_test")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	key := "blocks/" + lease.Ticket + "/staged.pack"
	if _, err := bs.Stage(ctx, b.ID, lease.Writer, lease.Ticket, []api.BlockObject{
		{Key: key, Size: 4, SHA256: sum([]byte("data"))},
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	expired, err := bs.SweepExpired(ctx, time.Now().Add(2*blockstore.LeaseTTL))
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if expired != 1 {
		t.Fatalf("expired = %d, want 1", expired)
	}
	got, err := bs.Get(ctx, b.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.State != api.BlockStateDetached || got.WriterID != "" || got.Ticket != "" {
		t.Fatalf("block after sweep = %+v, want detached with no writer", got)
	}
	staged, err := bs.Staged(ctx, b.ID, lease.Ticket)
	if err != nil {
		t.Fatalf("staged: %v", err)
	}
	if len(staged) != 0 {
		t.Fatalf("staged after sweep = %+v, want none", staged)
	}
}

func TestCommitRetryAfterLostReplyIsIdempotent(t *testing.T) {
	ctx := context.Background()
	bs, projectID := openTestStore(t)
	const size = int64(1 << 20)
	b, err := bs.Create(ctx, projectID, "data", size, api.BlockFSExt4)
	if err != nil {
		t.Fatalf("create block: %v", err)
	}
	lease, err := bs.Claim(ctx, projectID, b.ID, "client_test")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	writer, ticket := lease.Writer, lease.Ticket
	packKey := "blocks/" + ticket + "/p1.pack"
	packData := make([]byte, api.BlockExtentSize)
	packData[0] = 0x42
	extents := []api.BlockExtent{{Start: 0, Length: api.BlockExtentSize, Pack: packKey, Offset: 0, SHA256: sum(packData)}}
	manifestKey, raw, sha := stageVersion(t, bs, b.ID, writer, ticket, "m1", size, extents, map[string][]byte{packKey: packData})
	staged, err := bs.Staged(ctx, b.ID, ticket)
	if err != nil {
		t.Fatalf("staged: %v", err)
	}
	first, err := bs.Commit(ctx, b.ID, writer, ticket, "", manifestKey, int64(len(raw)), sha, raw, staged)
	if err != nil {
		t.Fatalf("first commit: %v", err)
	}
	// The client lost the first reply and retries the exact same request.
	retry, err := bs.Commit(ctx, b.ID, writer, ticket, "", manifestKey, int64(len(raw)), sha, raw, staged)
	if err != nil {
		t.Fatalf("retried commit: %v", err)
	}
	if retry.Head != first.Head || retry.Head != manifestKey {
		t.Fatalf("retry head = %q, want %q", retry.Head, manifestKey)
	}
	// A different manifest under the stale expected head must still conflict.
	otherKey, otherRaw, otherSHA := stageVersion(t, bs, b.ID, writer, ticket, "m2", size, extents, map[string][]byte{packKey: packData})
	if _, err := bs.Commit(ctx, b.ID, writer, ticket, "", otherKey, int64(len(otherRaw)), otherSHA, otherRaw, nil); err == nil {
		t.Fatal("stale-head commit of a different manifest succeeded")
	}
}

func TestPruneManifestsDropsOldHeads(t *testing.T) {
	ctx := context.Background()
	bs, projectID := openTestStore(t)
	const size = int64(1 << 20)
	b, err := bs.Create(ctx, projectID, "data", size, api.BlockFSExt4)
	if err != nil {
		t.Fatalf("create block: %v", err)
	}
	lease, err := bs.Claim(ctx, projectID, b.ID, "client_test")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	writer, ticket := lease.Writer, lease.Ticket
	packKey := "blocks/" + ticket + "/p1.pack"
	packData := make([]byte, api.BlockExtentSize)
	extents := []api.BlockExtent{{Start: 0, Length: api.BlockExtentSize, Pack: packKey, Offset: 0, SHA256: sum(packData)}}
	m1, raw1, sha1 := stageVersion(t, bs, b.ID, writer, ticket, "m1", size, extents, map[string][]byte{packKey: packData})
	staged, _ := bs.Staged(ctx, b.ID, ticket)
	if _, err := bs.Commit(ctx, b.ID, writer, ticket, "", m1, int64(len(raw1)), sha1, raw1, staged); err != nil {
		t.Fatalf("commit m1: %v", err)
	}
	m2, raw2, sha2 := stageVersion(t, bs, b.ID, writer, ticket, "m2", size, extents, map[string][]byte{packKey: packData})
	staged, _ = bs.Staged(ctx, b.ID, ticket)
	if _, err := bs.Commit(ctx, b.ID, writer, ticket, m1, m2, int64(len(raw2)), sha2, raw2, staged); err != nil {
		t.Fatalf("commit m2: %v", err)
	}
	if n, err := bs.PruneManifests(ctx); err != nil || n != 1 {
		t.Fatalf("PruneManifests = %d, %v; want 1", n, err)
	}
	var rows int
	if err := bs.DB().QueryRow(`SELECT COUNT(*) FROM block_manifests WHERE key = ?`, m1).Scan(&rows); err != nil {
		t.Fatalf("count old manifest: %v", err)
	}
	if rows != 0 {
		t.Fatalf("old manifest still present")
	}
	if err := bs.DB().QueryRow(`SELECT COUNT(*) FROM block_manifest_objects WHERE manifest_key = ?`, m1).Scan(&rows); err != nil {
		t.Fatalf("count old manifest objects: %v", err)
	}
	if rows != 0 {
		t.Fatalf("old manifest object rows still present")
	}
}

func TestRecoverReleasesLeaseAndDropsStagedObjects(t *testing.T) {
	ctx := context.Background()
	bs, projectID := openTestStore(t)
	const size = int64(1 << 20)
	b, err := bs.Create(ctx, projectID, "data", size, api.BlockFSExt4)
	if err != nil {
		t.Fatalf("create block: %v", err)
	}
	lease, err := bs.Claim(ctx, projectID, b.ID, "client_test")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	writer, ticket := lease.Writer, lease.Ticket
	if _, err := bs.Stage(ctx, b.ID, writer, ticket, []api.BlockObject{
		{Key: "blocks/" + ticket + "/p1.pack", Size: 4096, SHA256: sum(make([]byte, 4096))},
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if _, err := bs.Recover(ctx, b.ID, false); err == nil {
		t.Fatal("recover without force released an unexpired lease")
	}
	res, err := bs.Recover(ctx, b.ID, true)
	if err != nil {
		t.Fatalf("force recover: %v", err)
	}
	if !res.Recovered || res.ReleasedWriter != writer || res.DroppedStaged != 1 {
		t.Fatalf("recover result = %+v", res)
	}
	got, err := bs.Get(ctx, b.ID)
	if err != nil {
		t.Fatalf("get block: %v", err)
	}
	if got.State != api.BlockStateDetached || got.WriterID != "" || got.Ticket != "" || got.LeaseExpiresAt != "" {
		t.Fatalf("block after recover = %+v", got)
	}
	staged, err := bs.Staged(ctx, b.ID, ticket)
	if err != nil {
		t.Fatalf("staged: %v", err)
	}
	if len(staged) != 0 {
		t.Fatalf("staged objects remain after recover: %+v", staged)
	}

	// An expired lease is released without --force.
	lease2, err := bs.Claim(ctx, projectID, b.ID, "client_test2")
	if err != nil {
		t.Fatalf("claim again: %v", err)
	}
	if _, err := bs.DB().Exec(`UPDATE blocks SET lease_expires_at = ? WHERE id = ?`,
		time.Now().UTC().Add(-time.Minute).Format(time.RFC3339), b.ID); err != nil {
		t.Fatalf("expire lease: %v", err)
	}
	res2, err := bs.Recover(ctx, b.ID, false)
	if err != nil {
		t.Fatalf("recover expired lease: %v", err)
	}
	if !res2.Recovered || res2.ReleasedWriter != lease2.Writer {
		t.Fatalf("recover expired result = %+v", res2)
	}
	res3, err := bs.Recover(ctx, b.ID, false)
	if err != nil || res3.Recovered {
		t.Fatalf("recover idle block = %+v, %v; want not recovered", res3, err)
	}
}

func TestSnapshotAndInspectShowHeadWithoutChangingBlock(t *testing.T) {
	ctx := context.Background()
	bs, projectID := openTestStore(t)
	const size = int64(1 << 20)
	b, err := bs.Create(ctx, projectID, "data", size, api.BlockFSExt4)
	if err != nil {
		t.Fatalf("create block: %v", err)
	}
	lease, err := bs.Claim(ctx, projectID, b.ID, "client_test")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	writer, ticket := lease.Writer, lease.Ticket
	packKey := "blocks/" + ticket + "/p1.pack"
	packData := make([]byte, api.BlockExtentSize)
	packData[0] = 0x42
	extents := []api.BlockExtent{
		{Start: 0, Length: api.BlockExtentSize, Pack: packKey, Offset: 0, SHA256: sum(packData)},
		{Start: api.BlockExtentSize, Length: api.BlockExtentSize, Zero: true},
	}
	m1, raw, sha := stageVersion(t, bs, b.ID, writer, ticket, "m1", size, extents, map[string][]byte{packKey: packData})
	staged, err := bs.Staged(ctx, b.ID, ticket)
	if err != nil {
		t.Fatalf("staged: %v", err)
	}
	if _, err := bs.Commit(ctx, b.ID, writer, ticket, "", m1, int64(len(raw)), sha, raw, staged); err != nil {
		t.Fatalf("commit: %v", err)
	}

	ins, err := bs.Inspect(ctx, b.ID)
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if ins.Manifest == nil || len(ins.Manifest.Extents) != 2 || ins.ZeroExtents != 1 {
		t.Fatalf("inspect manifest = %+v, zero = %d", ins.Manifest, ins.ZeroExtents)
	}
	if len(ins.Packs) != 1 || ins.Packs[0].Key != packKey || ins.Packs[0].Size != int64(len(packData)) || ins.Packs[0].LiveBytes != api.BlockExtentSize {
		t.Fatalf("inspect packs = %+v", ins.Packs)
	}
	if ins.Block.WriterID != writer || ins.Block.Ticket != ticket || len(ins.Staged) != 0 {
		t.Fatalf("inspect block = %+v staged=%+v", ins.Block, ins.Staged)
	}

	snap, err := bs.Snapshot(ctx, b.ID)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if snap.Head != m1 || snap.Manifest == nil || len(snap.Objects) != 1 || snap.Objects[0].Key != packKey {
		t.Fatalf("snapshot = head %q manifest=%+v objects=%+v", snap.Head, snap.Manifest, snap.Objects)
	}
	got, err := bs.Get(ctx, b.ID)
	if err != nil {
		t.Fatalf("get block: %v", err)
	}
	if got.WriterID != writer || got.Ticket != ticket || got.State != api.BlockStateAttached {
		t.Fatalf("snapshot changed the block: %+v", got)
	}
}
