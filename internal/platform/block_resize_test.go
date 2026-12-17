package platform

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
)

func errorMessage(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	msg, _ := e["message"].(string)
	return msg
}

func releaseSeedBlock(t *testing.T, srv *Server, id string) {
	t.Helper()
	b, err := srv.blocks.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("get block: %v", err)
	}
	if b.WriterID != "" {
		if err := srv.blocks.Release(context.Background(), id, b.WriterID, b.Ticket); err != nil {
			t.Fatalf("release writer: %v", err)
		}
	}
}

func TestResizeBlockWithoutPublishedHead(t *testing.T) {
	srv, _ := newTestServer(t)
	project := newProject(t, srv)
	id := createBlockAPI(t, srv, project, "data")

	code, out := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/resize", project,
		jsonBody(t, api.BlockResizeRequest{Size: "2M"}))
	if code != http.StatusOK {
		t.Fatalf("resize empty block: status %d body %v", code, out)
	}
	if got, _ := out["size"].(string); got != "2M" {
		t.Fatalf("resized size = %q, want 2M", got)
	}
	code, out = do(t, srv, http.MethodGet, "/api/v1/blocks/"+id, project, "")
	if code != http.StatusOK {
		t.Fatalf("get resized block: status %d body %v", code, out)
	}
	if got, _ := out["size"].(string); got != "2M" {
		t.Fatalf("stored size = %q, want 2M", got)
	}

	// Resizing to the current size is a no-op.
	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/resize", project,
		jsonBody(t, api.BlockResizeRequest{Size: "2M"}))
	if code != http.StatusOK {
		t.Fatalf("same-size resize: status %d body %v", code, out)
	}

	for _, tc := range []struct {
		name string
		req  api.BlockResizeRequest
	}{
		{"missing", api.BlockResizeRequest{}},
		{"invalid", api.BlockResizeRequest{Size: "huge"}},
	} {
		code, out = do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/resize", project,
			jsonBody(t, tc.req))
		if code != http.StatusBadRequest || errorCode(out) != api.CodeBadRequest {
			t.Fatalf("%s size: status %d body %v, want 400 bad_request", tc.name, code, out)
		}
	}
}

func TestResizeBlockRewritesPublishedManifest(t *testing.T) {
	srv, _ := newTestServer(t)
	project := newProject(t, srv)
	objects := newBlockTestStore()
	srv.setBlockObjects(objects)
	p := loadTestProject(t, srv.store.DSN(), project)
	id, packKey, manifestKey := seedCommittedTestBlock(t, srv, p.id, "data", objects)
	releaseSeedBlock(t, srv, id)

	code, readerOut := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/readers", project, "")
	if code != http.StatusOK {
		t.Fatalf("open reader: status %d body %v", code, readerOut)
	}
	readerID, _ := readerOut["reader_id"].(string)
	if readerID == "" {
		t.Fatalf("open reader: no reader id in %v", readerOut)
	}

	code, out := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/resize", project,
		jsonBody(t, api.BlockResizeRequest{Size: "2M"}))
	if code != http.StatusOK {
		t.Fatalf("resize block: status %d body %v", code, out)
	}
	if got, _ := out["size"].(string); got != "2M" {
		t.Fatalf("resize answer size = %q, want 2M", got)
	}

	code, inspectOut := do(t, srv, http.MethodGet, "/api/v1/blocks/"+id+"/inspect", project, "")
	if code != http.StatusOK {
		t.Fatalf("inspect resized block: status %d body %v", code, inspectOut)
	}
	newHead, _ := inspectOut["head"].(string)
	if newHead == "" || newHead == manifestKey {
		t.Fatalf("resized head = %q, want a new manifest key different from %q", newHead, manifestKey)
	}
	manifest, _ := inspectOut["manifest"].(map[string]any)
	if size, _ := manifest["size"].(float64); int64(size) != 2<<20 {
		t.Fatalf("resized manifest size = %v, want %d", manifest["size"], int64(2<<20))
	}
	if _, ok := objects.data[newHead]; !ok {
		t.Fatalf("new head manifest %q was not written to the object store", newHead)
	}
	if _, ok := objects.data[manifestKey]; !ok {
		t.Fatalf("old head manifest %q was deleted while a reader pins it", manifestKey)
	}

	// The old reader pin still points at the old manifest and old size.
	code, refreshOut := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/readers/"+readerID, project, "")
	if code != http.StatusOK {
		t.Fatalf("refresh reader: status %d body %v", code, refreshOut)
	}
	if got, _ := refreshOut["head"].(string); got != manifestKey {
		t.Fatalf("reader head = %q, want %q", got, manifestKey)
	}
	oldManifest, _ := refreshOut["manifest"].(map[string]any)
	if size, _ := oldManifest["size"].(float64); int64(size) != 1<<20 {
		t.Fatalf("reader manifest size = %v, want %d", oldManifest["size"], int64(1<<20))
	}

	code, snapOut := do(t, srv, http.MethodGet, "/api/v1/blocks/"+id+"/snapshot", project, "")
	if code != http.StatusOK {
		t.Fatalf("snapshot resized block: status %d body %v", code, snapOut)
	}
	if got, _ := snapOut["head"].(string); got != newHead {
		t.Fatalf("snapshot head = %q, want %q", got, newHead)
	}
	snapManifest, _ := snapOut["manifest"].(map[string]any)
	if size, _ := snapManifest["size"].(float64); int64(size) != 2<<20 {
		t.Fatalf("snapshot manifest size = %v, want %d", snapManifest["size"], int64(2<<20))
	}
	objectsData, _ := objects.data[packKey]
	if len(objectsData) == 0 {
		t.Fatalf("resize removed pack %q", packKey)
	}
}

func TestResizeBlockRejectsAttachedShrinkAndForeignBlocks(t *testing.T) {
	srv, _ := newTestServer(t)
	owner := newProject(t, srv)
	other := newProject(t, srv)
	id := createBlockAPI(t, srv, owner, "data")
	claim := claimBlockAPI(t, srv, owner, id, "w1")

	code, out := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/resize", owner,
		jsonBody(t, api.BlockResizeRequest{Size: "2M"}))
	if code != http.StatusConflict || errorCode(out) != api.CodeBlockConflict {
		t.Fatalf("resize attached: status %d body %v, want 409 block_conflict", code, out)
	}

	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/release", owner,
		jsonBody(t, api.BlockWriterRequest{Writer: claim.writer, Ticket: claim.ticket, Epoch: claim.epoch}))
	if code != http.StatusOK {
		t.Fatalf("release writer: status %d body %v", code, out)
	}

	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/resize", owner,
		jsonBody(t, api.BlockResizeRequest{Size: "512K"}))
	if code != http.StatusBadRequest || errorCode(out) != api.CodeBadRequest {
		t.Fatalf("shrink block: status %d body %v, want 400 bad_request", code, out)
	}
	if msg := errorMessage(out); !strings.Contains(msg, "cannot shrink") {
		t.Fatalf("shrink message = %q, want cannot shrink", msg)
	}

	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/resize", other,
		jsonBody(t, api.BlockResizeRequest{Size: "2M"}))
	if code != http.StatusNotFound || errorCode(out) != api.CodeBlockNotFound {
		t.Fatalf("foreign private resize: status %d body %v, want 404 block_not_found", code, out)
	}

	if _, err := srv.blocks.DB().Exec(`UPDATE blocks SET public = 1 WHERE id = ?`, id); err != nil {
		t.Fatalf("make block public: %v", err)
	}
	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/resize", other,
		jsonBody(t, api.BlockResizeRequest{Size: "2M"}))
	if code != http.StatusForbidden || errorCode(out) != api.CodeBlockPublic {
		t.Fatalf("foreign public resize: status %d body %v, want 403 block_public", code, out)
	}
}

func TestResizeBlockRequiresRepositoryForPublishedHead(t *testing.T) {
	srv, _ := newTestServer(t)
	project := newProject(t, srv)
	p := loadTestProject(t, srv.store.DSN(), project)
	id, _, _ := seedCommittedTestBlock(t, srv, p.id, "data", nil)
	releaseSeedBlock(t, srv, id)

	code, out := do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/resize", project,
		jsonBody(t, api.BlockResizeRequest{Size: "2M"}))
	if code != http.StatusServiceUnavailable || errorCode(out) != api.CodeBlockRepository {
		t.Fatalf("resize without repository: status %d body %v, want 503 block_repository", code, out)
	}
}
