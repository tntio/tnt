package platform

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"tnthub.com/tnt/internal/store"
)

// newTestServer returns a server backed by a temporary state file.
func newTestServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	store := store.NewStore(filepath.Join(t.TempDir(), "state.json"))
	return NewServer(store), store
}

// do runs a request against the server and decodes the JSON response.
func do(t *testing.T, s *Server, method, path, token string, body string) (int, map[string]any) {
	t.Helper()

	var rdr *strings.Reader
	if body == "" {
		rdr = strings.NewReader("")
	} else {
		rdr = strings.NewReader(body)
	}

	req := httptest.NewRequest(method, path, rdr)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("the response is not JSON: %v\nbody: %s", err, rec.Body.String())
		}
	}
	return rec.Code, out
}

// newToken issues a token through the server.
func newToken(t *testing.T, s *Server) string {
	t.Helper()
	code, out := do(t, s, http.MethodPost, "/api/v1/auth/tokens", "", "")
	if code != http.StatusCreated {
		t.Fatalf("create token: status = %d, want 201\nbody: %v", code, out)
	}
	token, _ := out["token"].(string)
	if token == "" {
		t.Fatalf("create token: no token in %v", out)
	}
	return token
}

// newFleet creates a fleet owned by the token and returns its name.
//
// The fleet comes with a machine in it: a fleet is a pool of machines, and
// a box runs on one of them.
func newFleet(t *testing.T, s *Server, token, name string) string {
	t.Helper()
	code, out := do(t, s, http.MethodPost, "/api/v1/fleets", token, `{"name":"`+name+`"}`)
	if code != http.StatusCreated {
		t.Fatalf("create fleet: status = %d, want 201\nbody: %v", code, out)
	}

	code, out = do(t, s, http.MethodPost, "/api/v1/fleets/"+name+"/nodes", token, `{"host":"web-01"}`)
	if code != http.StatusCreated {
		t.Fatalf("register node: status = %d, want 201\nbody: %v", code, out)
	}
	return name
}

func TestCreateToken(t *testing.T) {
	s, _ := newTestServer(t)

	code, out := do(t, s, http.MethodPost, "/api/v1/auth/tokens", "", "")
	if code != http.StatusCreated {
		t.Fatalf("status = %d, want 201\nbody: %v", code, out)
	}
	if out["token"] == "" {
		t.Error("no token in the response")
	}
	user, ok := out["user"].(map[string]any)
	if !ok {
		t.Fatalf("no user in the response: %v", out)
	}
	if user["login"] == "" {
		t.Errorf("the user has no login: %v", user)
	}
}

func TestWhoami(t *testing.T) {
	s, _ := newTestServer(t)
	token := newToken(t, s)

	code, out := do(t, s, http.MethodGet, "/api/v1/auth/whoami", token, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200\nbody: %v", code, out)
	}
	if out["login"] == "" {
		t.Errorf("no login in the response: %v", out)
	}
	if out["id"] == "" {
		t.Errorf("no id in the response: %v", out)
	}
}

func TestWhoami_没有token(t *testing.T) {
	s, _ := newTestServer(t)

	code, out := do(t, s, http.MethodGet, "/api/v1/auth/whoami", "", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", code)
	}
	assertErrorCode(t, out, "unauthenticated")
}

func TestWhoami_无效token(t *testing.T) {
	s, _ := newTestServer(t)

	code, out := do(t, s, http.MethodGet, "/api/v1/auth/whoami", "not-a-real-token", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", code)
	}
	assertErrorCode(t, out, "invalid_token")
}

func TestWhoami_前缀可选(t *testing.T) {
	s, _ := newTestServer(t)
	token := newToken(t, s)

	// Both the production-shaped endpoint and the short one work.
	for _, path := range []string{"/api/v1/auth/whoami", "/auth/whoami"} {
		code, out := do(t, s, http.MethodGet, path, token, "")
		if code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200\nbody: %v", path, code, out)
		}
	}
}

func TestListBoxes(t *testing.T) {
	s, _ := newTestServer(t)
	token := newToken(t, s)
	newFleet(t, s, token, "test")

	// An empty list is an empty list, not null.
	code, out := do(t, s, http.MethodGet, "/api/v1/boxes", token, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200\nbody: %v", code, out)
	}
	boxes, ok := out["boxes"].([]any)
	if !ok {
		t.Fatalf("no boxes in the response: %v", out)
	}
	if len(boxes) != 0 {
		t.Errorf("got %d boxes, want 0", len(boxes))
	}

	// Create one and list it again.
	code, out = do(t, s, http.MethodPost, "/api/v1/boxes", token, `{"name":"web"}`)
	if code != http.StatusCreated {
		t.Fatalf("create box: status = %d, want 201\nbody: %v", code, out)
	}

	code, out = do(t, s, http.MethodGet, "/api/v1/boxes", token, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	boxes, _ = out["boxes"].([]any)
	if len(boxes) != 1 {
		t.Fatalf("got %d boxes, want 1", len(boxes))
	}
	box, _ := boxes[0].(map[string]any)
	if box["name"] != "web" {
		t.Errorf("box = %v, want the name web", box)
	}
	if box["state"] != "running" {
		t.Errorf("box = %v, want the state running", box)
	}
}

func TestListBoxes_只列自己的(t *testing.T) {
	s, _ := newTestServer(t)
	tokenA := newToken(t, s)
	tokenB := newToken(t, s)
	newFleet(t, s, tokenA, "test")

	do(t, s, http.MethodPost, "/api/v1/boxes", tokenA, `{"name":"mine"}`)

	code, out := do(t, s, http.MethodGet, "/api/v1/boxes", tokenB, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	boxes, _ := out["boxes"].([]any)
	if len(boxes) != 0 {
		t.Errorf("got %d boxes, want 0 — a box belongs to one account", len(boxes))
	}
}

func TestListBoxes_需要token(t *testing.T) {
	s, _ := newTestServer(t)

	code, _ := do(t, s, http.MethodGet, "/api/v1/boxes", "", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", code)
	}
}

func TestCreateBox(t *testing.T) {
	s, _ := newTestServer(t)
	token := newToken(t, s)
	newFleet(t, s, token, "test")

	code, out := do(t, s, http.MethodPost, "/api/v1/boxes", token, `{"name":"web"}`)
	if code != http.StatusCreated {
		t.Fatalf("status = %d, want 201\nbody: %v", code, out)
	}
	if out["name"] != "web" {
		t.Errorf("name = %v, want web", out["name"])
	}
	if out["id"] == "" {
		t.Errorf("no id in the response: %v", out)
	}
}

func TestCreateBox_请求里的机群不算数(t *testing.T) {
	s, _ := newTestServer(t)
	token := newToken(t, s)
	newFleet(t, s, token, "one")
	newFleet(t, s, token, "two")

	// The client does not choose the fleet, and a client that tries to
	// does not get its way: the platform puts the box into the newest
	// fleet the account may use.
	code, out := do(t, s, http.MethodPost, "/api/v1/boxes", token, `{"name":"web","fleet":"one"}`)
	if code != http.StatusCreated {
		t.Fatalf("status = %d, want 201\nbody: %v", code, out)
	}
	if out["fleet"] != "two" {
		t.Errorf("fleet = %v, want two — the platform picks", out["fleet"])
	}
}

func TestCreateBox_重名(t *testing.T) {
	s, _ := newTestServer(t)
	token := newToken(t, s)
	newFleet(t, s, token, "test")

	do(t, s, http.MethodPost, "/api/v1/boxes", token, `{"name":"web"}`)

	code, out := do(t, s, http.MethodPost, "/api/v1/boxes", token, `{"name":"web"}`)
	if code != http.StatusConflict {
		t.Fatalf("status = %d, want 409\nbody: %v", code, out)
	}
	assertErrorCode(t, out, "box_exists")
}

func TestCreateBox_缺少名字(t *testing.T) {
	s, _ := newTestServer(t)
	token := newToken(t, s)

	code, out := do(t, s, http.MethodPost, "/api/v1/boxes", token, `{}`)
	if code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400\nbody: %v", code, out)
	}
	assertErrorCode(t, out, "bad_request")
}

func Test未知路径(t *testing.T) {
	s, _ := newTestServer(t)

	code, out := do(t, s, http.MethodGet, "/api/v1/nope", "", "")
	if code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", code)
	}
	assertErrorCode(t, out, "not_found")
}

func Test方法不对(t *testing.T) {
	s, _ := newTestServer(t)
	token := newToken(t, s)

	code, out := do(t, s, http.MethodDelete, "/api/v1/boxes", token, "")
	if code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404\nbody: %v", code, out)
	}
}

func Test错误信封带request_id(t *testing.T) {
	s, _ := newTestServer(t)

	_, out := do(t, s, http.MethodGet, "/api/v1/auth/whoami", "", "")
	errObj, ok := out["error"].(map[string]any)
	if !ok {
		t.Fatalf("no error envelope: %v", out)
	}
	if errObj["request_id"] == "" {
		t.Errorf("no request id in the envelope: %v", errObj)
	}
}

func TestHealth(t *testing.T) {
	s, _ := newTestServer(t)

	code, out := do(t, s, http.MethodGet, "/healthz", "", "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if out["status"] != "ok" {
		t.Errorf("status = %v, want ok", out["status"])
	}
}

func Test日志记录每个请求(t *testing.T) {
	s, _ := newTestServer(t)
	var buf bytes.Buffer
	s.SetLogger(&buf)

	token := newToken(t, s)
	do(t, s, http.MethodGet, "/api/v1/auth/whoami", token, "")
	do(t, s, http.MethodGet, "/api/v1/auth/whoami", "bogus", "")
	do(t, s, http.MethodGet, "/api/v1/nope", "", "")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d log lines, want 4:\n%s", len(lines), buf.String())
	}

	// The token request is the first line — it is a request too.
	if !strings.Contains(lines[0], "POST /api/v1/auth/tokens 201") {
		t.Errorf("line = %q, want the token request", lines[0])
	}

	// The successful request: who was asking, and what happened.
	if !strings.Contains(lines[1], "GET /api/v1/auth/whoami") {
		t.Errorf("line = %q, want the method and the path", lines[1])
	}
	if !strings.Contains(lines[1], " 200 ") {
		t.Errorf("line = %q, want the status 200", lines[1])
	}
	if !strings.Contains(lines[1], "user=joshua") {
		t.Errorf("line = %q, want the user", lines[1])
	}

	// The failed one: the error code and no user.
	if !strings.Contains(lines[2], " 401 ") {
		t.Errorf("line = %q, want the status 401", lines[2])
	}
	if !strings.Contains(lines[2], "err=invalid_token") {
		t.Errorf("line = %q, want the error code", lines[2])
	}
	if !strings.Contains(lines[2], "user=-") {
		t.Errorf("line = %q, want no user", lines[2])
	}

	// Every line carries a request id.
	for i, line := range lines {
		if !strings.Contains(line, "req=req_") {
			t.Errorf("line %d = %q, want a request id", i, line)
		}
	}
}

func Test日志里的request_id跟响应里的一致(t *testing.T) {
	s, _ := newTestServer(t)
	var buf bytes.Buffer
	s.SetLogger(&buf)

	// A failing request: the response carries the request id, and the log
	// line has to carry the same one.
	code, out := do(t, s, http.MethodGet, "/api/v1/auth/whoami", "bogus", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", code)
	}

	errObj, _ := out["error"].(map[string]any)
	id, _ := errObj["request_id"].(string)
	if id == "" {
		t.Fatalf("no request id in the response: %v", out)
	}
	if !strings.Contains(buf.String(), "req="+id) {
		t.Errorf("the log does not carry the response's request id %q:\n%s", id, buf.String())
	}
}

func Test不记日志时也不报错(t *testing.T) {
	s, _ := newTestServer(t)
	s.SetLogger(nil)

	token := newToken(t, s)
	code, _ := do(t, s, http.MethodGet, "/api/v1/auth/whoami", token, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
}

// assertErrorCode checks the error code in the envelope.
func assertErrorCode(t *testing.T, out map[string]any, want string) {
	t.Helper()
	errObj, ok := out["error"].(map[string]any)
	if !ok {
		t.Fatalf("no error envelope: %v", out)
	}
	if errObj["code"] != want {
		t.Errorf("error code = %v, want %q", errObj["code"], want)
	}
}
