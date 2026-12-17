package platform

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/node"
	"gitea.com/tnthub/tnt/internal/pki"
	"gitea.com/tnthub/tnt/internal/store"
)

// publishSuffix is the domain the publishes are named under.
//
// A publish is one label under it: `<publish-id>.tnthub.app`. The gateway
// tells a client from a machine by the server name in the handshake, so this
// suffix is also what makes a name the name of a publish.
const publishSuffix = ".tnthub.app"

// workTimeout is how long the gateway waits for a machine to open the
// connection it asked for.
const workTimeout = 5 * time.Second

// publicWakeTimeout is how long a public connection may wait for a box to
// come up.
//
// A sleeping box has to be woken: the platform puts it on a machine, the
// machine boots it, and the machine registers the name with the gateway.
// Sixty seconds is long enough for a box that is going to come up at all,
// and short enough that a client is not left hanging forever.
const publicWakeTimeout = 60 * time.Second

// publicAttemptTimeout is how long one work request waits.
//
// The machine only opens a work connection when the port answers. Asking
// again is cheap, and a port that is not listening fails fast.
const publicAttemptTimeout = time.Second

// publicPoll is how often the gateway looks for the control connection it
// is waiting for.
const publicPoll = 50 * time.Millisecond

// wakeRequestTimeout is how long the platform may take to accept a wake
// request.
const wakeRequestTimeout = 5 * time.Second

// errBoxStopping says the platform refused a wake because the box is
// still stopping. The gateway keeps waiting and asks again until the box
// has finished stopping, so the client's connection stays open.
var errBoxStopping = errors.New("the box is stopping")

// stoppingPoll is how often a waiting public connection asks the platform
// to wake a box that is still stopping.
const stoppingPoll = 500 * time.Millisecond

// stoppingWaitLimit bounds how long a public connection waits for a box
// that is stopping to finish its final checkpoint. The normal boot wait
// starts after the box has stopped.
const stoppingWaitLimit = 5 * time.Minute

// connectionHeartbeat is how often the gateway says that it is still
// there.
//
// A connection is only as true as the gateway's last word about it: the
// platform stops counting a connection whose gateway has gone quiet, and a
// gateway that is still holding a connection says so now and then.
const connectionHeartbeat = 30 * time.Second

// Gateway is a stand-in for the real gateway.
//
// It is the way in to a box, and it holds nothing itself: the machines
// publish their ports to it, and it routes the traffic into those
// tunnels. A gateway with no published port has nothing to say.
//
// **Who is asking.** Both kinds of caller present a **client certificate**,
// the one the platform issued for their project. The key never reaches
// this process: the client traded it for a certificate at the platform,
// and the certificate is what arrives in the handshake.
//
// Three kinds of connection arrive here, and the first line says which.
//
// A machine registers the port it publishes:
//
//	machine -> gateway:  "TNT/2 publish id=pub-x node=nod_y port=80\n"
//	gateway -> machine:  "TNT/2 200 ok\n"
//	then the machine waits for work requests
//
// The gateway asks the machine for a connection to carry one client:
//
//	gateway -> machine:  "TNT/2 work work=7f3a\n"
//	machine -> gateway:  "TNT/2 work id=pub-x work=7f3a\n"
//	then the bytes of one client, in both directions
//
// And a client arrives at a published port. It says nothing at all:
//
//	client -> gateway:   (nothing — the name is in the handshake)
//	gateway -> client:   "TNT/1 200 ok\n"
//	then the bytes are the client's
//
// The client names the publish in the TLS handshake — SNI is
// <publish-id>.tnthub.app — so the gateway knows which port it wants
// before a byte of application data is exchanged. The publish record says
// what that publish opens, so there is nothing left for the client to
// say: a line saying it anyway could only disagree with the record.
//
// The name is also how the two kinds of caller are told apart. A client
// names a publish; a machine names the gateway.
type Gateway struct {
	store  *store.Store
	cert   tls.Certificate
	client *x509.CertPool
	logger *log.Logger

	// id names this gateway in the connections table.
	id string

	// platform is the API endpoint the gateway asks to wake a sleeping
	// box. Empty means the gateway was not told, and a public
	// connection to a sleeping box cannot wake it.
	platform string
	// publicTimeout is how long a public connection waits for a box.
	publicTimeout time.Duration

	ln   net.Listener
	addr string

	// mu guards the connections below.
	mu sync.Mutex
	// controls maps a publish id to the machine's control connection.
	controls map[string]*control
	// pending maps a work id to the connection waiting for it.
	pending map[string]chan *workConn
	// waking holds the boxes a public connection is waking, so a
	// hundred clients arriving at once wake a box once.
	waking map[string]*wakeCall
}

// wakeCall is one in-flight wake request shared by the public connections
// waiting on it. All of them get the same answer, including a refusal
// because the box is stopping.
type wakeCall struct {
	done chan struct{}
	err  error
}

// workConn is a connection a machine opened to carry one client's bytes.
//
// The gateway has to stay in the connection's handler until the client is
// done with it — otherwise the handler returns and the connection is
// closed underneath the client.
type workConn struct {
	conn net.Conn
	// done is closed when the client is finished with it.
	done chan struct{}
}

// control is a machine's control connection to the gateway.
//
// The machine registers there once and then waits: the gateway asks it
// for a connection whenever a client wants in.
type control struct {
	conn net.Conn
	br   *bufio.Reader
	// writeMu serialises the work requests: a connection has one writer
	// at a time.
	writeMu sync.Mutex
}

// request asks the machine for a connection to carry one client's bytes.
func (c *control) request(workID string) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err := fmt.Fprintf(c.conn, "%s %s work=%s\n", node.ProtocolVersion, node.VerbWork, workID)
	return err
}

// NewGateway prepares a gateway over the state behind the store.
//
// The certificate authority comes from the local PKI directory — the same
// one the platform issues client certificates from, which is what lets the
// two sides verify each other.
func NewGateway(store *store.Store) (*Gateway, error) {
	authority, err := pki.Load(pki.DefaultDir())
	if err != nil {
		return nil, err
	}

	issued, err := authority.IssueServer("tnt gateway", pki.ServerLifetime)
	if err != nil {
		return nil, err
	}
	cert, err := tls.X509KeyPair(issued.Certificate, issued.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("load the gateway certificate: %w", err)
	}

	// The gateway owns the connections table, and a gateway that starts
	// up has no connections: the ones its last life held died with it.
	// Their rows are dropped, so the platform does not go on counting
	// connections into boxes that nobody is in.
	if err := store.DropConnections(""); err != nil {
		return nil, fmt.Errorf("clear the connections of the last gateway: %w", err)
	}

	return &Gateway{
		store:    store,
		cert:     cert,
		client:   authority.Pool(),
		id:       gatewayID(),
		controls: map[string]*control{},
		pending:  map[string]chan *workConn{},
		waking:   map[string]*wakeCall{},
	}, nil
}

// gatewayID returns a name for this gateway.
//
// It is what the connections table says is holding a connection: a
// connection whose gateway has gone quiet is a connection nobody is
// using any more.
func gatewayID() string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return "gw_unknown"
	}
	return "gw_" + hex.EncodeToString(buf)
}

// NewGatewayAt opens a gateway over the database named by dsn.
//
// This is the constructor the command line uses: the client-side packages
// are not allowed to reach into the store, so the DSN is enough.
func NewGatewayAt(dsn string) (*Gateway, error) {
	return NewGateway(store.NewStore(dsn))
}

// SetLogger sends the tunnel log to w. Passing nil turns it off.
func (g *Gateway) SetLogger(w io.Writer) {
	if w == nil {
		g.logger = nil
		return
	}
	g.logger = log.New(w, "", log.LstdFlags|log.Lmicroseconds)
}

// SetPlatform records where the platform API is.
//
// The gateway needs it for one thing: waking a sleeping box when a public
// client arrives. The platform is the one that knows the machines.
func (g *Gateway) SetPlatform(endpoint string) {
	g.platform = strings.TrimRight(strings.TrimSpace(endpoint), "/")
}

// SetPublicTimeout says how long a public connection waits for a box.
//
// Zero means the default: a minute.
func (g *Gateway) SetPublicTimeout(d time.Duration) {
	g.publicTimeout = d
}

// waits returns how long a public connection may wait.
func (g *Gateway) waits() time.Duration {
	if g.publicTimeout > 0 {
		return g.publicTimeout
	}
	return publicWakeTimeout
}

// Listen opens the gateway's listener. An empty address means a loopback
// port the operating system picks.
func (g *Gateway) Listen(addr string) (net.Listener, error) {
	if addr == "" {
		addr = LoopbackAddr
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen for the gateway: %w", err)
	}
	g.ln = ln
	g.addr = ln.Addr().String()
	return ln, nil
}

// Addr returns the address the gateway listens on.
func (g *Gateway) Addr() string {
	return g.addr
}

// Serve accepts connections until the context is cancelled or the listener
// is closed.
func (g *Gateway) Serve(ctx context.Context, ln net.Listener) error {
	go func() {
		<-ctx.Done()
		ln.Close()
	}()

	// The connections are only as true as the gateway's last word about
	// them, so the gateway keeps saying that it is there.
	go g.heartbeat(ctx)

	for {
		raw, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go g.handle(raw)
	}
}

// heartbeat says the gateway is still there.
//
// The platform stops counting a connection whose gateway has gone quiet,
// so a gateway that is still holding connections has to say so.
func (g *Gateway) heartbeat(ctx context.Context) {
	ticker := time.NewTicker(connectionHeartbeat)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := g.store.TouchConnections(g.id); err != nil {
				g.logf("could not refresh the connections: %v", err)
			}
		}
	}
}

// Close stops the gateway.
func (g *Gateway) Close() error {
	if g.ln == nil {
		return nil
	}
	return g.ln.Close()
}

// handle serves one connection.
//
// The first line says which kind of connection this is: a machine
// registering a port, a machine opening a connection for a client, or a
// client arriving.
func (g *Gateway) handle(raw net.Conn) {
	defer raw.Close()

	conn := tls.Server(raw, g.tlsConfig())
	if err := conn.Handshake(); err != nil {
		return
	}

	state := conn.ConnectionState()
	from := raw.RemoteAddr().String()

	// A public name is the whole way in: TLS terminates here with the
	// wildcard certificate, no client certificate is asked for, and the
	// bytes are forwarded. The name is the address, not a credential.
	if publish, ok := g.publicPublish(state.ServerName); ok {
		g.public(conn, publish, from)
		return
	}

	if len(state.PeerCertificates) == 0 {
		return
	}
	// The account is the common name; that is what the platform put there
	// when it issued the certificate.
	leaf := state.PeerCertificates[0]
	account := leaf.Subject.CommonName

	// A certificate the platform signed but does not vouch for any more is
	// not a way in. The chain proves who signed it; the record proves the
	// platform still means it — which is what makes revocation reach a
	// certificate that has not expired yet.
	serial := leaf.SerialNumber.Text(16)
	if known, revoked := g.store.CertificateStatus(serial); !known || revoked {
		reason := "it is not one this platform issued"
		if known {
			reason = "it was revoked"
		}
		g.logf("refused account=%s serial=%s: %s", account, serial, reason)
		return
	}
	serverName := state.ServerName

	br := bufio.NewReader(conn)

	// A client names its publish; a machine names the gateway. That is
	// the whole difference, and it is settled before a byte is read.
	if label := publishLabel(serverName); label != "" {
		g.tunnel(conn, br, account, label, from)
		return
	}

	// The machine speaks first: it registers the port it publishes, or it
	// opens the connection that carries one client's bytes.
	line, err := br.ReadString('\n')
	if err != nil {
		return
	}

	if id, nodeID, port, ok := node.ParsePublish(line); ok {
		g.publish(conn, br, account, id, nodeID, port, from)
		return
	}
	if publishID, workID, ok := node.ParseWorkFrame(line); ok {
		g.work(conn, publishID, workID, from)
		return
	}

	g.logf("refused account=%s: the connection said nothing the gateway knows: %q",
		account, strings.TrimSpace(line))
}

// tlsConfig picks the certificate and the rules from the name in the
// handshake.
//
// One listener serves both kinds of caller. A name that belongs to a
// public publish gets the public certificate and no client certificate.
// Everything else is the private side: the platform's server certificate,
// and a client certificate the platform signed.
func (g *Gateway) tlsConfig() *tls.Config {
	internal := &tls.Config{
		Certificates: []tls.Certificate{g.cert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    g.client,
	}
	public := &tls.Config{
		Certificates: []tls.Certificate{g.cert},
		ClientAuth:   tls.NoClientCert,
	}
	return &tls.Config{
		Certificates: []tls.Certificate{g.cert},
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			if _, ok := g.publicPublish(hello.ServerName); ok {
				return public, nil
			}
			return internal, nil
		},
	}
}

// publicPublish resolves a server name to a public publish.
//
// The name is the publish's id: one label under tnthub.app, so the
// gateway knows which port the bytes go to before a byte of application
// data is exchanged.
func (g *Gateway) publicPublish(serverName string) (store.Publish, bool) {
	name := publishLabel(serverName)
	if name == "" {
		return store.Publish{}, false
	}
	publish, ok := g.store.FindPublish(name)
	if !ok || !publish.Public {
		return store.Publish{}, false
	}
	return publish, true
}

// publishLabel is the publish a server name names.
//
// A publish is one label under the domain: `<publish-id>.tnthub.app`. An
// empty string means the name is not a publish name — the gateway's own
// name, which is what a machine connects with.
func publishLabel(serverName string) string {
	name := strings.ToLower(strings.TrimSpace(serverName))
	if !strings.HasSuffix(name, publishSuffix) {
		return ""
	}
	label := strings.TrimSuffix(name, publishSuffix)
	if label == "" || strings.Contains(label, ".") {
		return ""
	}
	return label
}

// publish takes a machine's control connection.
//
// The machine may only publish a port the platform asked it to publish:
// the publish has to exist, the machine has to be one of the platform's
// own, and the machine has to be the one carrying the box.
//
// The publish belongs to the project that asked for the way in, and the
// machine is not that project: a machine carries boxes of other
// projects and publishes their ports on their behalf. So what says the
// machine may is not who owns the publish — it is that the machine is one
// of the platform's own, and that the platform put the box on it.
func (g *Gateway) publish(conn net.Conn, br *bufio.Reader, account, id, nodeID string, port int, from string) {
	publish, ok := g.store.FindPublish(id)
	if !ok {
		g.logf("refused publish id=%s: there is no such publish", id)
		conn.Write([]byte("TNT/2 404 no such publish\n"))
		return
	}
	if !g.isPlatformMachine(account) {
		g.logf("refused publish id=%s: %s is not a machine of the platform", id, account)
		conn.Write([]byte("TNT/2 403 refused\n"))
		return
	}
	box, ok := g.store.BoxByID(publish.Box)
	if !ok || box.Node != nodeID {
		g.logf("refused publish id=%s: this machine does not carry the box", id)
		conn.Write([]byte("TNT/2 403 refused\n"))
		return
	}
	if publish.Port != port {
		g.logf("refused publish id=%s: that is not the published port", id)
		conn.Write([]byte("TNT/2 404 no such port\n"))
		return
	}

	c := &control{conn: conn, br: br}

	g.mu.Lock()
	if old, ok := g.controls[id]; ok {
		delete(g.controls, id)
		go old.conn.Close()
	}
	g.controls[id] = c
	g.mu.Unlock()

	g.logf("published id=%s node=%s port=%d from=%s", id, nodeID, port, from)
	if _, err := conn.Write([]byte("TNT/2 200 ok\n")); err != nil {
		return
	}

	// The machine says nothing more: the gateway asks for connections
	// when a client comes in. Reading until it goes away is how the
	// gateway notices.
	io.Copy(io.Discard, br)

	g.mu.Lock()
	if current, ok := g.controls[id]; ok && current == c {
		delete(g.controls, id)
	}
	g.mu.Unlock()
	g.logf("unpublished id=%s", id)
}

// isPlatformMachine says whether an account is one of the platform's own
// machines.
//
// Only the system project may put a machine in a fleet, so the account
// that speaks for a machine is the platform's own. That is what tells a
// machine apart from a client: a client asks for a way in, a machine
// opens one.
func (g *Gateway) isPlatformMachine(account string) bool {
	project, ok := g.store.ProjectByID(account)
	return ok && project.System
}

// work takes the connection a machine opened for a client.
//
// The gateway asked for it over the control connection, so it is waiting
// for it under the work id.
func (g *Gateway) work(conn net.Conn, publishID, workID string, from string) {
	g.mu.Lock()
	ch, ok := g.pending[workID]
	g.mu.Unlock()
	if !ok {
		g.logf("refused work %s: nobody is waiting for it", workID)
		conn.Write([]byte("TNT/2 404 no such work\n"))
		return
	}

	if _, err := conn.Write([]byte("TNT/2 200 ok\n")); err != nil {
		return
	}
	g.logf("work %s for %s from=%s", workID, publishID, from)

	work := &workConn{conn: conn, done: make(chan struct{})}
	ch <- work

	// The connection belongs to the client now. Stay here until it is
	// done with it — the handler closing is what closes the connection.
	<-work.done
}

// tunnel carries a client's bytes into the published port.
//
// The client names the publish in the handshake, so the gateway knows which
// publish it wants before a byte of application data is exchanged. The
// record says what that publish opens, so the gateway asks the machine for
// a connection to carry those bytes and nothing more.
func (g *Gateway) tunnel(conn net.Conn, br *bufio.Reader, account, name string, from string) {
	publish, ok := g.store.FindPublish(name)
	if !ok {
		g.logf("refused account=%s publish=%s: there is no such publish", account, name)
		conn.Write([]byte("TNT/1 404 no such publish\n"))
		return
	}
	if publish.Project != account {
		g.logf("refused account=%s publish=%s: it is not this account's", account, name)
		conn.Write([]byte("TNT/1 404 no such publish\n"))
		return
	}

	g.mu.Lock()
	c, ok := g.controls[publish.ID]
	g.mu.Unlock()
	if !ok {
		g.logf("refused account=%s publish=%s: the machine is not publishing it", account, name)
		conn.Write([]byte("TNT/1 503 not published\n"))
		return
	}

	// The client is on its way into the box. It is written down before
	// the tunnel is up, because a box somebody is about to use must not
	// be put to sleep while the client is still on its way.
	connection := g.openConnection(publish, account, from)
	defer g.closeConnection(connection)

	// Ask the machine for a connection to carry this client's bytes.
	workID := workID()
	ch := make(chan *workConn, 1)

	g.mu.Lock()
	g.pending[workID] = ch
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.pending, workID)
		g.mu.Unlock()
	}()

	if err := c.request(workID); err != nil {
		g.logf("could not ask for a work connection: %v", err)
		conn.Write([]byte("TNT/1 503 not published\n"))
		return
	}

	var work *workConn
	select {
	case work = <-ch:
	case <-time.After(workTimeout):
		g.logf("the machine did not open a connection for %s", name)
		conn.Write([]byte("TNT/1 504 no answer\n"))
		return
	}
	defer close(work.done)
	defer work.conn.Close()

	g.logf("tunnel account=%s publish=%s port=%d from=%s", account, name, publish.Port, from)
	if _, err := conn.Write([]byte("TNT/1 200 ok\n")); err != nil {
		return
	}

	// The bytes are the client's from here on.
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		io.Copy(work.conn, br)
		closeWrite(work.conn)
	}()
	go func() {
		defer wg.Done()
		io.Copy(conn, work.conn)
		closeWrite(conn)
	}()

	wg.Wait()
}

// public carries a public client's bytes into the published port.
//
// There is no request frame: the client is an ordinary TLS client, and
// what it sends is the application's own protocol. The name in the
// handshake said which port, and the gateway does not parse anything
// after that.
//
// A box that is asleep has no control connection, so the gateway asks the
// platform to wake it and waits. A port that is not listening gets no
// work connection, and the gateway asks again until the public timeout —
// then the client's connection is closed. Publishing a port is not a
// promise that something is on the other end.
func (g *Gateway) public(conn net.Conn, publish store.Publish, from string) {
	// The client is on its way into the box. It is written down before
	// the tunnel is up, because a box somebody is about to use must not
	// be put to sleep while the client is still on its way.
	connection := g.openConnection(publish, publish.Project, from)
	defer g.closeConnection(connection)

	// The certificate is not the client's: a public publish has no
	// account. The connection belongs to the project that published the
	// port, which is what the connections table says.
	control, err := g.controlFor(publish)
	if err != nil {
		g.logf("public publish=%s: the box is not reachable", publish.ID)
		return
	}

	deadline := time.Now().Add(g.waits())
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			g.logf("public publish=%s: nothing answered on port %d before the timeout",
				publish.ID, publish.Port)
			return
		}
		attempt := publicAttemptTimeout
		if remaining < attempt {
			attempt = remaining
		}

		workID := workID()
		ch := make(chan *workConn, 1)
		g.mu.Lock()
		g.pending[workID] = ch
		g.mu.Unlock()

		if err := control.request(workID); err != nil {
			g.mu.Lock()
			delete(g.pending, workID)
			g.mu.Unlock()
			g.logf("public publish=%s: could not ask for a connection: %v", publish.ID, err)
			return
		}

		select {
		case work := <-ch:
			g.serveWork(conn, work, workID)
			return
		case <-time.After(attempt):
			g.mu.Lock()
			delete(g.pending, workID)
			g.mu.Unlock()
		}
	}
}

// serveWork pipes one client's bytes through a work connection.
func (g *Gateway) serveWork(conn net.Conn, work *workConn, workID string) {
	defer func() {
		g.mu.Lock()
		delete(g.pending, workID)
		g.mu.Unlock()
	}()
	defer close(work.done)
	defer work.conn.Close()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		io.Copy(work.conn, conn)
		closeWrite(work.conn)
	}()
	go func() {
		defer wg.Done()
		io.Copy(conn, work.conn)
		closeWrite(conn)
	}()
	wg.Wait()
}

// controlFor returns the machine's control connection for a publish,
// waking the box if there is none.
//
// A box that is stopping is asked for its final checkpoint and writer
// release first. The gateway keeps the client waiting and asks again
// until the box has stopped, then wakes it.
func (g *Gateway) controlFor(publish store.Publish) (*control, error) {
	if c := g.control(publish.ID); c != nil {
		return c, nil
	}

	deadline := time.Now().Add(g.waits())
	stoppingDeadline := time.Now().Add(stoppingWaitLimit)
	waitingStopping := false
	for {
		if c := g.control(publish.ID); c != nil {
			return c, nil
		}
		if waitingStopping {
			if time.Now().After(stoppingDeadline) {
				return nil, fmt.Errorf("the box stayed stopping before the timeout")
			}
		} else if time.Now().After(deadline) {
			return nil, fmt.Errorf("the box did not come up before the timeout")
		}

		err := g.wake(publish)
		if err == nil {
			if waitingStopping {
				deadline = time.Now().Add(g.waits())
			}
			return g.waitControl(publish.ID, deadline)
		}
		if errors.Is(err, errBoxStopping) {
			if !waitingStopping {
				g.logf("public publish=%s: the box is stopping — waiting for it to stop", publish.ID)
				waitingStopping = true
			}
			pause := stoppingPoll
			if remaining := time.Until(stoppingDeadline); remaining < pause {
				pause = remaining
			}
			if pause > 0 {
				time.Sleep(pause)
			}
			continue
		}
		if waitingStopping {
			deadline = time.Now().Add(g.waits())
		}
		g.logf("public publish=%s: could not wake the box: %v", publish.ID, err)
		return g.waitControl(publish.ID, deadline)
	}
}

// waitControl waits for a publish's control connection until the deadline.
func (g *Gateway) waitControl(publishID string, deadline time.Time) (*control, error) {
	for {
		if c := g.control(publishID); c != nil {
			return c, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the box did not come up before the timeout")
		}
		time.Sleep(publicPoll)
	}
}

// control returns a publish's control connection, if there is one.
func (g *Gateway) control(id string) *control {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.controls[id]
}

// wake asks the platform to bring a box up.
//
// A hundred clients arriving at once wake a box once: the first one
// makes the request and the others wait for it. They all still wait for
// the control connection, which is the thing that says the box is up.
func (g *Gateway) wake(publish store.Publish) error {
	g.mu.Lock()
	if call, ok := g.waking[publish.Box]; ok {
		g.mu.Unlock()
		select {
		case <-call.done:
			return call.err
		case <-time.After(wakeRequestTimeout):
			return fmt.Errorf("the box is already being woken")
		}
	}
	call := &wakeCall{done: make(chan struct{})}
	g.waking[publish.Box] = call
	g.mu.Unlock()

	err := g.postWake(publish.ID)
	call.err = err

	g.mu.Lock()
	delete(g.waking, publish.Box)
	close(call.done)
	g.mu.Unlock()

	return err
}

// postWake sends the wake request to the platform.
func (g *Gateway) postWake(publishID string) error {
	endpoint := g.platform
	if endpoint == "" {
		return fmt.Errorf("the platform endpoint is not known")
	}
	key, ok := g.store.InternalKey("wake")
	if !ok || key == "" {
		return fmt.Errorf("the platform has not written its wake key")
	}

	body, err := json.Marshal(map[string]string{"publish": publishID})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost,
		endpoint+"/internal/wake", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(internalKeyHeader, key)

	client := &http.Client{Timeout: wakeRequestTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var envelope struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&envelope)
		if resp.StatusCode == http.StatusConflict && envelope.Error.Code == api.CodeBoxStopping {
			return errBoxStopping
		}
		if msg := strings.TrimSpace(envelope.Error.Message); msg != "" {
			return fmt.Errorf("the platform answered %s: %s", resp.Status, msg)
		}
		return fmt.Errorf("the platform answered %s", resp.Status)
	}
	return nil
}

// openConnection records a client that is going into a box.
// The gateway is the one that sees the clients arrive and go, so it is the
// one that writes them down. The platform reads the table to know which
// boxes are in use: a box somebody is connected to is a box that stays
// awake.
func (g *Gateway) openConnection(publish store.Publish, project, from string) string {
	id := connectionID()
	connection := store.Connection{
		ID:      id,
		Box:     publish.Box,
		Publish: publish.ID,
		Project: project,
		Client:  from,
		Gateway: g.id,
	}
	if err := g.store.OpenConnection(connection); err != nil {
		g.logf("could not record the connection %s: %v", id, err)
		return ""
	}
	return id
}

// closeConnection forgets a client that has left a box.
//
// The client is out of the box, and the box is idle again.
func (g *Gateway) closeConnection(id string) {
	if id == "" {
		return
	}
	if err := g.store.CloseConnection(id); err != nil {
		g.logf("could not forget the connection %s: %v", id, err)
	}
}

// connectionID returns a random identifier for a connection.
func connectionID() string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return "con_unknown"
	}
	return "con_" + hex.EncodeToString(buf)
}

// closeWrite half-closes a connection, so the other side sees the end.
func closeWrite(conn net.Conn) {
	if c, ok := conn.(interface{ CloseWrite() error }); ok {
		c.CloseWrite()
		return
	}
	conn.Close()
}

// workID returns a random identifier for a work connection.
func workID() string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return "work_unknown"
	}
	return hex.EncodeToString(buf)
}

// logf writes one log line, if logging is on.
func (g *Gateway) logf(format string, args ...any) {
	if g.logger != nil {
		g.logger.Printf(format, args...)
	}
}
