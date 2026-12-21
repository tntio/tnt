package platform

import (
	"net/http"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/sign"
)

func projectCreateBody(t *testing.T, name string) string {
	t.Helper()
	key, err := sign.Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	body := api.ProjectRequest{Name: name, PublicKey: key.PublicKeyBase64()}
	return jsonBody(t, body)
}

func TestQuota_ProjectLimitExemptsSystemProject(t *testing.T) {
	srv, _ := newTestServer(t)
	system := newProject(t, srv) // the first project is the system project
	srv.SetQuotas(Quotas{MaxProjects: 1})

	ordinary := newProject(t, srv)
	if ordinary == "" {
		t.Fatal("the first ordinary project should fit the quota")
	}
	code, out := do(t, srv, http.MethodPost, "/api/v1/projects", "",
		projectCreateBody(t, "overflow"))
	if code != http.StatusForbidden || errorCode(out) != api.CodeProjectQuotaExceeded {
		t.Fatalf("status %d body %v, want 403 project_quota_exceeded", code, out)
	}
	_ = system
}

func TestQuota_BlockCountAndSize(t *testing.T) {
	srv, _ := newTestServer(t)
	system := newProject(t, srv)
	project := newProject(t, srv)
	srv.SetQuotas(Quotas{MaxBlocksPerProject: 2, MaxBlockSizeBytes: 1 << 20})

	// A block above the limit is refused.
	code, out := do(t, srv, http.MethodPost, "/api/v1/blocks", project,
		jsonBody(t, api.BlockCreateRequest{Name: "big", Size: "2M"}))
	if code != http.StatusForbidden || errorCode(out) != api.CodeBlockSizeExceeded {
		t.Fatalf("create big block: status %d body %v, want 403 block_size_exceeded", code, out)
	}

	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks", project,
		jsonBody(t, api.BlockCreateRequest{Name: "one", Size: "512K"}))
	if code != http.StatusCreated {
		t.Fatalf("create first block: status %d body %v", code, out)
	}
	first, _ := out["id"].(string)
	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks", project,
		jsonBody(t, api.BlockCreateRequest{Name: "two", Size: "512K"}))
	if code != http.StatusCreated {
		t.Fatalf("create second block: status %d body %v", code, out)
	}
	second, _ := out["id"].(string)

	// The third block is refused until one is deleted.
	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks", project,
		jsonBody(t, api.BlockCreateRequest{Name: "three", Size: "512K"}))
	if code != http.StatusForbidden || errorCode(out) != api.CodeBlockQuotaExceeded {
		t.Fatalf("create third block: status %d body %v, want 403 block_quota_exceeded", code, out)
	}

	// Resizing to the limit works; resizing past it is refused.
	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks/"+first+"/resize", project,
		jsonBody(t, api.BlockResizeRequest{Size: "1M"}))
	if code != http.StatusOK {
		t.Fatalf("resize to limit: status %d body %v", code, out)
	}
	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks/"+first+"/resize", project,
		jsonBody(t, api.BlockResizeRequest{Size: "2M"}))
	if code != http.StatusForbidden || errorCode(out) != api.CodeBlockSizeExceeded {
		t.Fatalf("resize past limit: status %d body %v, want 403 block_size_exceeded", code, out)
	}

	// Deleting a block frees a slot; a fork counts toward the quota.
	code, out = do(t, srv, http.MethodDelete, "/api/v1/blocks/"+second, project, "")
	if code != http.StatusOK {
		t.Fatalf("delete second block: status %d body %v", code, out)
	}
	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks/"+first+"/fork", project,
		jsonBody(t, map[string]string{"name": "child"}))
	if code != http.StatusCreated {
		t.Fatalf("fork block: status %d body %v", code, out)
	}
	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks/"+first+"/fork", project,
		jsonBody(t, map[string]string{"name": "another"}))
	if code != http.StatusForbidden || errorCode(out) != api.CodeBlockQuotaExceeded {
		t.Fatalf("fork past quota: status %d body %v, want 403 block_quota_exceeded", code, out)
	}

	// Lowering the size limit also refuses forks above it.
	srv.SetQuotas(Quotas{MaxBlocksPerProject: 5, MaxBlockSizeBytes: 512 << 10})
	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks/"+first+"/fork", project,
		jsonBody(t, map[string]string{"name": "too-big"}))
	if code != http.StatusForbidden || errorCode(out) != api.CodeBlockSizeExceeded {
		t.Fatalf("fork past size limit: status %d body %v, want 403 block_size_exceeded", code, out)
	}

	// The system project is exempt from both limits.
	srv.SetQuotas(Quotas{MaxBlocksPerProject: 1, MaxBlockSizeBytes: 1 << 20})
	for _, name := range []string{"sys-one", "sys-two"} {
		code, out = do(t, srv, http.MethodPost, "/api/v1/blocks", system,
			jsonBody(t, api.BlockCreateRequest{Name: name, Size: "2M"}))
		if code != http.StatusCreated {
			t.Fatalf("system project create %s: status %d body %v", name, code, out)
		}
	}
}
