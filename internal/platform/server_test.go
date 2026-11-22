package platform

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/sign"
	"tnthub.com/tnt/internal/store"
)

// newTestServer returns a server backed by a temporary database.
func newTestServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	store := store.NewStore(filepath.Join(t.TempDir(), "state.db"))
	return NewServer(store), store
}

// do runs a request against the server and decodes the JSON response.
//
// The request is signed when a project is named: that is how a client
// asks the platform for anything.
func do(t *testing.T, s *Server, method, path, project string, body string) (int, map[string]any) {
	t.Helper()

	var rdr *strings.Reader
	if body == "" {
		rdr = strings.NewReader("")
	} else {
		rdr = strings.NewReader(body)
	}

	req := httptest.NewRequest(method, path, rdr)
	if project != "" {
		p := loadTestProject(t, s.store.Path(), project)
		sig, err := sign.Sign(p.key, p.id, method, path, []byte(body))
		if err != nil {
			t.Fatalf("sign the request: %v", err)
		}
		req.Header.Set("Authorization", sig.Header())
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

// projectCount names the projects the tests make, so that two of them
// are never the same project.
var projectCount int

// newProject makes a project through the server and returns its name.
//
// The tests speak about projects by name; the name is what the helper
// looks up when it signs a request.
func newProject(t *testing.T, s *Server) string {
	t.Helper()

	projectCount++
	name := fmt.Sprintf("project-%d", projectCount)

	key, err := sign.Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	body := `{"name":"` + name + `","public_key":"` + key.PublicKeyBase64() + `"}`
	code, out := do(t, s, http.MethodPost, "/api/v1/projects", "", body)
	if code != http.StatusCreated {
		t.Fatalf("create project: status = %d, want 201\nbody: %v", code, out)
	}
	id, _ := out["id"].(string)
	if id == "" {
		t.Fatalf("create project: no id in %v", out)
	}
	saveTestProject(t, s.store.Path(), name, testProject{id: id, key: key})
	return name
}

// newFleet creates a fleet owned by the token and returns its name.
//
// The fleet comes with a machine in it: a fleet is a pool of machines, and
// a box runs on one of them.
//
// The account goes on the member list too: that is the right to put its
// own boxes there, and creating the fleet is not what grants it.
func newFleet(t *testing.T, s *Server, token, name string) string {
	t.Helper()
	code, out := do(t, s, http.MethodPost, "/api/v1/fleets", token, `{"name":"`+name+`"}`)
	if code != http.StatusCreated {
		t.Fatalf("create fleet: status = %d, want 201\nbody: %v", code, out)
	}
	fleet, _ := out["id"].(string)

	code, out = do(t, s, http.MethodPost, "/api/v1/fleets/"+fleet+"/nodes", token, `{"host":"web-01"}`)
	if code != http.StatusCreated {
		t.Fatalf("register node: status = %d, want 201\nbody: %v", code, out)
	}

	code, out = do(t, s, http.MethodPost, "/api/v1/fleets/"+fleet+"/members", token, `{}`)
	if code != http.StatusCreated {
		t.Fatalf("join fleet: status = %d, want 201\nbody: %v", code, out)
	}
	return name
}

func TestCreateProject(t *testing.T) {
	s, _ := newTestServer(t)

	key, err := sign.Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	body := `{"name":"web","public_key":"` + key.PublicKeyBase64() + `"}`
	code, out := do(t, s, http.MethodPost, "/api/v1/projects", "", body)
	if code != http.StatusCreated {
		t.Fatalf("status = %d, want 201\nbody: %v", code, out)
	}
	if out["id"] == "" {
		t.Error("no id in the response")
	}
	if out["name"] != "web" {
		t.Errorf("name = %v, want web", out["name"])
	}
	// The id is derived from the key: that is what makes it the
	// project's identity.
	if want := sign.IDFor(key.Public); out["id"] != want {
		t.Errorf("id = %v, want %v", out["id"], want)
	}
}

func TestCurrentProject(t *testing.T) {
	s, _ := newTestServer(t)
	project := newProject(t, s)

	code, out := do(t, s, http.MethodGet, "/api/v1/projects/current", project, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200\nbody: %v", code, out)
	}
	if out["system"] != true {
		t.Errorf("the first project should be the system project: %v", out)
	}
	if out["id"] == "" {
		t.Errorf("no id in the response: %v", out)
	}
}

func TestCurrentProject_没有签名(t *testing.T) {
	s, _ := newTestServer(t)

	code, out := do(t, s, http.MethodGet, "/api/v1/projects/current", "", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", code)
	}
	assertErrorCode(t, out, api.CodeInvalidSignature)
}

func TestCurrentProject_不认识的签名(t *testing.T) {
	s, _ := newTestServer(t)

	// A signature from a project the platform never saw.
	key, err := sign.Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	sig, err := sign.Sign(key, key.ID(), http.MethodGet, "/api/v1/projects/current", nil)
	if err != nil {
		t.Fatalf("sign the request: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/current", strings.NewReader(""))
	req.Header.Set("Authorization", sig.Header())
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("the response is not JSON: %v", err)
	}
	assertErrorCode(t, out, api.CodeUnknownProject)
}

func TestWhoami_前缀可选(t *testing.T) {
	s, _ := newTestServer(t)
	token := newProject(t, s)

	// Both the production-shaped endpoint and the short one work.
	for _, path := range []string{"/api/v1/projects/current", "/projects/current"} {
		code, out := do(t, s, http.MethodGet, path, token, "")
		if code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200\nbody: %v", path, code, out)
		}
	}
}

func TestListBoxes(t *testing.T) {
	s, _ := newTestServer(t)
	token := newProject(t, s)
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

// TestStartStopBox_手动启停 is the box going up and down by hand.
//
// The box is asleep, and somebody says it should be running: the platform
// puts it on a machine and tells that machine to boot it.
func TestStartStopBox_手动启停(t *testing.T) {
	s, _ := newTestServer(t)
	token := newProject(t, s)
	newFleet(t, s, token, "test")

	code, out := do(t, s, http.MethodPost, "/api/v1/boxes", token, `{"name":"web"}`)
	if code != http.StatusCreated {
		t.Fatalf("create box: status = %d, want 201\nbody: %v", code, out)
	}
	id, _ := out["id"].(string)
	if id == "" {
		t.Fatalf("no id in the response: %v", out)
	}

	// Put it to sleep.
	code, out = do(t, s, http.MethodPost, "/api/v1/boxes/"+id+"/stop", token, "")
	if code != http.StatusOK {
		t.Fatalf("stop box: status = %d, want 200\nbody: %v", code, out)
	}
	if out["state"] != api.BoxStateSuspend {
		t.Errorf("box = %v, want the state %q", out, api.BoxStateSuspend)
	}

	// And start it again.
	code, out = do(t, s, http.MethodPost, "/api/v1/boxes/"+id+"/start", token, "")
	if code != http.StatusOK {
		t.Fatalf("start box: status = %d, want 200\nbody: %v", code, out)
	}
	if out["state"] != api.BoxStateRunning {
		t.Errorf("box = %v, want the state %q", out, api.BoxStateRunning)
	}
}

// TestDeleteBox_别人的箱子删不了 is the isolation.
//
// A project is the unit of isolation: another project's box is not there,
// and the platform does not say whether it exists. A fleet does not change
// that — a box that sits on the machines of a fleet the caller may use is
// still somebody else's box.
func TestDeleteBox_别人的箱子删不了(t *testing.T) {
	s, _ := newTestServer(t)
	tokenA := newProject(t, s)
	tokenB := newProject(t, s)
	newFleet(t, s, tokenA, "test")

	code, out := do(t, s, http.MethodPost, "/api/v1/boxes", tokenA, `{"name":"web"}`)
	if code != http.StatusCreated {
		t.Fatalf("create box: status = %d, want 201\nbody: %v", code, out)
	}
	id, _ := out["id"].(string)

	code, _ = do(t, s, http.MethodDelete, "/api/v1/boxes/"+id, tokenB, "")
	if code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 — the box is not the caller's", code)
	}
}

// TestStartStopBox_别人的箱子不关 is a box that is not the caller's.
func TestStartStopBox_别人的箱子不关(t *testing.T) {
	s, _ := newTestServer(t)
	tokenA := newProject(t, s)
	tokenB := newProject(t, s)
	newFleet(t, s, tokenA, "test")

	code, out := do(t, s, http.MethodPost, "/api/v1/boxes", tokenA, `{"name":"web"}`)
	if code != http.StatusCreated {
		t.Fatalf("create box: status = %d, want 201\nbody: %v", code, out)
	}
	id, _ := out["id"].(string)

	code, _ = do(t, s, http.MethodPost, "/api/v1/boxes/"+id+"/stop", tokenB, "")
	if code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 — the box is not the caller's", code)
	}
}

func TestListBoxes_只列自己的(t *testing.T) {
	s, _ := newTestServer(t)
	tokenA := newProject(t, s)
	tokenB := newProject(t, s)
	newFleet(t, s, tokenA, "test")

	do(t, s, http.MethodPost, "/api/v1/boxes", tokenA, `{"name":"mine"}`)

	code, out := do(t, s, http.MethodGet, "/api/v1/boxes", tokenB, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	boxes, _ := out["boxes"].([]any)
	if len(boxes) != 0 {
		t.Errorf("got %d boxes, want 0 — a box belongs to one project", len(boxes))
	}
}

func TestListBoxes_需要签名(t *testing.T) {
	s, _ := newTestServer(t)

	code, _ := do(t, s, http.MethodGet, "/api/v1/boxes", "", "")
	if code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", code)
	}
}

func TestCreateBox(t *testing.T) {
	s, _ := newTestServer(t)
	token := newProject(t, s)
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
	token := newProject(t, s)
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

// TestCreateBox_重名 is a name being a label.
//
// A project may have two boxes with the same name: the id is what tells
// them apart, and the client asks for it when the name is not enough.
func TestCreateBox_重名(t *testing.T) {
	s, _ := newTestServer(t)
	token := newProject(t, s)
	newFleet(t, s, token, "test")

	_, first := do(t, s, http.MethodPost, "/api/v1/boxes", token, `{"name":"web"}`)

	code, out := do(t, s, http.MethodPost, "/api/v1/boxes", token, `{"name":"web"}`)
	if code != http.StatusCreated {
		t.Fatalf("status = %d, want 201\nbody: %v", code, out)
	}
	second, _ := out["id"].(string)
	if first["id"] == out["id"] {
		t.Errorf("the two boxes share the id %v", out["id"])
	}
	if second == "" {
		t.Errorf("no id in the response: %v", out)
	}
}

func TestCreateBox_缺少名字(t *testing.T) {
	s, _ := newTestServer(t)
	token := newProject(t, s)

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
	token := newProject(t, s)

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

	project := newProject(t, s)
	do(t, s, http.MethodGet, "/api/v1/projects/current", project, "")
	do(t, s, http.MethodGet, "/api/v1/projects/current", "", "")
	do(t, s, http.MethodGet, "/api/v1/nope", "", "")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d log lines, want 4:\n%s", len(lines), buf.String())
	}

	// The project request is the first line — it is a request too.
	if !strings.Contains(lines[0], "POST /api/v1/projects 201") {
		t.Errorf("line = %q, want the project request", lines[0])
	}

	// The successful request: who was asking, and what happened.
	if !strings.Contains(lines[1], "GET /api/v1/projects/current") {
		t.Errorf("line = %q, want the method and the path", lines[1])
	}
	if !strings.Contains(lines[1], " 200 ") {
		t.Errorf("line = %q, want the status 200", lines[1])
	}
	if !strings.Contains(lines[1], "user="+project) {
		t.Errorf("line = %q, want the project name %q", lines[1], project)
	}

	// The failed one: the error code and no user.
	if !strings.Contains(lines[2], " 401 ") {
		t.Errorf("line = %q, want the status 401", lines[2])
	}
	if !strings.Contains(lines[2], "err=invalid_signature") {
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
	code, out := do(t, s, http.MethodGet, "/api/v1/projects/current", "", "")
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

	project := newProject(t, s)
	code, _ := do(t, s, http.MethodGet, "/api/v1/projects/current", project, "")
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
