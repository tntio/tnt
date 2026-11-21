package main_test

// The spec and the server have to agree.
//
// A spec that describes an API nobody serves is worse than no spec: it is
// a promise the code does not keep. So this test drives the **real**
// server through every operation the spec lists and checks three things:
//
//  1. the server really serves that path (not a 404 "no such endpoint")
//  2. it answers with the status the spec promises
//  3. the answer has the shape the spec describes — the fields it requires
//     are there, and it does not carry fields the spec does not know
//
// And the other way round: every path the platform serves is in the spec.
// A route the server has but the spec does not is a route nobody can write
// a client for.

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/node"
	"tnthub.com/tnt/internal/pki"
	"tnthub.com/tnt/internal/platform"
	"tnthub.com/tnt/internal/sandbox"
)

// specDoc is the part of the OpenAPI document this test reads.
type specDoc struct {
	OpenAPI string `yaml:"openapi"`
	Info    struct {
		Title   string `yaml:"title"`
		Version string `yaml:"version"`
	} `yaml:"info"`
	Paths      map[string]map[string]specOp `yaml:"paths"`
	Components struct {
		Schemas map[string]specSchema `yaml:"schemas"`
	} `yaml:"components"`
}

// specOp is one operation.
type specOp struct {
	OperationID string                  `yaml:"operationId"`
	Summary     string                  `yaml:"summary"`
	Responses   map[string]specResponse `yaml:"responses"`
}

// specResponse is one answer.
type specResponse struct {
	Description string               `yaml:"description"`
	Content     map[string]specMedia `yaml:"content"`
}

// specMedia is one media type of an answer.
type specMedia struct {
	Schema specSchema `yaml:"schema"`
}

// specSchema is the part of a schema this test reads.
type specSchema struct {
	Ref        string                `yaml:"$ref"`
	Type       string                `yaml:"type"`
	Required   []string              `yaml:"required"`
	Properties map[string]specSchema `yaml:"properties"`
}

// serverRoutes is every path the platform serves.
//
// It is written out here on purpose: it is the list the spec has to cover.
var serverRoutes = []string{
	"GET /healthz",
	"POST /auth/tokens",
	"GET /auth/whoami",
	"POST /auth/certificates",
	"DELETE /auth/certificates",
	"GET /boxes",
	"POST /boxes",
	"DELETE /boxes/{name}",
	"GET /fleets",
	"POST /fleets",
	"GET /fleets/{name}",
	"PATCH /fleets/{name}",
	"DELETE /fleets/{name}",
	"GET /fleets/{name}/members",
	"POST /fleets/{name}/members",
	"DELETE /fleets/{name}/members/{id}",
	"GET /fleets/{name}/nodes",
	"POST /fleets/{name}/nodes",
	"DELETE /fleets/{name}/nodes/{id}",
	"GET /boxes/{name}/publishes",
	"POST /boxes/{name}/publishes",
	"DELETE /boxes/{name}/publishes/{id}",
	"GET /boxes/{name}/events",
	"GET /boxes/{name}/connections",
	"GET /nodes/connect",
}

// op is one operation to exercise.
type op struct {
	method string
	path   string
	// want is the status the spec promises. Zero means "only check that
	// the route exists" — a WebSocket upgrade cannot be checked with a
	// plain GET.
	want int
	// run makes the request.
	run func(t *testing.T, base, token string) (int, []byte)
}

func TestOpenAPI和服务器对得上(t *testing.T) {
	doc := loadSpec(t)

	// The platform, running for real, over real HTTP, out of a local
	// state file.
	statePath := filepath.Join(t.TempDir(), "state.json")
	srv := platform.NewLocalServer(statePath)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	base := ts.URL + platform.APIPrefix

	// The gateway: the machines publish their ports there, and the
	// platform tells them where it is.
	gw, err := platform.NewGatewayAt(statePath)
	if err != nil {
		t.Fatalf("NewGatewayAt failed: %v", err)
	}
	gwLn, err := gw.Listen(platform.LoopbackAddr)
	if err != nil {
		t.Fatalf("the gateway does not listen: %v", err)
	}
	defer gwLn.Close()
	gwCtx, stopGateway := context.WithCancel(context.Background())
	defer stopGateway()
	go gw.Serve(gwCtx, gwLn)
	srv.SetGatewayAddr(gwLn.Addr().String())

	// The token the platform hands out, used by everything after it.
	token := ""
	// The publish the platform opened, used by the delete below.
	publishID := ""
	// The account and the machine the platform registered, used by the
	// deletes below.
	selfID := ""
	nodeID := ""

	ops := []op{
		{
			method: "GET", path: "/healthz", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodGet, base+"/healthz", "", nil)
			},
		},
		{
			method: "POST", path: "/auth/tokens", want: 201,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodPost, base+"/auth/tokens", "", nil)
			},
		},
		{
			method: "GET", path: "/auth/whoami", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodGet, base+"/auth/whoami", token, nil)
			},
		},
		{
			method: "POST", path: "/auth/certificates", want: 201,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodPost, base+"/auth/certificates", token, nil)
			},
		},
		{
			method: "POST", path: "/fleets", want: 201,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodPost, base+"/fleets", token, map[string]string{"name": "team"})
			},
		},
		{
			method: "GET", path: "/fleets", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodGet, base+"/fleets", token, nil)
			},
		},
		{
			method: "GET", path: "/fleets/{name}", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodGet, base+"/fleets/team", token, nil)
			},
		},
		{
			// Public is a property of the fleet, so it is a PATCH on the
			// fleet itself — there is no `join` verb.
			method: "PATCH", path: "/fleets/{name}", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodPatch, base+"/fleets/team", token, map[string]bool{"public": true})
			},
		},
		{
			method: "POST", path: "/fleets/{name}/members", want: 201,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodPost, base+"/fleets/team/members", token, map[string]string{"account": ""})
			},
		},
		{
			method: "GET", path: "/fleets/{name}/members", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodGet, base+"/fleets/team/members", token, nil)
			},
		},
		{
			method: "POST", path: "/fleets/{name}/nodes", want: 201,
			run: func(t *testing.T, base, token string) (int, []byte) {
				status, body := request(t, http.MethodPost, base+"/fleets/team/nodes", token, map[string]string{"host": "web-01"})
				if status == http.StatusCreated {
					// The record is not the machine: the machine is
					// the connection. Start the real one, so the
					// publish below has somewhere to go.
					startNode(t, base, token, "team", "web-01")
				}
				return status, body
			},
		},
		{
			method: "GET", path: "/fleets/{name}/nodes", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodGet, base+"/fleets/team/nodes", token, nil)
			},
		},
		{
			method: "POST", path: "/boxes", want: 201,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodPost, base+"/boxes", token, map[string]string{"name": "web"})
			},
		},
		{
			method: "GET", path: "/boxes", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodGet, base+"/boxes", token, nil)
			},
		},

		{
			// The control channel is a WebSocket upgrade: a plain GET
			// is not a handshake, so only the route is checked here.
			method: "GET", path: "/nodes/connect", want: 0,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodGet, base+"/nodes/connect", token, nil)
			},
		},
		{
			method: "POST", path: "/boxes/{name}/publishes", want: 201,
			run: func(t *testing.T, base, token string) (int, []byte) {
				// The machine's connection is a moment behind the
				// record, so the publish is retried while it settles.
				deadline := time.Now().Add(5 * time.Second)
				for {
					status, body := request(t, http.MethodPost, base+"/boxes/web/publishes", token, map[string]any{
						"port": 22,
					})
					if status != http.StatusConflict || time.Now().After(deadline) {
						return status, body
					}
					time.Sleep(20 * time.Millisecond)
				}
			},
		},
		{
			method: "GET", path: "/boxes/{name}/publishes", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodGet, base+"/boxes/web/publishes", token, nil)
			},
		},
		{
			method: "GET", path: "/boxes/{name}/events", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodGet, base+"/boxes/web/events", token, nil)
			},
		},
		{
			// The connections are the gateway's picture of who is in
			// the box right now. Nobody is, in this test.
			method: "GET", path: "/boxes/{name}/connections", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodGet, base+"/boxes/web/connections", token, nil)
			},
		},
		{
			method: "DELETE", path: "/boxes/{name}/publishes/{id}", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodDelete, base+"/boxes/web/publishes/"+publishID, token, nil)
			},
		},
		{
			method: "DELETE", path: "/boxes/{name}", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodDelete, base+"/boxes/web", token, nil)
			},
		},
		{
			method: "DELETE", path: "/fleets/{name}/nodes/{id}", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodDelete, base+"/fleets/team/nodes/"+nodeID, token, nil)
			},
		},
		{
			method: "DELETE", path: "/fleets/{name}/members/{id}", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodDelete, base+"/fleets/team/members/"+selfID, token, nil)
			},
		},
		{
			method: "DELETE", path: "/fleets/{name}", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodDelete, base+"/fleets/team", token, nil)
			},
		},
		{
			// Last, like logging out: everything above may have issued
			// certificates, and this is where they stop counting.
			method: "DELETE", path: "/auth/certificates", want: 200,
			run: func(t *testing.T, base, token string) (int, []byte) {
				return request(t, http.MethodDelete, base+"/auth/certificates", token, nil)
			},
		},
	}

	for _, o := range ops {
		sop, ok := doc.op(o.method, o.path)
		if !ok {
			t.Errorf("spec 里没有 %s %s", o.method, o.path)
			continue
		}
		if sop.OperationID == "" {
			t.Errorf("spec 里的 %s %s 没有 operationId", o.method, o.path)
		}
		if sop.Summary == "" {
			t.Errorf("spec 里的 %s %s 没有 summary", o.method, o.path)
		}
		if o.want != 0 {
			if _, ok := sop.Responses[strconv.Itoa(o.want)]; !ok {
				t.Errorf("spec 里的 %s %s 没有写 %d 的回答", o.method, o.path, o.want)
			}
		}

		status, body := o.run(t, base, token)
		if o.want == 0 {
			// Only the route: a WebSocket upgrade is not a plain GET.
			if isNoSuchEndpoint(body) {
				t.Errorf("%s %s 没有这个路由：%s", o.method, o.path, body)
			}
			continue
		}
		if status != o.want {
			t.Errorf("%s %s 回答了 %d，spec 说 %d：%s", o.method, o.path, status, o.want, body)
			continue
		}

		// The account behind the token — the member delete needs it.
		if o.path == "/auth/whoami" {
			var user struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(body, &user); err != nil {
				t.Fatalf("解析 whoami 失败: %v\n%s", err, body)
			}
			selfID = user.ID
		}

		// The machine the platform just registered — the delete below
		// needs its id, not its host name.
		if o.method == "POST" && o.path == "/fleets/{name}/nodes" {
			var node struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(body, &node); err != nil {
				t.Fatalf("解析 node 失败: %v\n%s", err, body)
			}
			nodeID = node.ID
		}

		// The publish the platform just opened — the delete below needs
		// its id.
		if o.method == http.MethodPost && o.path == "/boxes/{name}/publishes" {
			var opened struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(body, &opened); err != nil {
				t.Fatalf("解析 publish 失败: %v\n%s", err, body)
			}
			publishID = opened.ID
			if publishID == "" {
				t.Fatal("平台没有给出 publish 的 id")
			}
		}

		// The token the platform just issued — everything after it
		// needs one.
		if o.path == "/auth/tokens" {
			var issued struct {
				Token string `json:"token"`
			}
			if err := json.Unmarshal(body, &issued); err != nil {
				t.Fatalf("解析 token 失败: %v\n%s", err, body)
			}
			token = issued.Token
			if token == "" {
				t.Fatal("平台没有给出 token")
			}
		}

		checkShape(t, doc, o, body)
	}

	// The other way round: every path the platform serves is in the spec.
	for _, route := range serverRoutes {
		parts := strings.SplitN(route, " ", 2)
		if len(parts) != 2 {
			t.Fatalf("路由写得不对: %q", route)
		}
		if _, ok := doc.op(parts[0], parts[1]); !ok {
			t.Errorf("平台有 %s，spec 里没有", route)
		}
	}
}

// op returns the operation the spec gives for a method and a path.
//
// The spec writes the method in lower case — `get:`, `post:` — so the
// lookup does too.
func (d specDoc) op(method, path string) (specOp, bool) {
	byMethod, ok := d.Paths[path]
	if !ok {
		return specOp{}, false
	}
	sop, ok := byMethod[strings.ToLower(method)]
	return sop, ok
}

// startNode starts a real machine on the control channel, so the publish
// operations have something to publish.
func startNode(t *testing.T, base, token, fleet, host string) {
	t.Helper()

	url, err := node.ControlURL(base)
	if err != nil {
		t.Fatalf("the control URL: %v", err)
	}

	platformClient := &api.Client{Endpoint: base, Token: token}

	publisher := node.NewPublisher(func(ctx context.Context) (*tls.Config, error) {
		issued, err := platformClient.IssueCertificate(ctx)
		if err != nil {
			return nil, err
		}
		return pki.ClientConfig(
			[]byte(issued.Certificate),
			[]byte(issued.PrivateKey),
			[]byte(issued.CA),
		)
	})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	client := &node.Client{
		URL:       url,
		Token:     token,
		Publisher: publisher,
		// The stand-in sandbox stands in for the containers: this test
		// is about the platform's HTTP surface, not about podman.
		Sandbox: sandbox.NewStub(),
		Fleet:   fleet,
		Host:    host,
	}
	t.Cleanup(client.Close)
	go client.Run(ctx)
}

// isNoSuchEndpoint reports whether the platform said the route does not
// exist.
func isNoSuchEndpoint(body []byte) bool {
	return strings.Contains(string(body), "no such endpoint")
}

// loadSpec reads api/openapi.yaml.
func loadSpec(t *testing.T) specDoc {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join("api", "openapi.yaml"))
	if err != nil {
		t.Fatalf("读 spec 失败: %v", err)
	}

	var doc specDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("解析 spec 失败: %v", err)
	}

	if !strings.HasPrefix(doc.OpenAPI, "3.") {
		t.Errorf("spec 的版本是 %q，不是 OpenAPI 3", doc.OpenAPI)
	}
	if doc.Info.Title == "" {
		t.Error("spec 没有标题")
	}
	if doc.Info.Version == "" {
		t.Error("spec 没有版本号")
	}
	if len(doc.Paths) == 0 {
		t.Fatal("spec 里没有路径")
	}
	return doc
}

// checkShape checks the answer against the schema the spec gives it.
func checkShape(t *testing.T, doc specDoc, o op, body []byte) {
	t.Helper()

	sop, ok := doc.op(o.method, o.path)
	if !ok {
		return
	}
	resp, ok := sop.Responses[strconv.Itoa(o.want)]
	if !ok {
		return
	}
	media, ok := resp.Content["application/json"]
	if !ok {
		return
	}

	sch := media.Schema
	if sch.Ref != "" {
		name := strings.TrimPrefix(sch.Ref, "#/components/schemas/")
		resolved, ok := doc.Components.Schemas[name]
		if !ok {
			t.Errorf("spec 里的 %s %s 指向了没有的 schema %q", o.method, o.path, sch.Ref)
			return
		}
		sch = resolved
	}
	if sch.Type != "object" {
		return
	}

	var got map[string]json.RawMessage
	if err := json.Unmarshal(body, &got); err != nil {
		t.Errorf("%s %s 的回答不是 JSON 对象: %v\n%s", o.method, o.path, err, body)
		return
	}

	for _, field := range sch.Required {
		if _, ok := got[field]; !ok {
			t.Errorf("%s %s 的回答里没有 %q", o.method, o.path, field)
		}
	}
	for field := range got {
		if _, ok := sch.Properties[field]; !ok {
			t.Errorf("%s %s 的回答里有 spec 没写的字段 %q", o.method, o.path, field)
		}
	}
}

// request makes one request and returns the status and the body.
func request(t *testing.T, method, url, token string, body any) (int, []byte) {
	t.Helper()

	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("编码请求失败: %v", err)
		}
		reader = bytes.NewReader(raw)
	}

	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("建请求失败: %v", err)
	}
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s 失败: %v", method, url, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读回答失败: %v", err)
	}
	return resp.StatusCode, raw
}
