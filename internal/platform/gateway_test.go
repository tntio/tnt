package platform

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tnthub.com/tnt/internal/node"
	"tnthub.com/tnt/internal/pki"
	"tnthub.com/tnt/internal/sandbox"
	"tnthub.com/tnt/internal/store"
)

// testGateway is a gateway with one box, one machine publishing a port,
// and the state behind them.
type testGateway struct {
	gw        *Gateway
	addr      string
	statePath string
	publish   store.Publish
}

// startTestGateway runs a gateway over a state file with one box, and a
// machine that publishes port 22 of it.
//
// The machine is the real one — the same publisher `tnt fleet node` uses —
// so the gateway is tested against the thing it will actually talk to.
func startTestGateway(t *testing.T) *testGateway {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	statePath := filepath.Join(t.TempDir(), "state.json")
	db := store.NewStore(statePath)

	backend := store.NewBackend(db, "tok_abc")
	if _, err := backend.CreateFleet(ctx, "team"); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	// The box runs on a machine in the pool.
	if _, err := backend.RegisterNode(ctx, "team", "web-01"); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := backend.CreateBox(ctx, "web"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	publish, err := backend.CreatePublish(ctx, "web", 22)
	if err != nil {
		t.Fatalf("CreatePublish failed: %v", err)
	}

	gw, err := NewGatewayAt(statePath)
	if err != nil {
		t.Fatalf("NewGatewayAt failed: %v", err)
	}
	ln, err := gw.Listen(LoopbackAddr)
	if err != nil {
		t.Fatalf("Listen failed: %v", err)
	}
	go gw.Serve(ctx, ln)
	t.Cleanup(func() { ln.Close() })

	// The machine's side: the box it carries, publishing its port.
	box, err := sandbox.Listen("web", 22)
	if err != nil {
		t.Fatalf("sandbox.Listen failed: %v", err)
	}
	t.Cleanup(func() { box.Close() })

	user, err := db.EnsureUserForToken("tok_abc")
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	authority := authorityOf(t, statePath)
	tlsConfig := clientTLS(t, authority, user.ID, user.Login)

	publisher := node.NewPublisher(func(context.Context) (*tls.Config, error) {
		return tlsConfig, nil
	})
	publisher.SetGateway(ln.Addr().String())
	publisher.SetNodeID(publish.Node)
	if err := publisher.Publish(ctx, publish.ID, publish.Port, box.Addr().String()); err != nil {
		t.Fatalf("publisher.Publish failed: %v", err)
	}
	t.Cleanup(publisher.Close)

	return &testGateway{
		gw:        gw,
		addr:      ln.Addr().String(),
		statePath: statePath,
		publish:   *publish,
	}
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

// clientTLS returns the TLS configuration a client of the given account
// uses for the gateway.
func clientTLS(t *testing.T, authority *pki.Authority, account, login string) *tls.Config {
	t.Helper()

	issued, err := authority.IssueClient(account, login, time.Hour)
	if err != nil {
		t.Fatalf("IssueClient failed: %v", err)
	}
	cert, err := tls.X509KeyPair(issued.Certificate, issued.PrivateKey)
	if err != nil {
		t.Fatalf("the issued key pair does not load: %v", err)
	}
	return &tls.Config{
		ServerName:   "localhost",
		RootCAs:      authority.Pool(),
		Certificates: []tls.Certificate{cert},
	}
}

// dialPublish opens a client connection to a published port.
func dialPublish(t *testing.T, addr string, cfg *tls.Config, publishID string) net.Conn {
	t.Helper()

	connCfg := cfg.Clone()
	connCfg.ServerName = publishID + ".tnthub.app"

	conn, err := tls.Dial("tcp", addr, connCfg)
	if err != nil {
		t.Fatalf("the handshake failed: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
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
	e := startTestGateway(t)

	expectRejected(t, e.addr, &tls.Config{
		ServerName: e.publish.ID + ".tnthub.app",
		RootCAs:    authorityOf(t, e.statePath).Pool(),
	})
}

func TestGateway_别的CA签的证书会被拒绝(t *testing.T) {
	e := startTestGateway(t)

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

	expectRejected(t, e.addr, &tls.Config{
		ServerName:   e.publish.ID + ".tnthub.app",
		RootCAs:      authorityOf(t, e.statePath).Pool(),
		Certificates: []tls.Certificate{cert},
	})
}

func TestGateway_证书说你是谁就能进你的端口(t *testing.T) {
	e := startTestGateway(t)

	authority := authorityOf(t, e.statePath)
	user, err := store.NewStore(e.statePath).EnsureUserForToken("tok_abc")
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	conn := dialPublish(t, e.addr, clientTLS(t, authority, user.ID, user.Login), e.publish.ID)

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

func TestGateway_别人的证书进不了我的端口(t *testing.T) {
	e := startTestGateway(t)

	// A second account — the certificate is perfectly valid, it just names
	// somebody who owns no such publish.
	other, err := store.NewStore(e.statePath).EnsureUserForToken("tok_other")
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	authority := authorityOf(t, e.statePath)
	conn := dialPublish(t, e.addr, clientTLS(t, authority, other.ID, other.Login), e.publish.ID)

	fmt.Fprint(conn, "TNT/1 port=22\n")
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("read the reply: %v", err)
	}
	if !strings.Contains(line, "404") {
		t.Fatalf("reply = %q, want 404", line)
	}
}

func TestGateway_没发布过的端口进不去(t *testing.T) {
	e := startTestGateway(t)

	authority := authorityOf(t, e.statePath)
	user, err := store.NewStore(e.statePath).EnsureUserForToken("tok_abc")
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	conn := dialPublish(t, e.addr, clientTLS(t, authority, user.ID, user.Login), e.publish.ID)

	// The publish is for port 22; asking for another port is asking for
	// something nobody published.
	fmt.Fprint(conn, "TNT/1 port=80\n")
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("read the reply: %v", err)
	}
	if !strings.Contains(line, "404") {
		t.Fatalf("reply = %q, want 404", line)
	}
}

func TestGateway_一条publish可以接多个客户端(t *testing.T) {
	e := startTestGateway(t)

	authority := authorityOf(t, e.statePath)
	user, err := store.NewStore(e.statePath).EnsureUserForToken("tok_abc")
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	cfg := clientTLS(t, authority, user.ID, user.Login)

	// Two clients, one after the other: the publish is one way in, and
	// every client gets its own connection through it.
	for i := 0; i < 2; i++ {
		conn := dialPublish(t, e.addr, cfg, e.publish.ID)
		fmt.Fprint(conn, "TNT/1 port=22\n")

		br := bufio.NewReader(conn)
		if line, err := br.ReadString('\n'); err != nil || !strings.Contains(line, "200") {
			t.Fatalf("client %d: reply = %q, err = %v, want 200", i, line, err)
		}

		msg := fmt.Sprintf("hello %d", i)
		if _, err := conn.Write([]byte(msg)); err != nil {
			t.Fatalf("client %d: write: %v", i, err)
		}
		buf := make([]byte, len(msg))
		if _, err := io.ReadFull(br, buf); err != nil {
			t.Fatalf("client %d: read: %v", i, err)
		}
		if string(buf) != msg {
			t.Errorf("client %d: echo = %q, want %q", i, buf, msg)
		}
		conn.Close()
	}
}
