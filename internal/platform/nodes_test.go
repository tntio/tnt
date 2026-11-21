package platform

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tnthub.com/tnt/internal/node"
	"tnthub.com/tnt/internal/pki"
	"tnthub.com/tnt/internal/store"
)

// startNodeChannel runs a node channel over a state file with one fleet,
// and returns it, its address and the state path.
func startNodeChannel(t *testing.T) (*NodeChannel, string, string) {
	t.Helper()

	statePath := filepath.Join(t.TempDir(), "state.json")
	db := store.NewStore(statePath)

	backend := store.NewBackend(db, "tok_abc")
	if _, err := backend.CreateFleet(context.Background(), "team"); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}

	channel, err := NewNodeChannel(statePath)
	if err != nil {
		t.Fatalf("NewNodeChannel failed: %v", err)
	}
	// A short ping, so a test does not wait long to see a node go.
	channel.SetPingInterval(100 * time.Millisecond)

	ln, err := channel.Listen(LoopbackAddr)
	if err != nil {
		t.Fatalf("Listen failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go channel.Serve(ctx, ln)
	t.Cleanup(func() { ln.Close() })

	return channel, ln.Addr().String(), statePath
}

// clientCert issues a client certificate for an account.
func clientCert(t *testing.T, statePath, accountID string) tls.Certificate {
	t.Helper()

	authority, err := pki.Load(pki.DirForState(statePath))
	if err != nil {
		t.Fatalf("pki.Load failed: %v", err)
	}
	issued, err := authority.IssueClient(accountID, "tester", time.Hour)
	if err != nil {
		t.Fatalf("IssueClient failed: %v", err)
	}
	cert, err := tls.X509KeyPair(issued.Certificate, issued.PrivateKey)
	if err != nil {
		t.Fatalf("the issued key pair does not load: %v", err)
	}
	return cert
}

// nodeState returns the state of the node serving the fleet.
//
// It reads the state file the way an administrator would: the platform
// owns the file, and the node's state is in there.
func nodeState(t *testing.T, statePath, fleetName string) string {
	t.Helper()

	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read the state file: %v", err)
	}
	var state struct {
		Fleets []store.Fleet `json:"fleets"`
		Nodes  []store.Node  `json:"nodes"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("parse the state file: %v", err)
	}
	for _, f := range state.Fleets {
		if f.Name != fleetName {
			continue
		}
		for _, n := range state.Nodes {
			if n.Fleet == f.ID {
				return n.State
			}
		}
	}
	return ""
}

// waitForState waits for a node's state to become what the test expects.
func waitForState(t *testing.T, statePath, fleetName, want string) {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		last = nodeState(t, statePath, fleetName)
		if last == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the node is %q, want %q", last, want)
}

func TestNodeChannel_连上就登记为就绪(t *testing.T) {
	_, addr, statePath := startNodeChannel(t)

	authority, err := pki.Load(pki.DirForState(statePath))
	if err != nil {
		t.Fatalf("pki.Load failed: %v", err)
	}
	user, err := store.NewStore(statePath).EnsureUserForToken("tok_abc")
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	cert := clientCert(t, statePath, user.ID)

	conn, err := tls.Dial("tcp", addr, &tls.Config{
		ServerName:   "127.0.0.1",
		RootCAs:      authority.Pool(),
		Certificates: []tls.Certificate{cert},
	})
	if err != nil {
		t.Fatalf("the handshake failed: %v", err)
	}
	defer conn.Close()

	if err := node.WriteRequest(conn, node.Request{Fleet: "team", Host: "web-01"}); err != nil {
		t.Fatalf("WriteRequest failed: %v", err)
	}
	reply, err := bufioReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("read the reply: %v", err)
	}
	if reply != "TNT/1 200 ok\n" {
		t.Fatalf("reply = %q, want the node to be accepted", reply)
	}

	waitForState(t, statePath, "team", store.NodeStateReady)
}

func TestNodeChannel_断开就是掉线(t *testing.T) {
	_, addr, statePath := startNodeChannel(t)

	authority, err := pki.Load(pki.DirForState(statePath))
	if err != nil {
		t.Fatalf("pki.Load failed: %v", err)
	}
	user, err := store.NewStore(statePath).EnsureUserForToken("tok_abc")
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	cert := clientCert(t, statePath, user.ID)

	conn, err := tls.Dial("tcp", addr, &tls.Config{
		ServerName:   "127.0.0.1",
		RootCAs:      authority.Pool(),
		Certificates: []tls.Certificate{cert},
	})
	if err != nil {
		t.Fatalf("the handshake failed: %v", err)
	}
	node.WriteRequest(conn, node.Request{Fleet: "team", Host: "web-01"})
	bufioReader(conn).ReadString('\n')
	waitForState(t, statePath, "team", store.NodeStateReady)

	// The node goes away.
	conn.Close()

	waitForState(t, statePath, "team", store.NodeStateLost)
}

func TestNodeChannel_没有客户端证书连不上(t *testing.T) {
	_, addr, statePath := startNodeChannel(t)

	authority, err := pki.Load(pki.DirForState(statePath))
	if err != nil {
		t.Fatalf("pki.Load failed: %v", err)
	}

	conn, err := tls.Dial("tcp", addr, &tls.Config{
		ServerName: "127.0.0.1",
		RootCAs:    authority.Pool(),
	})
	if err == nil {
		// TLS 1.3 lets the client finish before the server's alert
		// arrives, so the refusal may only show up on the first read.
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		node.WriteRequest(conn, node.Request{Fleet: "team", Host: "web-01"})
		if _, err := bufioReader(conn).ReadString('\n'); err == nil {
			conn.Close()
			t.Fatal("a connection without a client certificate should have been refused")
		}
		conn.Close()
		return
	}
}

func TestNodeChannel_普通账号不能登记节点(t *testing.T) {
	_, addr, statePath := startNodeChannel(t)

	authority, err := pki.Load(pki.DirForState(statePath))
	if err != nil {
		t.Fatalf("pki.Load failed: %v", err)
	}
	// An account that is not an administrator.
	other, err := store.NewStore(statePath).EnsureUserForToken("tok_other")
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	cert := clientCert(t, statePath, other.ID)

	conn, err := tls.Dial("tcp", addr, &tls.Config{
		ServerName:   "127.0.0.1",
		RootCAs:      authority.Pool(),
		Certificates: []tls.Certificate{cert},
	})
	if err != nil {
		t.Fatalf("the handshake failed: %v", err)
	}
	defer conn.Close()

	node.WriteRequest(conn, node.Request{Fleet: "team", Host: "web-01"})
	reply, err := bufioReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("read the reply: %v", err)
	}
	if reply == "TNT/1 200 ok\n" {
		t.Fatal("an ordinary account should not be allowed to register a node")
	}
}

func TestNodeChannel_平台报的是能连的地址(t *testing.T) {
	s, _ := newTestServer(t)

	// A platform that listens on every interface cannot hand that
	// address to a node: nobody can dial "0.0.0.0". It hands over the
	// host the node reached it at instead.
	s.SetNodeChannelAddr("0.0.0.0:8444")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/nodes/channel", nil)
	req.Host = "platform.example:8080"
	s.Handler().ServeHTTP(rec, req)

	var out struct {
		Address string `json:"address"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("parse the response: %v", err)
	}
	if out.Address != "platform.example:8444" {
		t.Errorf("address = %q, want the host the node reached the platform at", out.Address)
	}
}

func TestNodeChannel_具体地址照报(t *testing.T) {
	s, _ := newTestServer(t)
	s.SetNodeChannelAddr("127.0.0.1:9443")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/nodes/channel", nil)
	req.Host = "platform.example:8080"
	s.Handler().ServeHTTP(rec, req)

	var out struct {
		Address string `json:"address"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("parse the response: %v", err)
	}
	if out.Address != "127.0.0.1:9443" {
		t.Errorf("address = %q, want the address it listens on", out.Address)
	}
}

// bufioReader reads the reply line from a connection.
func bufioReader(conn net.Conn) *bufio.Reader {
	return bufio.NewReader(conn)
}
