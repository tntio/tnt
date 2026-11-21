package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/node"
	"tnthub.com/tnt/internal/store"
)

// hubState is the part of the state file the hub test reads.
type hubState struct {
	Fleets []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"fleets"`
	Nodes []struct {
		Fleet string `json:"fleet"`
		Host  string `json:"host"`
		State string `json:"state"`
	} `json:"nodes"`
}

// startHub returns a platform and its state path, with one administrator
// and one fleet.
func startHub(t *testing.T) (*Server, *httptest.Server, string) {
	t.Helper()

	statePath := filepath.Join(t.TempDir(), "state.json")
	db := store.NewStore(statePath)
	if _, err := db.EnsureUserForToken("tok_abc"); err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	backend := store.NewBackend(db, "tok_abc")
	if _, err := backend.CreateFleet(context.Background(), "team", api.FleetSettings{}); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}

	srv := NewLocalServer(statePath)
	srv.SetGatewayAddr("127.0.0.1:8443")
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts, statePath
}

// startMachine connects a node to the platform.
//
// shared says the machine keeps its fleet directory on a shared
// filesystem: a fleet may have more than one machine only when that is
// true of all of them.
func startMachine(t *testing.T, srv *Server, ts *httptest.Server, token, fleet, host string, shared bool, logf func(string, ...any)) (context.CancelFunc, *node.Client) {
	t.Helper()

	url, err := node.ControlURL(ts.URL)
	if err != nil {
		t.Fatalf("the control URL: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	client := &node.Client{
		URL:       url,
		Token:     token,
		Publisher: node.NewPublisher(nil),
		Fleet:     fleet,
		Host:      host,
		SharedFS:  shared,
		Logf:      logf,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		client.Run(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		client.Close()
		// The machine is waited for: it writes to the state file, and
		// a test that ends while it is still writing leaves the
		// temporary directory dirty.
		<-done
		// And the platform is waited for too: it writes the machine's
		// state when the connection goes, and that write has to be
		// done before the temporary directory goes.
		waitOffline(t, srv, host)
	})
	return cancel, client
}

// waitOffline waits for the machine to be gone.
//
// The platform writes the machine's state when its connection goes, and
// it does that before it forgets the machine: so a machine that is not
// online any more has been written down already.
func waitOffline(t *testing.T, srv *Server, host string) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !srv.hub.HostOnline(host) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the machine %q is still online", host)
}

// waitNodeState waits for the machine's state to become want.
func waitNodeState(t *testing.T, statePath, fleet, host, want string) {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		last = nodeStateOf(t, statePath, fleet, host)
		if last == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the machine %q is %q, want %q", host, last, want)
}

// nodeStateOf reads one machine's state out of the state file.
func nodeStateOf(t *testing.T, statePath, fleet, host string) string {
	t.Helper()

	raw, err := os.ReadFile(statePath)
	if err != nil {
		return ""
	}
	var state hubState
	if err := json.Unmarshal(raw, &state); err != nil {
		return ""
	}

	fleetID := ""
	for _, f := range state.Fleets {
		if f.Name == fleet {
			fleetID = f.ID
		}
	}
	for _, n := range state.Nodes {
		if n.Fleet == fleetID && n.Host == host {
			return n.State
		}
	}
	return ""
}

func TestNodeHub_连上就在线断开就掉线(t *testing.T) {
	srv, ts, statePath := startHub(t)

	cancel, _ := startMachine(t, srv, ts, "tok_abc", "team", "web-01", false, nil)
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	// Cancelling is what a machine going away looks like: the connection
	// drops, and the platform marks the node lost.
	cancel()
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateLost)
}

func TestNodeHub_欢迎帧说清楚是谁(t *testing.T) {
	srv, ts, statePath := startHub(t)

	var (
		mu    sync.Mutex
		lines []string
	)
	startMachine(t, srv, ts, "tok_abc", "team", "web-01", false, func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	})

	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		said := len(lines) > 0
		mu.Unlock()
		if said {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(lines) == 0 {
		t.Fatal("the machine did not say it connected")
	}
	// The machine says more than one thing when it connects — the
	// fleet's rule among them — so the node id is looked for in all of
	// it.
	said := false
	for _, line := range lines {
		if strings.Contains(line, "node=nod_") {
			said = true
		}
	}
	if !said {
		t.Errorf("the machine did not learn its node id: %q", lines)
	}
}

func TestNodeHub_普通账号连不上(t *testing.T) {
	_, ts, statePath := startHub(t)

	// A second account: valid token, not an administrator.
	if _, err := store.NewStore(statePath).EnsureUserForToken("tok_other"); err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}

	req, err := http.NewRequest(http.MethodGet, ts.URL+node.ControlPath, nil)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer tok_other")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("the request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
}

func TestNodeHub_没token连不上(t *testing.T) {
	_, ts, _ := startHub(t)

	// The handshake is an HTTP request, so the refusal is an HTTP answer:
	// no token is 401, and there is no upgrade.
	resp, err := http.Get(ts.URL + node.ControlPath)
	if err != nil {
		t.Fatalf("the request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", resp.StatusCode)
	}
}
