package platform

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tnthub.com/tnt/internal/pki"
	"tnthub.com/tnt/internal/store"
)

// startTestGateway runs a gateway over a state file with one box, and
// returns it, its address and the state path.
func startTestGateway(t *testing.T) (*Gateway, string, string) {
	t.Helper()

	statePath := filepath.Join(t.TempDir(), "state.json")
	db := store.NewStore(statePath)

	backend := store.NewBackend(db, "tok_abc")
	if _, err := backend.CreateFleet(context.Background(), "team"); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	// The box runs on a machine in the pool.
	if _, err := backend.RegisterNode(context.Background(), "team", "web-01"); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := backend.CreateBox(context.Background(), "web"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	gw, err := NewGatewayAt(statePath)
	if err != nil {
		t.Fatalf("NewGatewayAt failed: %v", err)
	}
	ln, err := gw.Listen(LoopbackAddr)
	if err != nil {
		t.Fatalf("Listen failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go gw.Serve(ctx, ln)
	t.Cleanup(func() { ln.Close() })

	return gw, ln.Addr().String(), statePath
}

// authorityOf returns the state's certificate authority.
func authorityOf(t *testing.T, statePath string) *pki.Authority {
	t.Helper()
	authority, err := pki.Load(pki.DirForState(statePath))
	if err != nil {
		t.Fatalf("pki.Load failed: %v", err)
	}
	return authority
}

// expectRejected asserts that the gateway refuses the connection.
//
// TLS 1.3 lets the client finish its side before the server's alert
// arrives, so a rejected handshake may only show up on the first read —
// which is why this writes and reads instead of trusting Dial's result.
func expectRejected(t *testing.T, addr string, cfg *tls.Config) {
	t.Helper()

	conn, err := tls.Dial("tcp", addr, cfg)
	if err != nil {
		return // refused during the handshake
	}
	defer conn.Close()

	conn.SetDeadline(time.Now().Add(3 * time.Second))
	fmt.Fprint(conn, "TNT/1 port=22\n")
	if _, err := bufio.NewReader(conn).ReadString('\n'); err == nil {
		t.Fatal("the gateway accepted a connection it should have refused")
	}
}

func TestGateway_没有客户端证书会被拒绝(t *testing.T) {
	_, addr, statePath := startTestGateway(t)
	authority := authorityOf(t, statePath)

	expectRejected(t, addr, &tls.Config{
		ServerName: "web.tnthub.app",
		RootCAs:    authority.Pool(),
	})
}

func TestGateway_别的CA签的证书会被拒绝(t *testing.T) {
	_, addr, statePath := startTestGateway(t)
	authority := authorityOf(t, statePath)

	// An authority of the stranger's own: valid certificate, wrong root.
	stranger, err := pki.Load(filepath.Join(t.TempDir(), "pki"))
	if err != nil {
		t.Fatalf("pki.Load failed: %v", err)
	}
	issued, err := stranger.IssueClient("u_mallory", "mallory", time.Hour)
	if err != nil {
		t.Fatalf("IssueClient failed: %v", err)
	}
	cert, err := tls.X509KeyPair(issued.Certificate, issued.PrivateKey)
	if err != nil {
		t.Fatalf("the issued key pair does not load: %v", err)
	}

	expectRejected(t, addr, &tls.Config{
		ServerName:   "web.tnthub.app",
		RootCAs:      authority.Pool(),
		Certificates: []tls.Certificate{cert},
	})
}

func TestGateway_证书说你是谁就能进谁的沙箱(t *testing.T) {
	_, addr, statePath := startTestGateway(t)
	authority := authorityOf(t, statePath)

	user, err := store.NewStore(statePath).EnsureUserForToken("tok_abc")
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}

	issued, err := authority.IssueClient(user.ID, user.Login, time.Hour)
	if err != nil {
		t.Fatalf("IssueClient failed: %v", err)
	}
	cert, err := tls.X509KeyPair(issued.Certificate, issued.PrivateKey)
	if err != nil {
		t.Fatalf("the issued key pair does not load: %v", err)
	}

	conn, err := tls.Dial("tcp", addr, &tls.Config{
		ServerName:   "web.tnthub.app",
		RootCAs:      authority.Pool(),
		Certificates: []tls.Certificate{cert},
	})
	if err != nil {
		t.Fatalf("the handshake failed: %v", err)
	}
	defer conn.Close()

	// The frame carries the port and nothing else: who is asking was
	// settled by the certificate.
	fmt.Fprint(conn, "TNT/1 port=22\n")
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read the reply: %v", err)
	}
	if !strings.Contains(line, "200") {
		t.Fatalf("reply = %q, want 200", line)
	}

	if _, err := conn.Write([]byte("hello")); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, 5)
	if _, err := io.ReadFull(br, buf); err != nil {
		t.Fatalf("read the echo: %v", err)
	}
	if string(buf) != "hello" {
		t.Errorf("echo = %q, want %q", buf, "hello")
	}
}

func TestGateway_别人的证书进不了我的沙箱(t *testing.T) {
	_, addr, statePath := startTestGateway(t)
	authority := authorityOf(t, statePath)

	// A second account — the certificate is perfectly valid, it just names
	// somebody who owns no such box.
	other, err := store.NewStore(statePath).EnsureUserForToken("tok_other")
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	issued, err := authority.IssueClient(other.ID, other.Login, time.Hour)
	if err != nil {
		t.Fatalf("IssueClient failed: %v", err)
	}
	cert, err := tls.X509KeyPair(issued.Certificate, issued.PrivateKey)
	if err != nil {
		t.Fatalf("the issued key pair does not load: %v", err)
	}

	conn, err := tls.Dial("tcp", addr, &tls.Config{
		ServerName:   "web.tnthub.app",
		RootCAs:      authority.Pool(),
		Certificates: []tls.Certificate{cert},
	})
	if err != nil {
		t.Fatalf("the handshake failed: %v", err)
	}
	defer conn.Close()

	fmt.Fprint(conn, "TNT/1 port=22\n")
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("read the reply: %v", err)
	}
	if !strings.Contains(line, "404") {
		t.Errorf("reply = %q, want 404", line)
	}
}
