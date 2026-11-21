package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWhoami_带Bearer认证(t *testing.T) {
	var gotAuth, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"u_1","login":"joshua","email":"joshua@example.com"}`))
	}))
	defer srv.Close()

	c := &Client{Endpoint: srv.URL, Token: "tok-123"}
	user, err := c.Whoami(context.Background())
	if err != nil {
		t.Fatalf("Whoami failed: %v", err)
	}

	if gotAuth != "Bearer tok-123" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "Bearer tok-123")
	}
	if gotPath != pathWhoami {
		t.Errorf("path = %q, want %q", gotPath, pathWhoami)
	}
	if user.Login != "joshua" {
		t.Errorf("Login = %q, want %q", user.Login, "joshua")
	}
}

func TestWhoami_没Token时不发认证头(t *testing.T) {
	var hadAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, hadAuth = r.Header["Authorization"]
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := &Client{Endpoint: srv.URL}
	if _, err := c.Whoami(context.Background()); err != nil {
		t.Fatalf("Whoami failed: %v", err)
	}
	if hadAuth {
		t.Error("no token should mean no Authorization header")
	}
}

func TestWhoami_解析错误信封(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":{"code":"invalid_token","message":"token rejected","request_id":"req_2f8a41"}}`))
	}))
	defer srv.Close()

	c := &Client{Endpoint: srv.URL, Token: "bad"}
	_, err := c.Whoami(context.Background())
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
	if apiErr.Code != "invalid_token" {
		t.Errorf("Code = %q, want %q", apiErr.Code, "invalid_token")
	}
	if apiErr.RequestID != "req_2f8a41" {
		t.Errorf("RequestID = %q, want %q", apiErr.RequestID, "req_2f8a41")
	}
	if !IsAuthError(err) {
		t.Error("IsAuthError should be true for a 401")
	}
}

func TestWhoami_信封解不开时保留状态码(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte(`upstream is down`))
	}))
	defer srv.Close()

	c := &Client{Endpoint: srv.URL}
	_, err := c.Whoami(context.Background())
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

func TestWhoami_HTML错误页不进消息(t *testing.T) {
	// A proxy or a misrouted request answers with an HTML error page.
	// Dumping that into the CLI output buries the actual problem, so it
	// is dropped and only the status is reported.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte("<html>\n<head><title>404 Not Found</title></head>\n<body>nginx</body>\n</html>"))
	}))
	defer srv.Close()

	c := &Client{Endpoint: srv.URL}
	_, err := c.Whoami(context.Background())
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

func TestCreateToken(t *testing.T) {
	var gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"token":"tok_new","user":{"id":"u_9","login":"newuser"}}`))
	}))
	defer srv.Close()

	c := &Client{Endpoint: srv.URL}
	tok, err := c.CreateToken(context.Background())
	if err != nil {
		t.Fatalf("CreateToken failed: %v", err)
	}
	if tok.Token != "tok_new" {
		t.Errorf("Token = %q, want %q", tok.Token, "tok_new")
	}
	if tok.User.Login != "newuser" {
		t.Errorf("User.Login = %q, want %q", tok.User.Login, "newuser")
	}
	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotPath != pathCreateToken {
		t.Errorf("path = %q, want %q", gotPath, pathCreateToken)
	}
}

func TestCreateToken_空token算失败(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"token":""}`))
	}))
	defer srv.Close()

	c := &Client{Endpoint: srv.URL}
	if _, err := c.CreateToken(context.Background()); err == nil {
		t.Fatal("expected an error for an empty token")
	}
}

func TestCreateBox(t *testing.T) {
	var gotMethod, gotPath, gotBody, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		buf := make([]byte, r.ContentLength)
		r.Body.Read(buf)
		gotBody = string(buf)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"box_1","name":"web","state":"suspend"}`))
	}))
	defer srv.Close()

	c := &Client{Endpoint: srv.URL, Token: "tok-123"}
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
	if gotAuth != "Bearer tok-123" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "Bearer tok-123")
	}
	if !strings.Contains(gotBody, `"name":"web"`) {
		t.Errorf("body = %q, want it to carry the name", gotBody)
	}
	if box.ID != "box_1" || box.Name != "web" || box.State != "suspend" {
		t.Errorf("box = %+v, want id=box_1 name=web state=suspend", box)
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

	c := &Client{Endpoint: srv.URL, Token: "tok-123"}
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
	if gotAuth != "Bearer tok-123" {
		t.Errorf("Authorization = %q, want %q", gotAuth, "Bearer tok-123")
	}
	if len(boxes) != 1 {
		t.Fatalf("got %d boxes, want 1", len(boxes))
	}
	if boxes[0].ID != "box_1" || boxes[0].Name != "web" || boxes[0].State != "suspend" {
		t.Errorf("box = %+v, want id=box_1 name=web state=suspend", boxes[0])
	}
}

func TestListBoxes_接受多种响应形状(t *testing.T) {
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
