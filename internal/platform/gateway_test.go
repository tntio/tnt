package platform

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"gitea.com/tnthub/tnt/internal/testdb"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/node"
	"gitea.com/tnthub/tnt/internal/pki"
	"gitea.com/tnthub/tnt/internal/sandbox"
	"gitea.com/tnthub/tnt/internal/store"
)

// testGateway is a gateway with one box, one machine publishing a port,
// and the state behind them.
type testGateway struct {
	gw        *Gateway
	srv       *Server
	addr      string
	statePath string
	publish   store.Publish
}

// startTestGateway runs a gateway over a database with one box, and a
// machine that publishes port 22 of it.
//
// The machine is the real one — the same publisher `tnt fleet node` uses —
// so the gateway is tested against the thing it will actually talk to.
func startTestGateway(t *testing.T) *testGateway {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	statePath := testdb.DSN(t)
	db := store.NewStore(statePath)
	newTestProject(t, db, "tok_abc")

	backend := testBackend(t, db, "tok_abc")
	fleet, err := backend.CreateFleet(ctx, "team", api.FleetSettings{})
	if err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	// The box runs on a machine in the pool.
	if _, err := backend.RegisterNode(ctx, fleet.ID, "web-01", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	// And the account may use the pool: it is on the member list.
	if _, err := backend.AddMember(ctx, fleet.ID, ""); err != nil {
		t.Fatalf("AddMember failed: %v", err)
	}
	box, err := backend.CreateBox(ctx, "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	publish, err := backend.CreatePublish(ctx, box.ID, 22)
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

	// The machine's side: the box it carries, publishing its port. The
	// stand-in sandbox is what a machine runs when it has no container
	// runtime.
	stand := sandbox.NewStub()
	t.Cleanup(func() { stand.Close() })
	if _, err := stand.Ensure(ctx, "web", 22); err != nil {
		t.Fatalf("the stand-in sandbox failed: %v", err)
	}

	user := newTestProject(t, db, "tok_abc")

	// The platform issues the machine's certificate, and records it: the
	// gateway refuses a certificate it cannot look up.
	srv := NewLocalServer(statePath)
	issued, err := srv.IssueClient(user.id)
	if err != nil {
		t.Fatalf("IssueClient failed: %v", err)
	}
	tlsConfig, err := pki.ClientConfig(issued.Certificate, issued.PrivateKey, authorityOf(t, statePath).PEM())
	if err != nil {
		t.Fatalf("ClientConfig failed: %v", err)
	}

	publisher := node.NewPublisher(func(context.Context) (*tls.Config, error) {
		return tlsConfig, nil
	})
	publisher.SetGateway(ln.Addr().String())
	carried, ok := db.BoxByID(publish.Box)
	if !ok {
		t.Fatalf("the box %s is not in the database", publish.Box)
	}
	publisher.SetNodeID(carried.Node)
	// The connection into the box is made by the box: a box that was
	// restarted has another address and the machine is asked again.
	dialer := func(ctx context.Context, refresh bool) (net.Conn, error) {
		return stand.Dial(ctx, "web", "127.0.0.1", publish.Port)
	}
	if err := publisher.Publish(ctx, publish.ID, publish.Box, publish.Port, dialer); err != nil {
		t.Fatalf("publisher.Publish failed: %v", err)
	}
	t.Cleanup(publisher.Close)

	return &testGateway{
		gw:        gw,
		srv:       srv,
		addr:      ln.Addr().String(),
		statePath: statePath,
		publish:   *publish,
	}
}

// authorityOf returns the state's certificate authority.
func authorityOf(t *testing.T, statePath string) *pki.Authority {
	t.Helper()
	authority, err := pki.Load(pki.DefaultDir())
	if err != nil {
		t.Fatalf("pki.Load failed: %v", err)
	}
	return authority
}

// clientTLS returns the TLS configuration a client of the given account
// uses for the gateway.
//
// The certificate comes from the platform — signing and recording happen
// together — because the gateway refuses one it cannot look up.
func clientTLS(t *testing.T, e *testGateway, account string) *tls.Config {
	t.Helper()

	issued, err := e.srv.IssueClient(account)
	if err != nil {
		t.Fatalf("IssueClient failed: %v", err)
	}
	cfg, err := pki.ClientConfig(issued.Certificate, issued.PrivateKey, authorityOf(t, e.statePath).PEM())
	if err != nil {
		t.Fatalf("ClientConfig failed: %v", err)
	}
	return cfg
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

// waitNoConnections waits until the gateway has forgotten every
// connection.
//
// The gateway writes the connections down when a client goes, and the
// test has to let that happen before the database's directory is taken
// away underneath it.
func waitNoConnections(t *testing.T, statePath string) {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(store.NewStore(statePath).Connections()) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the gateway did not forget the connections")
}

// expectRejected asserts that the gateway refuses the connection.
//
// TLS 1.3 lets the client finish its side before the server's alert
// arrives, so a rejected handshake may only show up on the first read —
// which is why this reads instead of trusting Dial's result.
func expectRejected(t *testing.T, addr string, cfg *tls.Config) {
	t.Helper()

	conn, err := tls.Dial("tcp", addr, cfg)
	if err != nil {
		return // refused during the handshake
	}
	defer conn.Close()

	conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := bufio.NewReader(conn).ReadString('\n'); err == nil {
		t.Fatal("the gateway accepted a connection it should have refused")
	}
}

// Gherkin scenario: 网关只认平台签的证书 (features/gateway.feature)
func TestGateway_NoClientCertificateIsRefused(t *testing.T) {
	e := startTestGateway(t)

	expectRejected(t, e.addr, &tls.Config{
		ServerName: e.publish.ID + ".tnthub.app",
		RootCAs:    authorityOf(t, e.statePath).Pool(),
	})
}

func TestGateway_AnotherCAsCertificateIsRefused(t *testing.T) {
	e := startTestGateway(t)

	// An authority of the stranger's own: valid certificate, wrong root.
	stranger, err := pki.Load(filepath.Join(t.TempDir(), "pki"))
	if err != nil {
		t.Fatalf("pki.Load failed: %v", err)
	}
	issued, err := stranger.IssueClient("u_mallory", time.Hour)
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

// Gherkin scenario: 网关靠客户端证书认人 (features/api.feature)
func TestGateway_TheCertificateSaysWhosePortItIs(t *testing.T) {
	e := startTestGateway(t)

	user := loadTestProject(t, e.statePath, "tok_abc")
	conn := dialPublish(t, e.addr, clientTLS(t, e, user.id), e.publish.ID)

	// The client says nothing: the publish is named in the handshake, and
	// who is asking was settled by the certificate.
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

	// The client goes: the gateway forgets it.
	conn.Close()
	waitNoConnections(t, e.statePath)
}

// TestGateway_TheConnectionIsRecorded is the gateway's half.
//
// The gateway sees the clients arrive and go, so it is the one that writes
// the connections down: the platform reads them to know which boxes are in
// use, and a box somebody is connected to is a box that stays awake.
func TestGateway_TheConnectionIsRecorded(t *testing.T) {
	e := startTestGateway(t)

	user := loadTestProject(t, e.statePath, "tok_abc")
	conn := dialPublish(t, e.addr, clientTLS(t, e, user.id), e.publish.ID)

	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read the reply: %v", err)
	}
	if !strings.Contains(line, "200") {
		t.Fatalf("reply = %q, want 200", line)
	}

	// The client is in the box, and the gateway has written it down.
	waitConnection(t, e.statePath, e.publish.Box)

	// The client goes: the gateway forgets it.
	conn.Close()
	waitNoConnections(t, e.statePath)
}

// waitConnection waits until the gateway has written a connection down.
func waitConnection(t *testing.T, statePath, boxID string) {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(store.NewStore(statePath).BoxConnections(boxID)) > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the gateway did not record the connection")
}

func TestGateway_SomeoneElsesCertificateGetsNoPort(t *testing.T) {
	e := startTestGateway(t)

	// A second account — the certificate is perfectly valid, it just names
	// somebody who owns no such publish.
	other, err := store.NewStore(e.statePath).EnsureProject("tok_other")
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	conn := dialPublish(t, e.addr, clientTLS(t, e, other.ID), e.publish.ID)

	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("read the reply: %v", err)
	}
	if !strings.Contains(line, "404") {
		t.Fatalf("reply = %q, want 404", line)
	}
}

func TestGateway_APublishThatDoesNotExistIsRefused(t *testing.T) {
	e := startTestGateway(t)

	user := loadTestProject(t, e.statePath, "tok_abc")

	// A name nobody published. The client says nothing else, so the name
	// in the handshake is all the gateway has to go on — and it is not a
	// publish.
	conn := dialPublish(t, e.addr, clientTLS(t, e, user.id), "pub-nosuchthing")

	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("read the reply: %v", err)
	}
	if !strings.Contains(line, "404") {
		t.Fatalf("reply = %q, want 404", line)
	}
}

func TestGateway_OnePublishTakesManyClients(t *testing.T) {
	e := startTestGateway(t)

	user := loadTestProject(t, e.statePath, "tok_abc")
	cfg := clientTLS(t, e, user.id)

	// Two clients, one after the other: the publish is one way in, and
	// every client gets its own connection through it.
	for i := 0; i < 2; i++ {
		conn := dialPublish(t, e.addr, cfg, e.publish.ID)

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

	waitNoConnections(t, e.statePath)
}

func TestGateway_ARevokedCertificateIsRefused(t *testing.T) {
	e := startTestGateway(t)

	user := loadTestProject(t, e.statePath, "tok_abc")
	// A perfectly good certificate, issued and recorded — and then
	// revoked, the way logging out does.
	cfg := clientTLS(t, e, user.id)
	if _, err := e.srv.store.RevokeCertificates(user.id); err != nil {
		t.Fatalf("RevokeCertificates failed: %v", err)
	}

	expectRejected(t, e.addr, &tls.Config{
		ServerName:   e.publish.ID + ".tnthub.app",
		RootCAs:      cfg.RootCAs,
		Certificates: cfg.Certificates,
	})
}

func TestGateway_AnUnrecordedCertificateIsRefused(t *testing.T) {
	e := startTestGateway(t)

	// Signed by the right authority, but never recorded by the platform:
	// the gateway cannot account for it, so it does not vouch for it.
	issued, err := authorityOf(t, e.statePath).IssueClient("u_unrecorded", time.Hour)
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

// TestGateway_WaitsForAStoppingBoxThenWakesIt is the public side of the
// stop/wake race.
//
// The platform refuses to wake a box that is stopping. The gateway keeps
// the client waiting and asks again until the box has finished stopping,
// then wakes it, so the client does not see a reset.
func TestGateway_WaitsForAStoppingBoxThenWakesIt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	statePath := testdb.DSN(t)
	db := store.NewStore(statePath)
	newTestProject(t, db, "tok_abc")
	backend := testBackend(t, db, "tok_abc")
	fleet, err := backend.CreateFleet(ctx, "team", api.FleetSettings{})
	if err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	if _, err := backend.RegisterNode(ctx, fleet.ID, "web-01", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := backend.AddMember(ctx, fleet.ID, ""); err != nil {
		t.Fatalf("AddMember failed: %v", err)
	}
	box, err := backend.CreateBox(ctx, "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	publish, err := backend.CreatePublicPublish(ctx, box.ID, 22, "web")
	if err != nil {
		t.Fatalf("CreatePublicPublish failed: %v", err)
	}
	if _, err := db.EnsureInternalKey(internalWakeKey); err != nil {
		t.Fatalf("EnsureInternalKey failed: %v", err)
	}

	var calls int32
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		w.Header().Set("Content-Type", "application/json")
		if n < 3 {
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"error":{"code":"box_stopping","message":"the box is stopping"}}`)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"waking":"`+box.ID+`","box":"web"}`)
	}))
	defer platform.Close()

	gw, err := NewGatewayAt(statePath)
	if err != nil {
		t.Fatalf("NewGatewayAt failed: %v", err)
	}
	gw.SetPlatform(platform.URL)
	gw.SetPublicTimeout(5 * time.Second)

	started := time.Now()
	result := make(chan error, 1)
	go func() {
		c, err := gw.controlFor(*publish)
		if err == nil && c == nil {
			err = fmt.Errorf("the gateway returned no control connection")
		}
		result <- err
	}()

	// The first two wakes answer box_stopping; the third is accepted.
	deadline := time.Now().Add(3 * time.Second)
	for atomic.LoadInt32(&calls) < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := atomic.LoadInt32(&calls); got < 3 {
		t.Fatalf("the gateway asked to wake %d times, want at least 3", got)
	}
	gw.mu.Lock()
	gw.controls[publish.ID] = &control{}
	gw.mu.Unlock()

	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("controlFor failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("controlFor did not finish after the wake was accepted")
	}
	if elapsed := time.Since(started); elapsed < stoppingPoll {
		t.Fatalf("the gateway did not wait between wake attempts: %s", elapsed)
	}
}
