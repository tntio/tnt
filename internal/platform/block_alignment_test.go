package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockstore"
)

type blockTestStore struct {
	mu        sync.Mutex
	data      map[string][]byte
	uploads   map[string]string
	aborted   []string
	completed int
	listCalls int
	deleted   []string
}

func newBlockTestStore() *blockTestStore {
	return &blockTestStore{data: map[string][]byte{}, uploads: map[string]string{}}
}

func (o *blockTestStore) PresignPut(key string, _ time.Duration) (string, error) {
	return "http://objects.test/put/" + key, nil
}
func (o *blockTestStore) PresignGet(key string, _ time.Duration) (string, error) {
	return "http://objects.test/get/" + key, nil
}
func (o *blockTestStore) PresignUploadPart(key, uploadID string, partNumber int32, _ time.Duration) (string, error) {
	return fmt.Sprintf("http://objects.test/part/%s/%s/%d", key, uploadID, partNumber), nil
}
func (o *blockTestStore) CreateMultipartUpload(_ context.Context, key string) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	id := fmt.Sprintf("upload-%d", len(o.uploads)+1+o.completed)
	o.uploads[id] = key
	return id, nil
}
func (o *blockTestStore) CompleteMultipartUpload(_ context.Context, key, uploadID string, parts []blockstore.UploadedPart) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.uploads[uploadID] != key || len(parts) == 0 {
		return fmt.Errorf("unknown multipart upload %s", uploadID)
	}
	delete(o.uploads, uploadID)
	o.completed++
	return nil
}
func (o *blockTestStore) AbortMultipartUpload(_ context.Context, key, uploadID string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.uploads, uploadID)
	o.aborted = append(o.aborted, key+":"+uploadID)
	return nil
}
func (o *blockTestStore) Head(_ context.Context, key string) (int64, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	data, ok := o.data[key]
	if !ok {
		return 0, fmt.Errorf("object store returned 404: NoSuchKey")
	}
	return int64(len(data)), nil
}
func (o *blockTestStore) Get(_ context.Context, key string) ([]byte, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	data, ok := o.data[key]
	if !ok {
		return nil, fmt.Errorf("object store returned 404: NoSuchKey")
	}
	return append([]byte(nil), data...), nil
}
func (o *blockTestStore) SHA256(_ context.Context, key string) (int64, string, error) {
	data, err := o.Get(context.Background(), key)
	if err != nil {
		return 0, "", err
	}
	sum := sha256.Sum256(data)
	return int64(len(data)), hex.EncodeToString(sum[:]), nil
}
func (o *blockTestStore) Put(_ context.Context, key string, data []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.data[key] = append([]byte(nil), data...)
	return nil
}
func (o *blockTestStore) Delete(_ context.Context, key string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.data, key)
	o.deleted = append(o.deleted, key)
	return nil
}
func (o *blockTestStore) List(_ context.Context, prefix string) ([]string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.listCalls++
	out := []string{}
	for key := range o.data {
		if strings.HasPrefix(key, prefix) {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out, nil
}

func jsonBody(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return string(raw)
}

func errorCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

func shaHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func createBlockAPI(t *testing.T, srv *Server, project, name string) string {
	t.Helper()
	code, out := do(t, srv, http.MethodPost, "/api/v1/blocks", project,
		jsonBody(t, api.BlockCreateRequest{Name: name, Size: "1M", FS: api.BlockFSExt4}))
	if code != http.StatusCreated {
		t.Fatalf("create block: status %d body %v", code, out)
	}
	id, _ := out["id"].(string)
	if id == "" {
		t.Fatalf("create block: no id in %v", out)
	}
	return id
}

type claimedTestBlock struct {
	writer string
	ticket string
	epoch  int64
}

func claimBlockAPI(t *testing.T, srv *Server, project, id, writer string) claimedTestBlock {
	t.Helper()
	code, out := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/claim", project,
		jsonBody(t, map[string]string{"writer": writer}))
	if code != http.StatusOK {
		t.Fatalf("claim block: status %d body %v", code, out)
	}
	ticket, _ := out["ticket"].(string)
	epoch, _ := out["lease_epoch"].(float64)
	if ticket == "" {
		t.Fatalf("claim block: no ticket in %v", out)
	}
	return claimedTestBlock{writer: writer, ticket: ticket, epoch: int64(epoch)}
}

func stageTestCheckpoint(t *testing.T, srv *Server, project, id string, claim claimedTestBlock) (packKey, manifestKey string, packData, manifestRaw []byte, manifestSHA string) {
	t.Helper()
	const blockSize = int64(1 << 20)
	packKey = "blocks/" + claim.ticket + "/p.pack"
	packData = make([]byte, api.BlockExtentSize)
	for i := range packData {
		packData[i] = byte(0x40 + i%17)
	}
	manifest := api.BlockManifest{
		Size: blockSize, FS: api.BlockFSExt4,
		Extents: []api.BlockExtent{{
			Start: 0, Length: api.BlockExtentSize, Pack: packKey, Offset: 0, SHA256: shaHex(packData),
		}},
	}
	var err error
	manifestRaw, err = json.Marshal(&manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	manifestSHA = shaHex(manifestRaw)
	manifestKey = "blocks/" + claim.ticket + "/m.manifest"
	code, out := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/stage", project,
		jsonBody(t, api.BlockStageRequest{
			Writer: claim.writer, Ticket: claim.ticket, Epoch: claim.epoch,
			Objects: []api.BlockObject{
				{Key: packKey, Size: int64(len(packData)), SHA256: shaHex(packData)},
				{Key: manifestKey, Size: int64(len(manifestRaw)), SHA256: manifestSHA},
			},
		}))
	if code != http.StatusOK {
		t.Fatalf("stage checkpoint: status %d body %v", code, out)
	}
	return packKey, manifestKey, packData, manifestRaw, manifestSHA
}

func commitTestCheckpoint(t *testing.T, srv *Server, project, id string, claim claimedTestBlock,
	packKey, manifestKey string, packData, manifestRaw []byte, manifestSHA string,
	objects *blockTestStore, expectedHead string) {
	t.Helper()
	if objects != nil {
		_ = objects.Put(context.Background(), packKey, packData)
		_ = objects.Put(context.Background(), manifestKey, manifestRaw)
	}
	code, out := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/commit", project,
		jsonBody(t, api.BlockCommitRequest{
			Writer: claim.writer, Ticket: claim.ticket, Epoch: claim.epoch,
			ExpectedHead: expectedHead, ManifestKey: manifestKey,
			ManifestSize: int64(len(manifestRaw)), ManifestSHA256: manifestSHA,
		}))
	if code != http.StatusOK {
		t.Fatalf("commit checkpoint: status %d body %v", code, out)
	}
}

func seedCommittedTestBlock(t *testing.T, srv *Server, projectID, name string, objects *blockTestStore) (blockID, packKey, manifestKey string) {
	t.Helper()
	ctx := context.Background()
	const size = int64(1 << 20)
	b, err := srv.blocks.Create(ctx, projectID, name, size, api.BlockFSExt4)
	if err != nil {
		t.Fatalf("create block: %v", err)
	}
	lease, err := srv.blocks.Claim(ctx, projectID, b.ID, "seed_writer")
	if err != nil {
		t.Fatalf("claim block: %v", err)
	}
	packKey = "blocks/" + lease.Ticket + "/p.pack"
	packData := make([]byte, api.BlockExtentSize)
	packData[0] = 0x33
	manifest := api.BlockManifest{
		Size: size, FS: api.BlockFSExt4,
		Extents: []api.BlockExtent{{Start: 0, Length: api.BlockExtentSize, Pack: packKey, Offset: 0, SHA256: shaHex(packData)}},
	}
	raw, _ := json.Marshal(&manifest)
	manifestKey = "blocks/" + lease.Ticket + "/m.manifest"
	objs := []api.BlockObject{
		{Key: packKey, Size: int64(len(packData)), SHA256: shaHex(packData)},
		{Key: manifestKey, Size: int64(len(raw)), SHA256: shaHex(raw)},
	}
	if _, err := srv.blocks.Stage(ctx, b.ID, lease.Writer, lease.Ticket, objs); err != nil {
		t.Fatalf("stage: %v", err)
	}
	staged, _ := srv.blocks.Staged(ctx, b.ID, lease.Ticket)
	if _, err := srv.blocks.Commit(ctx, b.ID, lease.Writer, lease.Ticket, "", manifestKey,
		int64(len(raw)), shaHex(raw), raw, staged); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if objects != nil {
		_ = objects.Put(ctx, packKey, packData)
		_ = objects.Put(ctx, manifestKey, raw)
	}
	return b.ID, packKey, manifestKey
}

func TestBlockMultipartStagePartsCompleteAndAbort(t *testing.T) {
	srv, _ := newTestServer(t)
	project := newProject(t, srv)
	objects := newBlockTestStore()
	srv.objects = objects

	oldThreshold, oldPart := blockMultipartThreshold, blockMultipartPartSize
	blockMultipartThreshold, blockMultipartPartSize = 1024, 2048
	defer func() { blockMultipartThreshold, blockMultipartPartSize = oldThreshold, oldPart }()

	id := createBlockAPI(t, srv, project, "data")
	claim := claimBlockAPI(t, srv, project, id, "w1")
	packKey, manifestKey, packData, manifestRaw, manifestSHA := stageTestCheckpoint(t, srv, project, id, claim)

	// Stage returned a multipart target for the pack and a single PUT for
	// the small manifest.
	code, stageOut := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/stage", project,
		jsonBody(t, api.BlockStageRequest{
			Writer: claim.writer, Ticket: claim.ticket, Epoch: claim.epoch,
			Objects: []api.BlockObject{
				{Key: packKey, Size: int64(len(packData)), SHA256: shaHex(packData)},
				{Key: manifestKey, Size: int64(len(manifestRaw)), SHA256: manifestSHA},
			},
		}))
	if code != http.StatusOK {
		t.Fatalf("stage: status %d body %v", code, stageOut)
	}
	uploads, _ := stageOut["uploads"].([]any)
	targets := map[string]map[string]any{}
	for _, raw := range uploads {
		u, _ := raw.(map[string]any)
		key, _ := u["key"].(string)
		targets[key] = u
	}
	packUpload := targets[packKey]
	if packUpload == nil || packUpload["mode"] != "multipart" {
		t.Fatalf("pack upload target = %v, want multipart", packUpload)
	}
	if uploadID, _ := packUpload["upload_id"].(string); uploadID == "" {
		t.Fatalf("multipart upload has no id: %v", packUpload)
	}
	if partSize, _ := packUpload["part_size"].(float64); partSize != 2048 {
		t.Fatalf("part size = %v, want 2048", packUpload["part_size"])
	}
	if count, _ := packUpload["part_count"].(float64); count != 2 {
		t.Fatalf("part count = %v, want 2", packUpload["part_count"])
	}
	uploadID, _ := packUpload["upload_id"].(string)
	if manifestUpload := targets[manifestKey]; manifestUpload == nil || manifestUpload["url"] == "" {
		t.Fatalf("manifest upload target = %v, want single URL", manifestUpload)
	}

	// Part URLs are returned in request order; invalid part numbers are
	// rejected before the request reaches the object store.
	code, partsOut := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/parts", project,
		jsonBody(t, api.BlockPartRequest{
			Writer: claim.writer, Ticket: claim.ticket, Epoch: claim.epoch,
			Key: packKey, UploadID: uploadID, PartNumbers: []int32{1, 2},
		}))
	if code != http.StatusOK {
		t.Fatalf("parts: status %d body %v", code, partsOut)
	}
	parts, _ := partsOut["parts"].([]any)
	if len(parts) != 2 {
		t.Fatalf("parts = %v, want 2", partsOut)
	}
	firstPart, _ := parts[0].(map[string]any)
	if url, _ := firstPart["url"].(string); !strings.Contains(url, "/part/") || !strings.Contains(url, "1") {
		t.Fatalf("part URL = %q", url)
	}
	code, badOut := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/parts", project,
		jsonBody(t, api.BlockPartRequest{
			Writer: claim.writer, Ticket: claim.ticket, Epoch: claim.epoch,
			Key: packKey, UploadID: uploadID, PartNumbers: []int32{3},
		}))
	if code != http.StatusBadRequest {
		t.Fatalf("out-of-range part: status %d body %v, want 400", code, badOut)
	}

	code, missingOut := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/complete", project,
		jsonBody(t, api.BlockCompleteRequest{
			Writer: claim.writer, Ticket: claim.ticket, Epoch: claim.epoch,
			Key: packKey, UploadID: uploadID,
			Parts: []api.BlockCompletedPart{{PartNumber: 1, ETag: "etag-1"}},
		}))
	if code != http.StatusBadRequest {
		t.Fatalf("incomplete upload: status %d body %v, want 400", code, missingOut)
	}
	_ = objects.Put(context.Background(), packKey, packData)
	_ = objects.Put(context.Background(), manifestKey, manifestRaw)
	code, completeOut := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/complete", project,
		jsonBody(t, api.BlockCompleteRequest{
			Writer: claim.writer, Ticket: claim.ticket, Epoch: claim.epoch,
			Key: packKey, UploadID: uploadID,
			Parts: []api.BlockCompletedPart{
				{PartNumber: 1, ETag: "etag-1"},
				{PartNumber: 2, ETag: "etag-2"},
			},
		}))
	if code != http.StatusOK {
		t.Fatalf("complete upload: status %d body %v", code, completeOut)
	}
	if size, _ := completeOut["size"].(float64); int64(size) != int64(len(packData)) {
		t.Fatalf("complete size = %v, want %d", completeOut["size"], len(packData))
	}

	// The manifest checksum must match the staged value.
	code, badCommit := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/commit", project,
		jsonBody(t, api.BlockCommitRequest{
			Writer: claim.writer, Ticket: claim.ticket, Epoch: claim.epoch,
			ManifestKey: manifestKey, ManifestSize: int64(len(manifestRaw)), ManifestSHA256: "bad",
		}))
	if code != http.StatusBadRequest {
		t.Fatalf("commit with wrong manifest sha: status %d body %v", code, badCommit)
	}
	commitTestCheckpoint(t, srv, project, id, claim, packKey, manifestKey, packData, manifestRaw, manifestSHA, nil, "")
	code, inspectOut := do(t, srv, http.MethodGet, "/api/v1/blocks/"+id+"/inspect", project, "")
	if code != http.StatusOK {
		t.Fatalf("inspect: status %d body %v", code, inspectOut)
	}
	if head, _ := inspectOut["head"].(string); head != manifestKey {
		t.Fatalf("inspect head = %q, want %q", head, manifestKey)
	}

	// Aborting a multipart upload removes it from the object store.
	otherKey := "blocks/" + claim.ticket + "/other.pack"
	code, stageOther := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/stage", project,
		jsonBody(t, api.BlockStageRequest{
			Writer: claim.writer, Ticket: claim.ticket, Epoch: claim.epoch,
			Objects: []api.BlockObject{{Key: otherKey, Size: int64(len(packData)), SHA256: shaHex(packData)}},
		}))
	if code != http.StatusOK {
		t.Fatalf("stage other: status %d body %v", code, stageOther)
	}
	otherUploads, _ := stageOther["uploads"].([]any)
	otherFirst, _ := otherUploads[0].(map[string]any)
	otherUploadID, _ := otherFirst["upload_id"].(string)
	code, abortOut := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/abort-upload", project,
		jsonBody(t, api.BlockAbortUploadRequest{
			Writer: claim.writer, Ticket: claim.ticket, Epoch: claim.epoch,
			Key: otherKey, UploadID: otherUploadID,
		}))
	if code != http.StatusOK || abortOut["aborted"] != true {
		t.Fatalf("abort upload: status %d body %v", code, abortOut)
	}
	if len(objects.aborted) != 1 || objects.aborted[0] != otherKey+":"+otherUploadID {
		t.Fatalf("aborted uploads = %v", objects.aborted)
	}
}

func TestCommitBlockVerifiesPackSHAAndManifestRequest(t *testing.T) {
	srv, _ := newTestServer(t)
	project := newProject(t, srv)
	objects := newBlockTestStore()
	srv.objects = objects
	id := createBlockAPI(t, srv, project, "data")
	claim := claimBlockAPI(t, srv, project, id, "w1")
	packKey, manifestKey, packData, manifestRaw, manifestSHA := stageTestCheckpoint(t, srv, project, id, claim)

	corrupt := append([]byte(nil), packData...)
	corrupt[0] ^= 0xff
	_ = objects.Put(context.Background(), packKey, corrupt)
	_ = objects.Put(context.Background(), manifestKey, manifestRaw)
	code, out := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/commit", project,
		jsonBody(t, api.BlockCommitRequest{
			Writer: claim.writer, Ticket: claim.ticket, Epoch: claim.epoch,
			ManifestKey: manifestKey, ManifestSize: int64(len(manifestRaw)), ManifestSHA256: manifestSHA,
		}))
	if code != http.StatusBadGateway || errorCode(out) != "object_store_error" {
		t.Fatalf("corrupt pack commit: status %d body %v, want 502 object_store_error", code, out)
	}
	_, inspectOut := do(t, srv, http.MethodGet, "/api/v1/blocks/"+id+"/inspect", project, "")
	if head, _ := inspectOut["head"].(string); head != "" {
		t.Fatalf("head advanced after corrupt pack: %q", head)
	}

	_ = objects.Put(context.Background(), packKey, packData)
	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/commit", project,
		jsonBody(t, api.BlockCommitRequest{
			Writer: claim.writer, Ticket: claim.ticket, Epoch: claim.epoch,
			ManifestKey: manifestKey, ManifestSize: int64(len(manifestRaw)), ManifestSHA256: "",
		}))
	if code != http.StatusBadRequest || errorCode(out) != "bad_request" {
		t.Fatalf("empty manifest sha commit: status %d body %v, want 400", code, out)
	}
	commitTestCheckpoint(t, srv, project, id, claim, packKey, manifestKey, packData, manifestRaw, manifestSHA, nil, "")
}

func TestBlockReaderRefreshSurvivesDeletedBlockOverHTTP(t *testing.T) {
	srv, _ := newTestServer(t)
	owner := newProject(t, srv)
	other := newProject(t, srv)
	p := loadTestProject(t, srv.store.Path(), owner)
	objects := newBlockTestStore()
	srv.objects = objects
	blockID, _, _ := seedCommittedTestBlock(t, srv, p.id, "data", objects)
	// Release through the stored writer/ticket so the block can be deleted.
	stored, err := srv.blocks.Get(context.Background(), blockID)
	if err != nil {
		t.Fatalf("get block: %v", err)
	}
	if stored.WriterID != "" {
		if err := srv.blocks.Release(context.Background(), blockID, stored.WriterID, stored.Ticket); err != nil {
			t.Fatalf("release writer: %v", err)
		}
	}
	code, readerOut := do(t, srv, http.MethodPost, "/api/v1/blocks/"+blockID+"/readers", owner, "")
	if code != http.StatusOK {
		t.Fatalf("open reader: status %d body %v", code, readerOut)
	}
	readerID, _ := readerOut["reader_id"].(string)
	if readerID == "" {
		t.Fatalf("open reader: missing reader_id in %v", readerOut)
	}
	code, delOut := do(t, srv, http.MethodDelete, "/api/v1/blocks/"+blockID, owner, "")
	if code != http.StatusOK {
		t.Fatalf("delete block: status %d body %v", code, delOut)
	}
	code, refreshOut := do(t, srv, http.MethodPost, "/api/v1/blocks/"+blockID+"/readers/"+readerID, owner, "")
	if code != http.StatusOK {
		t.Fatalf("refresh reader after delete: status %d body %v", code, refreshOut)
	}
	if got, _ := refreshOut["reader_id"].(string); got != readerID {
		t.Fatalf("refreshed reader_id = %q, want %q", got, readerID)
	}
	code, otherOut := do(t, srv, http.MethodPost, "/api/v1/blocks/"+blockID+"/readers/"+readerID, other, "")
	if code != http.StatusNotFound {
		t.Fatalf("other project refreshed deleted block's reader: status %d body %v", code, otherOut)
	}
	code, releaseOut := do(t, srv, http.MethodDelete, "/api/v1/blocks/"+blockID+"/readers/"+readerID, owner, "")
	if code != http.StatusOK {
		t.Fatalf("release reader: status %d body %v", code, releaseOut)
	}
}

func TestBlockStoreFenceGuardsHTTPBlockEndpoints(t *testing.T) {
	srv, _ := newTestServer(t)
	project := newProject(t, srv)
	ctx := context.Background()
	if err := srv.blocks.SetStoreFence(ctx, "ep_test", true, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatalf("set fence: %v", err)
	}
	code, out := do(t, srv, http.MethodGet, "/api/v1/blocks", project, "")
	if code != http.StatusServiceUnavailable || errorCode(out) != api.CodeBlockFenced {
		t.Fatalf("fenced list blocks: status %d body %v, want 503 block_fenced", code, out)
	}
	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks", project,
		jsonBody(t, api.BlockCreateRequest{Name: "unreachable", Size: "1M", FS: api.BlockFSExt4}))
	if code != http.StatusServiceUnavailable || errorCode(out) != api.CodeBlockFenced {
		t.Fatalf("fenced create block: status %d body %v, want 503 block_fenced", code, out)
	}
	if err := srv.blocks.SetStoreFence(ctx, "ep_test", false, ""); err != nil {
		t.Fatalf("clear fence: %v", err)
	}
	code, out = do(t, srv, http.MethodGet, "/api/v1/blocks", project, "")
	if code != http.StatusOK {
		t.Fatalf("unfenced list blocks: status %d body %v", code, out)
	}
}

func TestBlockSweeperGCListIntervalRetirementAndDeletion(t *testing.T) {
	srv, _ := newTestServer(t)
	project := newProject(t, srv)
	p := loadTestProject(t, srv.store.Path(), project)
	objects := newBlockTestStore()
	srv.objects = objects
	blockID, packKey, manifestKey := seedCommittedTestBlock(t, srv, p.id, "data", objects)
	stored, _ := srv.blocks.Get(context.Background(), blockID)
	if err := srv.blocks.Release(context.Background(), blockID, stored.WriterID, stored.Ticket); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := srv.blocks.Delete(context.Background(), p.id, true, blockID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	oldGrace, oldInterval := blockObjectGrace, blockGCListInterval
	blockObjectGrace, blockGCListInterval = 0, 5*time.Minute
	defer func() { blockObjectGrace, blockGCListInterval = oldGrace, oldInterval }()

	ctx := context.Background()
	srv.sweepBlocks(ctx)
	if objects.listCalls != 1 {
		t.Fatalf("List calls after first sweep = %d, want 1", objects.listCalls)
	}
	deleted := map[string]bool{}
	for _, key := range objects.deleted {
		deleted[key] = true
	}
	if !deleted[packKey] || !deleted[manifestKey] {
		t.Fatalf("sweeper did not delete retired objects: deleted=%v", objects.deleted)
	}
	retirements, err := srv.blocks.ListRetirements(ctx)
	if err != nil || len(retirements) != 1 || retirements[0].Status != "complete" || retirements[0].CompletedAt == "" {
		t.Fatalf("retirements after sweep = %+v, %v", retirements, err)
	}

	// A new unreferenced object must wait for the next full listing instead
	// of triggering a full S3 list on every five-second sweep.
	lateKey := "blocks/t1/late.manifest"
	_ = objects.Put(ctx, lateKey, []byte("late"))
	srv.sweepBlocks(ctx)
	if objects.listCalls != 1 {
		t.Fatalf("sweeper listed S3 before gc list interval: calls=%d", objects.listCalls)
	}
	if _, ok := objects.data[lateKey]; !ok {
		t.Fatal("late object was deleted before it was listed")
	}
	if err := srv.blocks.SetMeta(ctx, "gc_last_list_at", time.Now().UTC().Add(-oldInterval).Format(time.RFC3339)); err != nil {
		t.Fatalf("backdate last list: %v", err)
	}
	srv.sweepBlocks(ctx)
	if objects.listCalls != 2 {
		t.Fatalf("List calls after interval = %d, want 2", objects.listCalls)
	}
	if _, ok := objects.data[lateKey]; ok {
		t.Fatal("late unreferenced object survived the next periodic list")
	}
}
