package platform

import (
	"net/http"
	"strings"
	"testing"
)

func TestInspectShowsBlockIntegrity(t *testing.T) {
	srv, _ := newTestServer(t)
	project := newProject(t, srv)
	objects := newBlockTestStore()
	srv.setBlockObjects(objects)

	// A block with no published head has nothing to read, so it is complete.
	empty := createBlockAPI(t, srv, project, "empty")
	code, out := do(t, srv, http.MethodGet, "/api/v1/blocks/"+empty+"/inspect", project, "")
	if code != http.StatusOK {
		t.Fatalf("inspect empty block: status %d body %v", code, out)
	}
	integrity, ok := out["integrity"].(map[string]any)
	if !ok || integrity["ok"] != true {
		t.Fatalf("empty block integrity = %v, want ok", out["integrity"])
	}
	if _, has := integrity["problem"]; has {
		t.Fatalf("empty block integrity carries a problem: %v", integrity)
	}

	// A committed head whose manifest and pack are both in the object store
	// is complete and recoverable.
	p := loadTestProject(t, srv.store.DSN(), project)
	id, packKey, manifestKey := seedCommittedTestBlock(t, srv, p.id, "data", objects)
	code, out = do(t, srv, http.MethodGet, "/api/v1/blocks/"+id+"/inspect", project, "")
	if code != http.StatusOK {
		t.Fatalf("inspect committed block: status %d body %v", code, out)
	}
	integrity, ok = out["integrity"].(map[string]any)
	if !ok || integrity["ok"] != true {
		t.Fatalf("committed block integrity = %v, want ok", out["integrity"])
	}

	// A missing pack makes the head incomplete: inspect still answers 200
	// and names the pack, while recover refuses to release the lease.
	full := objects.data[packKey]
	delete(objects.data, packKey)
	code, out = do(t, srv, http.MethodGet, "/api/v1/blocks/"+id+"/inspect", project, "")
	if code != http.StatusOK {
		t.Fatalf("inspect block with missing pack: status %d body %v", code, out)
	}
	integrity, ok = out["integrity"].(map[string]any)
	if !ok || integrity["ok"] != false {
		t.Fatalf("missing pack integrity = %v, want incomplete", out["integrity"])
	}
	problem, _ := integrity["problem"].(string)
	if !strings.Contains(problem, packKey) || !strings.Contains(problem, "missing or unreadable") {
		t.Fatalf("missing pack problem = %q, want the pack key and why", problem)
	}
	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/recover", project, `{"force":true}`)
	if code != http.StatusConflict || errorCode(out) != "block_integrity" {
		t.Fatalf("recover with missing pack: status %d body %v, want 409 block_integrity", code, out)
	}
	if msg := errorMessage(out); !strings.Contains(msg, "incomplete") || !strings.Contains(msg, packKey) {
		t.Fatalf("recover with missing pack message = %q", msg)
	}

	// A pack shorter than the manifest expects is incomplete too.
	objects.data[packKey] = append([]byte(nil), full[:len(full)-1]...)
	code, out = do(t, srv, http.MethodGet, "/api/v1/blocks/"+id+"/inspect", project, "")
	if code != http.StatusOK {
		t.Fatalf("inspect block with short pack: status %d body %v", code, out)
	}
	integrity, ok = out["integrity"].(map[string]any)
	if !ok || integrity["ok"] != false {
		t.Fatalf("short pack integrity = %v, want incomplete", out["integrity"])
	}
	problem, _ = integrity["problem"].(string)
	if !strings.Contains(problem, "expected at least") {
		t.Fatalf("short pack problem = %q, want the expected size", problem)
	}

	// A missing head manifest is reported by the integrity check rather
	// than failing the whole view.
	fullManifest := objects.data[manifestKey]
	delete(objects.data, manifestKey)
	code, out = do(t, srv, http.MethodGet, "/api/v1/blocks/"+id+"/inspect", project, "")
	if code != http.StatusOK {
		t.Fatalf("inspect block with missing manifest: status %d body %v", code, out)
	}
	integrity, ok = out["integrity"].(map[string]any)
	if !ok || integrity["ok"] != false {
		t.Fatalf("missing manifest integrity = %v, want incomplete", out["integrity"])
	}
	problem, _ = integrity["problem"].(string)
	if !strings.Contains(problem, "head manifest") {
		t.Fatalf("missing manifest problem = %q, want the head manifest named", problem)
	}
	if head, _ := out["head"].(string); head != manifestKey {
		t.Fatalf("inspect head with missing manifest = %q, want %q", head, manifestKey)
	}
	objects.data[manifestKey] = fullManifest

	// With the pack whole again, inspect says ok and recover releases the
	// lease.
	objects.data[packKey] = full
	code, out = do(t, srv, http.MethodGet, "/api/v1/blocks/"+id+"/inspect", project, "")
	if code != http.StatusOK {
		t.Fatalf("inspect restored block: status %d body %v", code, out)
	}
	integrity, _ = out["integrity"].(map[string]any)
	if integrity["ok"] != true {
		t.Fatalf("restored block integrity = %v, want ok", out["integrity"])
	}
	code, out = do(t, srv, http.MethodPost, "/api/v1/blocks/"+id+"/recover", project, `{"force":true}`)
	if code != http.StatusOK {
		t.Fatalf("recover complete block: status %d body %v", code, out)
	}
	if recovered, _ := out["recovered"].(bool); !recovered {
		t.Fatalf("recover complete block = %v, want recovered", out)
	}
}
