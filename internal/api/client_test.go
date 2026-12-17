package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitea.com/tnthub/tnt/internal/sign"
)

func TestCurrentProject_SendsTheSignature(t *testing.T) {
	var gotAuth, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"prj_1","name":"web","system":true}`))
	}))
	defer srv.Close()

	key, err := sign.Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	c := &Client{Endpoint: srv.URL, Project: key.ID(), Key: &key}
	project, err := c.CurrentProject(context.Background())
	if err != nil {
		t.Fatalf("CurrentProject failed: %v", err)
	}

	// The signature says which project, and it is the one the client
	// says it is.
	if !strings.HasPrefix(gotAuth, sign.Scheme+" Credential="+key.ID()) {
		t.Errorf("Authorization = %q, want a signature for %q", gotAuth, key.ID())
	}
	if gotPath != pathCurrentProject {
		t.Errorf("path = %q, want %q", gotPath, pathCurrentProject)
	}
	if !project.System {
		t.Error("the project should be the system project")
	}
}

func TestCurrentProject_NoKeyMeansNoAuthHeader(t *testing.T) {
	var hadAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, hadAuth = r.Header["Authorization"]
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := &Client{Endpoint: srv.URL}
	if _, err := c.CurrentProject(context.Background()); err != nil {
		t.Fatalf("CurrentProject failed: %v", err)
	}
	if hadAuth {
		t.Error("a client without a key should send no Authorization header")
	}
}

func TestCurrentProject_ParsesTheErrorEnvelope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":{"code":"invalid_signature","message":"signature rejected","request_id":"req_2f8a41"}}`))
	}))
	defer srv.Close()

	c := &Client{Endpoint: srv.URL}
	_, err := c.CurrentProject(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}

	apiErr, ok := err.(*APIError)
	if !ok {
		t.Fatalf("error type = %T, want *APIError", err)
	}
	if apiErr.Status != 401 {
		t.Errorf("Status = %d, want 401", apiErr.Status)
	}
	if apiErr.Code != "invalid_signature" {
		t.Errorf("Code = %q, want %q", apiErr.Code, "invalid_signature")
	}
	if apiErr.RequestID != "req_2f8a41" {
		t.Errorf("RequestID = %q, want %q", apiErr.RequestID, "req_2f8a41")
	}
	if !IsAuthError(err) {
		t.Error("IsAuthError should be true for a 401")
	}
}

func TestCurrentProject_KeepsTheStatusWhenTheEnvelopeIsBroken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte(`upstream is down`))
	}))
	defer srv.Close()

	c := &Client{Endpoint: srv.URL}
	_, err := c.CurrentProject(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}
	apiErr, ok := err.(*APIError)
	if !ok {
		t.Fatalf("error type = %T, want *APIError", err)
	}
	if apiErr.Status != http.StatusBadGateway {
		t.Errorf("Status = %d, want 502", apiErr.Status)
	}
	if apiErr.Message == "" {
		t.Error("a short plain-text body should be kept as the message")
	}
}

func TestCurrentProject_AnHTMLPageIsNotAMessage(t *testing.T) {
	// A proxy or a misrouted request answers with an HTML error page.
	// Dumping that into the CLI output buries the actual problem, so it
	// is dropped and only the status is reported.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte("<html>\n<head><title>404 Not Found</title></head>\n<body>nginx</body>\n</html>"))
	}))
	defer srv.Close()

	c := &Client{Endpoint: srv.URL}
	_, err := c.CurrentProject(context.Background())
	if err == nil {
		t.Fatal("expected an error")
	}
	apiErr, ok := err.(*APIError)
	if !ok {
		t.Fatalf("error type = %T, want *APIError", err)
	}
	if apiErr.Message != "" {
		t.Errorf("Message = %q, want the HTML body to be dropped", apiErr.Message)
	}
	if apiErr.Error() != "platform API returned 404" {
		t.Errorf("Error() = %q, want %q", apiErr.Error(), "platform API returned 404")
	}
}

func TestCreateProject(t *testing.T) {
	var gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"prj_9","name":"web"}`))
	}))
	defer srv.Close()

	key, err := sign.Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	c := &Client{Endpoint: srv.URL}
	project, err := c.CreateProject(context.Background(), "web", key.PublicKeyBase64())
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}
	if project.ID != "prj_9" {
		t.Errorf("ID = %q, want %q", project.ID, "prj_9")
	}
	if project.Name != "web" {
		t.Errorf("Name = %q, want web", project.Name)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotPath != pathProjects {
		t.Errorf("path = %q, want %q", gotPath, pathProjects)
	}
}

func TestCreateProject_AnEmptyIDIsAFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"id":""}`))
	}))
	defer srv.Close()

	c := &Client{Endpoint: srv.URL}
	if _, err := c.CreateProject(context.Background(), "web", "key"); err == nil {
		t.Fatal("expected an error for an empty id")
	}
}

func TestCreateBox(t *testing.T) {
	var gotMethod, gotPath, gotBody, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == pathListBlocks {
			// The project has its own rootfs block too; the default is the
			// public rootfs template.
			w.Write([]byte(`{"blocks":[` +
				`{"id":"blk_own","name":"rootfs","access":"owner"},` +
				`{"id":"blk_root","name":"rootfs","access":"public"}]}`))
			return
		}
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		buf := make([]byte, r.ContentLength)
		r.Body.Read(buf)
		gotBody = string(buf)
		w.Write([]byte(`{"id":"box_1","name":"web","state":"suspend"}`))
	}))
	defer srv.Close()

	c := signedClient(srv.URL)
	box, err := c.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotPath != pathCreateBox {
		t.Errorf("path = %q, want %q", gotPath, pathCreateBox)
	}
	if !strings.HasPrefix(gotAuth, sign.Scheme+" ") {
		t.Errorf("Authorization = %q, want a signature", gotAuth)
	}
	if !strings.Contains(gotBody, `"name":"web"`) || !strings.Contains(gotBody, `"from":"blk_root"`) {
		t.Errorf("body = %q, want the name and the resolved public rootfs id", gotBody)
	}
	if box.ID != "box_1" || box.Name != "web" || box.State != "suspend" {
		t.Errorf("box = %+v, want id=box_1 name=web state=suspend", box)
	}
}

func TestCreateBoxFromBlock(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, r.ContentLength)
		r.Body.Read(buf)
		gotBody = string(buf)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"box_1","name":"web","state":"waiting_capacity"}`))
	}))
	defer srv.Close()

	c := signedClient(srv.URL)
	box, err := c.CreateBoxFromBlock(context.Background(), "web", "blk_abc")
	if err != nil {
		t.Fatalf("CreateBoxFromBlock failed: %v", err)
	}
	if !strings.Contains(gotBody, `"name":"web"`) || !strings.Contains(gotBody, `"from":"blk_abc"`) {
		t.Errorf("body = %q, want name and from", gotBody)
	}
	if strings.Contains(gotBody, `"block"`) {
		t.Errorf("body = %q, must not carry block", gotBody)
	}
	if box.ID != "box_1" || box.Name != "web" {
		t.Errorf("box = %+v, want id=box_1 name=web", box)
	}
}

func TestListBoxes(t *testing.T) {
	var gotMethod, gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"boxes":[{"id":"box_1","name":"web","state":"suspend"}]}`))
	}))
	defer srv.Close()

	c := signedClient(srv.URL)
	boxes, err := c.ListBoxes(context.Background())
	if err != nil {
		t.Fatalf("ListBoxes failed: %v", err)
	}

	if gotMethod != http.MethodGet {
		t.Errorf("method = %q, want GET", gotMethod)
	}
	if gotPath != pathListBoxes {
		t.Errorf("path = %q, want %q", gotPath, pathListBoxes)
	}
	if !strings.HasPrefix(gotAuth, sign.Scheme+" ") {
		t.Errorf("Authorization = %q, want a signature", gotAuth)
	}
	if len(boxes) != 1 {
		t.Fatalf("got %d boxes, want 1", len(boxes))
	}
	if boxes[0].ID != "box_1" || boxes[0].Name != "web" || boxes[0].State != "suspend" {
		t.Errorf("box = %+v, want id=box_1 name=web state=suspend", boxes[0])
	}
}

func TestListBoxes_AcceptsSeveralResponseShapes(t *testing.T) {
	// The platform response shape is provisional, so the client accepts
	// a bare array and an envelope.
	cases := []struct {
		name string
		body string
		want int
	}{
		{"数组", `[{"id":"box_1","name":"web","state":"suspend"}]`, 1},
		{"boxes 信封", `{"boxes":[{"id":"box_1","name":"web","state":"suspend"}]}`, 1},
		{"items 信封", `{"items":[{"id":"box_1","name":"web","state":"suspend"}]}`, 1},
		{"空数组", `[]`, 0},
		{"空信封", `{"boxes":[]}`, 0},
		{"空响应", ``, 0},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(c.body))
			}))
			defer srv.Close()

			client := &Client{Endpoint: srv.URL}
			boxes, err := client.ListBoxes(context.Background())
			if err != nil {
				t.Fatalf("ListBoxes failed: %v", err)
			}
			if len(boxes) != c.want {
				t.Errorf("got %d boxes, want %d", len(boxes), c.want)
			}
			// Never nil — the JSON output would be "null" instead of "[]".
			if boxes == nil {
				t.Error("the list must not be nil")
			}
		})
	}
}

// signedClient returns a client that signs its requests, the way the real
// one does.
func signedClient(endpoint string) *Client {
	key, err := sign.Generate()
	if err != nil {
		panic(err)
	}
	return &Client{Endpoint: endpoint, Project: key.ID(), Key: &key}
}
