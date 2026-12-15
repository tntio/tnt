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
	"database/sql"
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

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/node"
	"gitea.com/tnthub/tnt/internal/pki"
	"gitea.com/tnthub/tnt/internal/platform"
	"gitea.com/tnthub/tnt/internal/sandbox"
	"gitea.com/tnthub/tnt/internal/sign"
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
	"POST /projects",
	"GET /projects/current",
	"DELETE /projects/{id}",
	"POST /projects/{id}/key",
	"POST /projects/{id}/certificates",
	"DELETE /projects/{id}/certificates",
	"GET /boxes",
	"POST /boxes",
	"DELETE /boxes/{id}",
	"POST /boxes/{id}/start",
	"POST /boxes/{id}/stop",
	"GET /fleets",
	"POST /fleets",
	"GET /fleets/{id}",
	"PATCH /fleets/{id}",
	"DELETE /fleets/{id}",
	"GET /fleets/{id}/members",
	"POST /fleets/{id}/members",
	"DELETE /fleets/{id}/members/{id}",
	"GET /fleets/{id}/nodes",
	"POST /fleets/{id}/nodes",
	"DELETE /fleets/{id}/nodes/{id}",
	"GET /boxes/{id}/publishes",
	"POST /boxes/{id}/publishes",
	"DELETE /boxes/{id}/publishes/{id}",
	"GET /boxes/{id}/events",
	"GET /boxes/{id}/connections",
	"GET /blocks",
	"POST /blocks",
	"GET /blocks/{id}",
	"PATCH /blocks/{id}",
	"DELETE /blocks/{id}",
	"POST /blocks/{id}/fork",
	"POST /blocks/{id}/claim",
	"POST /blocks/{id}/heartbeat",
	"POST /blocks/{id}/open",
	"POST /blocks/{id}/stage",
	"POST /blocks/{id}/commit",
	"POST /blocks/{id}/release",
	"POST /blocks/{id}/fail",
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
	run func(t *testing.T, base string, project *testKey) (int, []byte)
}

func TestOpenAPIMatchesTheServer(t *testing.T) {
	doc := loadSpec(t)

	// The platform, running for real, over real HTTP, out of a local
	// database.
	statePath := filepath.Join(t.TempDir(), "state.db")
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

	// The project the platform handed out, used by everything after it.
	var project *testKey
	// rotated is the key a rotation leaves behind.
	var rotated *testKey
	// The publish the platform opened, used by the delete below.
	publishID := ""
	// The fleet and the box the platform made: the API takes ids, so
	// the paths below name them by id.
	fleetID := ""
	boxID := ""
	// The project and the machine the platform registered, used by the
	// deletes below.
	selfID := ""
	projectID := ""
	nodeID := ""
	// Blocks: the rootfs is seeded as a public block so boxes without
	// --block have a root; the other block is exercised by the calls.
	rootfsBlockID := ""
	dataBlockID := ""
	forkBlockID := ""
	blockTicket := ""

	ops := []op{
		{
			method: "GET", path: "/healthz", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodGet, base+"/healthz", nil, nil)
			},
		},
		{
			method: "POST", path: "/projects", want: 201,
			run: func(t *testing.T, base string, _ *testKey) (int, []byte) {
				key, err := sign.Generate()
				if err != nil {
					t.Fatalf("生成密钥失败: %v", err)
				}
				status, body := request(t, http.MethodPost, base+"/projects", nil, map[string]string{
					"name":       "web",
					"public_key": key.PublicKeyBase64(),
				})
				if status == http.StatusCreated {
					// Everything after this signs with the key the
					// platform just took.
					var created struct {
						ID string `json:"id"`
					}
					if err := json.Unmarshal(body, &created); err != nil {
						t.Fatalf("解析 project 失败: %v\n%s", err, body)
					}
					project = &testKey{id: created.ID, key: key}
					seedOpenAPIRootfs(t, statePath, created.ID)
				}
				return status, body
			},
		},
		{
			method: "GET", path: "/projects/current", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodGet, base+"/projects/current", project, nil)
			},
		},
		{
			method: "POST", path: "/projects/{id}/key", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				// The old key signs this one; the new one takes over
				// afterwards.
				key, err := sign.Generate()
				if err != nil {
					t.Fatalf("生成密钥失败: %v", err)
				}
				status, body := request(t, http.MethodPost, base+"/projects/"+projectID+"/key", project, map[string]string{
					"public_key": key.PublicKeyBase64(),
				})
				if status == http.StatusOK {
					// The old key stops working: the rest of the
					// test signs with the new one. The id stays.
					rotated = &testKey{id: project.id, key: key}
				}
				return status, body
			},
		},
		{
			method: "POST", path: "/projects/{id}/certificates", want: 201,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodPost, base+"/projects/"+projectID+"/certificates", project, nil)
			},
		},
		{
			method: "POST", path: "/blocks", want: 201,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				status, body := request(t, http.MethodPost, base+"/blocks", project, map[string]string{"name": "rootfs"})
				if status == http.StatusCreated {
					var made struct {
						ID string `json:"id"`
					}
					if err := json.Unmarshal(body, &made); err == nil {
						rootfsBlockID = made.ID
					}
				}
				return status, body
			},
		},
		{
			method: "PATCH", path: "/blocks/{id}", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				status, body := request(t, http.MethodPatch, base+"/blocks/"+rootfsBlockID, project, map[string]bool{"public": true})
				if status == http.StatusOK {
					seedOpenAPIHead(t, statePath, rootfsBlockID)
				}
				return status, body
			},
		},
		{
			method: "POST", path: "/blocks", want: 201,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				status, body := request(t, http.MethodPost, base+"/blocks", project, map[string]string{"name": "data"})
				if status == http.StatusCreated {
					var made struct {
						ID string `json:"id"`
					}
					if err := json.Unmarshal(body, &made); err == nil {
						dataBlockID = made.ID
					}
				}
				return status, body
			},
		},
		{
			method: "GET", path: "/blocks", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodGet, base+"/blocks", project, nil)
			},
		},
		{
			method: "GET", path: "/blocks/{id}", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodGet, base+"/blocks/"+dataBlockID, project, nil)
			},
		},
		{
			method: "POST", path: "/blocks/{id}/fork", want: 201,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				status, body := request(t, http.MethodPost, base+"/blocks/"+dataBlockID+"/fork", project, map[string]string{"name": "forked"})
				if status == http.StatusCreated {
					var made struct {
						ID string `json:"id"`
					}
					if err := json.Unmarshal(body, &made); err == nil {
						forkBlockID = made.ID
					}
				}
				return status, body
			},
		},
		{
			method: "POST", path: "/blocks/{id}/claim", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				status, body := request(t, http.MethodPost, base+"/blocks/"+dataBlockID+"/claim", project, map[string]string{"writer": "w-test"})
				if status == http.StatusOK {
					var lease struct {
						Ticket string `json:"ticket"`
					}
					if err := json.Unmarshal(body, &lease); err == nil {
						blockTicket = lease.Ticket
					}
				}
				return status, body
			},
		},
		{
			method: "POST", path: "/blocks/{id}/heartbeat", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodPost, base+"/blocks/"+dataBlockID+"/heartbeat", project, map[string]string{"writer": "w-test", "ticket": blockTicket})
			},
		},
		{
			method: "POST", path: "/blocks/{id}/open", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodPost, base+"/blocks/"+dataBlockID+"/open", project, map[string]string{"writer": "w-test", "ticket": blockTicket})
			},
		},
		{
			method: "POST", path: "/blocks/{id}/stage", want: 503,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodPost, base+"/blocks/"+dataBlockID+"/stage", project, map[string]any{
					"writer": "w-test", "ticket": blockTicket, "objects": []map[string]any{{"key": "blocks/x/p/y.pack", "size": 1}},
				})
			},
		},
		{
			method: "POST", path: "/blocks/{id}/commit", want: 503,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodPost, base+"/blocks/"+dataBlockID+"/commit", project, map[string]any{
					"writer": "w-test", "ticket": blockTicket, "expected_head": "", "manifest_key": "blocks/x/p/y.manifest", "manifest_size": 1, "manifest_sha256": "",
				})
			},
		},
		{
			method: "POST", path: "/blocks/{id}/release", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodPost, base+"/blocks/"+dataBlockID+"/release", project, map[string]string{"writer": "w-test", "ticket": blockTicket})
			},
		},
		{
			method: "POST", path: "/blocks/{id}/fail", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodPost, base+"/blocks/"+dataBlockID+"/fail", project, map[string]string{"writer": "w-test", "ticket": blockTicket})
			},
		},
		{
			method: "DELETE", path: "/blocks/{id}", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodDelete, base+"/blocks/"+forkBlockID, project, nil)
			},
		},
		{
			method: "DELETE", path: "/blocks/{id}", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodDelete, base+"/blocks/"+dataBlockID, project, nil)
			},
		},
		{
			method: "POST", path: "/fleets", want: 201,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodPost, base+"/fleets", project, map[string]string{"name": "team"})
			},
		},
		{
			method: "GET", path: "/fleets", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodGet, base+"/fleets", project, nil)
			},
		},
		{
			method: "GET", path: "/fleets/{id}", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodGet, base+"/fleets/"+fleetID, project, nil)
			},
		},
		{
			// Public is a property of the fleet, so it is a PATCH on the
			// fleet itself — there is no `join` verb.
			method: "PATCH", path: "/fleets/{id}", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodPatch, base+"/fleets/"+fleetID, project, map[string]bool{"public": true})
			},
		},
		{
			method: "POST", path: "/fleets/{id}/members", want: 201,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodPost, base+"/fleets/"+fleetID+"/members", project, map[string]string{"account": ""})
			},
		},
		{
			method: "GET", path: "/fleets/{id}/members", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodGet, base+"/fleets/"+fleetID+"/members", project, nil)
			},
		},
		{
			method: "POST", path: "/fleets/{id}/nodes", want: 201,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				status, body := request(t, http.MethodPost, base+"/fleets/"+fleetID+"/nodes", project, map[string]string{"host": "web-01"})
				if status == http.StatusCreated {
					// The record is not the machine: the machine is
					// the connection. Start the real one, so the
					// publish below has somewhere to go.
					startNode(t, base, project, "team", "web-01")
				}
				return status, body
			},
		},
		{
			method: "GET", path: "/fleets/{id}/nodes", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodGet, base+"/fleets/"+fleetID+"/nodes", project, nil)
			},
		},
		{
			method: "POST", path: "/boxes", want: 201,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodPost, base+"/boxes", project, map[string]string{"name": "web"})
			},
		},
		{
			method: "GET", path: "/boxes", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodGet, base+"/boxes", project, nil)
			},
		},
		{
			// The box is put to sleep and started again by hand.
			method: "POST", path: "/boxes/{id}/stop", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodPost, base+"/boxes/"+boxID+"/stop", project, nil)
			},
		},
		{
			method: "POST", path: "/boxes/{id}/start", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodPost, base+"/boxes/"+boxID+"/start", project, nil)
			},
		},

		{
			// The control channel is a WebSocket upgrade: a plain GET
			// is not a handshake, so only the route is checked here.
			method: "GET", path: "/nodes/connect", want: 0,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodGet, base+"/nodes/connect", project, nil)
			},
		},
		{
			method: "POST", path: "/boxes/{id}/publishes", want: 201,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				// The machine's connection is a moment behind the
				// record, so the publish is retried while it settles.
				deadline := time.Now().Add(5 * time.Second)
				for {
					status, body := request(t, http.MethodPost, base+"/boxes/"+boxID+"/publishes", project, map[string]any{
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
			method: "GET", path: "/boxes/{id}/publishes", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodGet, base+"/boxes/"+boxID+"/publishes", project, nil)
			},
		},
		{
			method: "GET", path: "/boxes/{id}/events", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodGet, base+"/boxes/"+boxID+"/events", project, nil)
			},
		},
		{
			// The connections are the gateway's picture of who is in
			// the box right now. Nobody is, in this test.
			method: "GET", path: "/boxes/{id}/connections", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodGet, base+"/boxes/"+boxID+"/connections", project, nil)
			},
		},
		{
			method: "DELETE", path: "/boxes/{id}/publishes/{id}", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodDelete, base+"/boxes/"+boxID+"/publishes/"+publishID, project, nil)
			},
		},
		{
			method: "DELETE", path: "/boxes/{id}", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodDelete, base+"/boxes/"+boxID, project, nil)
			},
		},
		{
			method: "DELETE", path: "/fleets/{id}/nodes/{id}", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodDelete, base+"/fleets/"+fleetID+"/nodes/"+nodeID, project, nil)
			},
		},
		{
			method: "DELETE", path: "/fleets/{id}/members/{id}", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodDelete, base+"/fleets/"+fleetID+"/members/"+selfID, project, nil)
			},
		},
		{
			method: "DELETE", path: "/fleets/{id}", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodDelete, base+"/fleets/"+fleetID, project, nil)
			},
		},
		{
			// Last, like forgetting: everything above may have issued
			// certificates, and this is where they stop counting.
			method: "DELETE", path: "/projects/{id}/certificates", want: 200,
			run: func(t *testing.T, base string, project *testKey) (int, []byte) {
				return request(t, http.MethodDelete, base+"/projects/"+projectID+"/certificates", project, nil)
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

		status, body := o.run(t, base, project)
		if rotated != nil {
			// The rotation replaced the key: the rest of the test
			// signs with the new one.
			project = rotated
			rotated = nil
		}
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

		// The project behind the signature — the member delete needs it.
		if o.path == "/projects/current" {
			var p struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(body, &p); err != nil {
				t.Fatalf("解析 projects/current 失败: %v\n%s", err, body)
			}
			selfID = p.ID
			projectID = p.ID
		}

		// The fleet the platform just made — the paths below name it
		// by its id.
		if o.method == "POST" && o.path == "/fleets" {
			var made struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(body, &made); err != nil {
				t.Fatalf("解析 fleet 失败: %v\n%s", err, body)
			}
			fleetID = made.ID
		}

		// The box the platform just made — the paths below name it by
		// its id.
		if o.method == "POST" && o.path == "/boxes" {
			var made struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(body, &made); err != nil {
				t.Fatalf("解析 box 失败: %v\n%s", err, body)
			}
			boxID = made.ID
		}

		// The machine the platform just registered — the delete below
		// needs its id, not its host name.
		if o.method == "POST" && o.path == "/fleets/{id}/nodes" {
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
		if o.method == http.MethodPost && o.path == "/boxes/{id}/publishes" {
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

// testKey is a project's key and the id it signs with.
//
// The two are apart on purpose: a project that replaces its key keeps
// its id, so the id is not something derived from the key at the moment
// of the request.
type testKey struct {
	id  string
	key sign.Keypair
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
func startNode(t *testing.T, base string, project *testKey, fleet, host string) {
	t.Helper()

	url, err := node.ControlURL(base)
	if err != nil {
		t.Fatalf("the control URL: %v", err)
	}

	platformClient := &api.Client{Endpoint: base, Project: project.id, Key: &project.key}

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
		Project:   project.id,
		Key:       &project.key,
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

// seedOpenAPIRootfs gives the system project a public rootfs block so
// boxes created without --block have a root to fork.
func seedOpenAPIRootfs(t *testing.T, statePath, projectID string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+statePath)
	if err != nil {
		t.Fatalf("open state db: %v", err)
	}
	defer db.Close()
	manifest := `{"size":10737418240,"fs":"ext4","extents":[]}`
	id := "blk_000000000001"
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := db.Exec(`INSERT OR IGNORE INTO blocks
		(id, name, project_id, size_bytes, fs, public, parent_id, box_id, state,
		 head_manifest_key, writer_id, ticket, lease_expires_at, created_at)
		VALUES (?, 'rootfs', ?, 10737418240, 'ext4', 1, NULL, NULL, 'detached', 'seed:rootfs', '', '', NULL, ?)`,
		id, projectID, now); err != nil {
		t.Fatalf("seed rootfs block: %v", err)
	}
	if _, err := db.Exec(`INSERT OR IGNORE INTO block_manifests (key, block_id, size, sha256, created_at) VALUES ('seed:rootfs', ?, ?, '', ?)`,
		id, len(manifest), now); err != nil {
		t.Fatalf("seed rootfs manifest: %v", err)
	}
	if _, err := db.Exec(`INSERT OR IGNORE INTO block_manifest_chunks (manifest_key, chunk_index, data) VALUES ('seed:rootfs', 0, ?)`,
		[]byte(manifest)); err != nil {
		t.Fatalf("seed rootfs manifest chunk: %v", err)
	}
}

// seedOpenAPIHead marks a block as having a bootable published head.
func seedOpenAPIHead(t *testing.T, statePath, blockID string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+statePath)
	if err != nil {
		t.Fatalf("open state db: %v", err)
	}
	defer db.Close()
	manifest := `{"size":10737418240,"fs":"ext4","extents":[]}`
	if _, err := db.Exec(`UPDATE blocks SET head_manifest_key = 'seed:' || id WHERE id = ?`, blockID); err != nil {
		t.Fatalf("seed head: %v", err)
	}
	if _, err := db.Exec(`INSERT OR IGNORE INTO block_manifests (key, block_id, size, sha256, created_at) VALUES ('seed:' || ?, ?, ?, '', ?)`,
		blockID, blockID, len(manifest), time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatalf("seed manifest: %v", err)
	}
	if _, err := db.Exec(`INSERT OR IGNORE INTO block_manifest_chunks (manifest_key, chunk_index, data) VALUES ('seed:' || ?, 0, ?)`,
		blockID, []byte(manifest)); err != nil {
		t.Fatalf("seed manifest chunk: %v", err)
	}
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
func request(t *testing.T, method, url string, project *testKey, body any) (int, []byte) {
	t.Helper()

	var reader io.Reader
	var raw []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("编码请求失败: %v", err)
		}
		raw = encoded
		reader = bytes.NewReader(raw)
	}

	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("建请求失败: %v", err)
	}
	req.Header.Set("Accept", "application/json")
	if project != nil {
		// The request is signed over the bytes that go on the wire.
		sig, err := sign.Sign(project.key, project.id, method, req.URL.RequestURI(), raw)
		if err != nil {
			t.Fatalf("签名失败: %v", err)
		}
		req.Header.Set("Authorization", sig.Header())
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s 失败: %v", method, url, err)
	}
	defer resp.Body.Close()

	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读回答失败: %v", err)
	}
	return resp.StatusCode, answer
}
