package node

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitea.com/tnthub/tnt/internal/sshd"
)

// The data link: a machine publishes a port to the gateway.
//
// This is frp's shape, and it is the shape that works: the machine holds
// **one** control connection to the gateway and registers there once, and
// every client that comes in gets its own connection — a *work
// connection* — which the gateway asks for over the control connection.
//
// The frames:
//
//	machine -> gateway:  "TNT/2 publish id=pub-x node=nod_y port=80\n"
//	gateway -> machine:  "TNT/2 200 ok\n"
//	gateway -> machine:  "TNT/2 work 7f3a\n"
//	machine -> gateway:  "TNT/2 work id=pub-x work=7f3a\n"
//	then the bytes of one client, in both directions
//
// The machine never has to be reached: both connections go out from here.
//
// **Who is asking.** The machine presents the client certificate the
// platform issued for its account, so the gateway knows which account is
// publishing. The private key never travels to the gateway.
const (
	// ProtocolVersion is the framing version of the machine's link.
	ProtocolVersion = "TNT/2"

	// VerbPublish registers a published port.
	VerbPublish = "publish"
	// VerbWork asks for a work connection.
	VerbWork = "work"

	// retryWait is how long the machine waits before opening a control
	// connection that dropped again.
	retryWait = 2 * time.Second
)

// Publisher holds the published ports a machine offers.
//
// It is the machine's half of the data link: the platform says "publish
// this port", and the publisher registers it with the gateway and then
// opens a work connection whenever the gateway asks for one.
type Publisher struct {
	// TLSConfig returns the TLS configuration for a new connection. It
	// carries the client certificate the machine presents and the
	// authority it trusts.
	//
	// It is a function because the certificate is short-lived: a machine
	// that has been up for a day publishes with a fresh one.
	TLSConfig func(ctx context.Context) (*tls.Config, error)

	// Shell is the machine's SSH endpoint.
	//
	// A publish of a box's shell does not reach a port of the box: it
	// reaches this, and the session it carries runs in the box. It may
	// be nil — a machine without it simply has no shell to give.
	Shell *sshd.Server

	// Logf writes a line to the log. nil means no logging.
	Logf func(format string, args ...any)

	mu sync.Mutex
	// registerMu serialises registrations: the platform may ask for the
	// same publish twice — once because the box came up, once because
	// the box is already running — and the second one should not open a
	// second control connection.
	registerMu sync.Mutex
	// gateway is where the gateway listens, e.g. "127.0.0.1:8443". The
	// platform says so when the machine connects.
	gateway string
	// nodeID is this machine's id in the platform. The gateway checks it
	// against the publish: only the machine carrying the box may publish
	// its ports.
	nodeID string
	// controls maps a publish id to the connection that registered it.
	controls map[string]*controlConn
	// published maps a publish id to what it publishes, so a connection
	// that drops can be opened again.
	published map[string]publishedPort
}

// logf writes one log line, if logging is on.
func (p *Publisher) logf(format string, args ...any) {
	if p.Logf != nil {
		p.Logf(format, args...)
	}
}

// LocalDialer opens the connection into the box that a published port
// reaches.
//
// **The box is the one that connects.** The port is a port of the box, and
// the box has a network of its own: a service that listens only on the
// box's loopback is not reachable from out here, because the box's loopback
// is the box's own. So the machine goes into the box's network and
// connects from there.
//
// refresh asks the machine to look at the box again: it is what the
// publisher does when the connection it had stopped working. A box that
// was restarted has another address, and the machine is the only one that
// can say what it is.
type LocalDialer func(ctx context.Context, refresh bool) (net.Conn, error)

// publishedPort is what a publish offers: a port and the local endpoint
// it reaches — or the box's shell, which is not a port at all.
type publishedPort struct {
	port int
	// box is the box this publish reaches, by id.
	box string
	// local gives the connection into the box, right now.
	local LocalDialer
	// shell says the publish opens the box itself: the tunnel carries
	// an SSH session, and the session runs in the box.
	shell bool
}

// controlConn is the machine's control connection to the gateway.
type controlConn struct {
	conn net.Conn
	br   *bufio.Reader
}

// NewPublisher returns a publisher.
//
// The gateway's address is not known yet: the platform says so when the
// machine connects, and the machine does not have to be told the address
// of anything but the API.
func NewPublisher(tlsConfig func(ctx context.Context) (*tls.Config, error)) *Publisher {
	return &Publisher{
		TLSConfig: tlsConfig,
		controls:  map[string]*controlConn{},
		published: map[string]publishedPort{},
	}
}

// SetGateway says where the gateway listens.
func (p *Publisher) SetGateway(addr string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gateway = strings.TrimSpace(addr)
}

// SetNodeID says which machine this is.
func (p *Publisher) SetNodeID(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.nodeID = strings.TrimSpace(id)
}

// gatewayAddress returns where the gateway listens.
func (p *Publisher) gatewayAddress() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.gateway
}

// machineID returns this machine's id.
func (p *Publisher) machineID() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.nodeID
}

// Publish registers a published port with the gateway.
//
// The registration lives on a control connection that stays open: it is
// how the gateway asks for a work connection when a client comes in.
//
// The local endpoint is not a fixed string but a dialer: the box can move —
// the box was restarted — and the machine is asked again when that happens.
func (p *Publisher) Publish(ctx context.Context, id, box string, port int, local LocalDialer) error {
	p.registerMu.Lock()
	defer p.registerMu.Unlock()

	p.mu.Lock()
	_, already := p.controls[id]
	p.published[id] = publishedPort{port: port, box: box, local: local}
	p.mu.Unlock()

	// The platform may say the same thing twice: a box that came up is
	// registered, and the platform tells the machine again when it
	// reconciles. One control connection is enough.
	if already {
		return nil
	}
	return p.register(ctx, id, port)
}

// PublishShell publishes the box's shell.
//
// The tunnel does not reach a port of the box: it reaches the machine's
// SSH endpoint, and the box it belongs to goes with it. That is what
// keeps a project inside its own boxes — the box is named by the
// tunnel, not by the name on the SSH login.
func (p *Publisher) PublishShell(ctx context.Context, id, box string) error {
	p.mu.Lock()
	p.published[id] = publishedPort{box: box, shell: true}
	p.mu.Unlock()

	return p.register(ctx, id, 0)
}

// register opens the control connection for a published port.
func (p *Publisher) register(ctx context.Context, id string, port int) error {
	addr := p.gatewayAddress()
	if addr == "" {
		return fmt.Errorf("the gateway address is not known")
	}

	conn, br, err := p.dial(ctx, addr)
	if err != nil {
		return err
	}

	if err := WritePublish(conn, id, p.machineID(), port); err != nil {
		conn.Close()
		return err
	}

	reply, err := br.ReadString('\n')
	if err != nil {
		conn.Close()
		return fmt.Errorf("read the gateway's answer: %w", err)
	}
	if !strings.Contains(reply, " 200 ") {
		conn.Close()
		return fmt.Errorf("the gateway refused the publish: %s", strings.TrimSpace(reply))
	}

	control := &controlConn{conn: conn, br: br}

	p.mu.Lock()
	if old, ok := p.controls[id]; ok {
		delete(p.controls, id)
		go old.conn.Close()
	}
	p.controls[id] = control
	p.mu.Unlock()

	// The control connection outlives the call that made it: a caller's
	// context is a request, and the publish is not. `Unpublish` or
	// `Close` is what takes it down.
	go p.serve(context.Background(), control, id)
	return nil
}

// Unpublish stops publishing a port.
func (p *Publisher) Unpublish(id string) {
	p.mu.Lock()
	control, ok := p.controls[id]
	delete(p.controls, id)
	delete(p.published, id)
	p.mu.Unlock()
	if ok {
		control.conn.Close()
	}
}

// UnpublishBox stops publishing every port of a box.
//
// It is what happens when a box goes to sleep or goes away: the box is
// not running, so its names must stop working. The publish records stay —
// only the control connections go.
func (p *Publisher) UnpublishBox(box string) {
	p.registerMu.Lock()
	defer p.registerMu.Unlock()

	p.mu.Lock()
	controls := []*controlConn{}
	for id, entry := range p.published {
		if entry.box != box {
			continue
		}
		if control, ok := p.controls[id]; ok {
			controls = append(controls, control)
			delete(p.controls, id)
		}
		delete(p.published, id)
	}
	p.mu.Unlock()

	for _, control := range controls {
		control.conn.Close()
	}
}

// Close closes everything the machine holds open.
func (p *Publisher) Close() {
	p.mu.Lock()
	controls := p.controls
	p.controls = map[string]*controlConn{}
	p.mu.Unlock()
	for _, control := range controls {
		control.conn.Close()
	}
}

// serve waits for the gateway to ask for work connections.
//
// Every work connection carries one client's bytes, and it is a separate
// connection — so a machine can serve many clients at once, and a client
// that goes away does not take the others with it.
//
// A control connection that drops is opened again: a published port that
// stops being published is a port that quietly stops working.
func (p *Publisher) serve(ctx context.Context, control *controlConn, id string) {
	for {
		line, err := control.br.ReadString('\n')
		if err != nil {
			break
		}

		workID, ok := ParseWork(line)
		if !ok {
			continue
		}

		go p.openWork(ctx, id, workID)
	}

	// The connection is gone. Open it again, unless the publish was
	// taken away in the meantime.
	for ctx.Err() == nil {
		p.mu.Lock()
		entry, wanted := p.published[id]
		p.mu.Unlock()
		if !wanted {
			return
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(retryWait):
		}

		if err := p.register(ctx, id, entry.port); err == nil {
			return
		}
	}
}

// openWork opens the connection that carries one client's bytes.
//
// The gateway is waiting for it: it asked over the control connection and
// will not answer the client until this arrives.
func (p *Publisher) openWork(ctx context.Context, publishID, workID string) {
	addr := p.gatewayAddress()
	if addr == "" {
		return
	}

	p.mu.Lock()
	entry, wanted := p.published[publishID]
	p.mu.Unlock()
	if !wanted {
		return
	}

	// A publish of the box's shell does not reach a port of the box: it
	// reaches the machine's SSH endpoint, and the session it carries
	// runs in the box.
	if entry.shell {
		conn, br, err := p.dial(ctx, addr)
		if err != nil {
			return
		}
		if err := WriteWork(conn, publishID, workID); err != nil {
			conn.Close()
			return
		}
		reply, err := br.ReadString('\n')
		if err != nil {
			conn.Close()
			return
		}
		if !strings.Contains(reply, " 200 ") {
			conn.Close()
			return
		}
		if p.Shell == nil {
			p.logf("the publish %s wants a shell, and this machine has none", publishID)
			conn.Close()
			return
		}
		p.Shell.Accept(entry.box, conn)
		return
	}

	// The box is dialled first, and the work connection is only opened
	// once there is something to carry.
	//
	// That is what lets the gateway tell a port that is listening from
	// one that is not: a work connection that never arrives is a dial
	// that failed, and the gateway asks again instead of handing the
	// client a connection into nothing.
	localConn, err := p.dialLocal(ctx, entry.local)
	if err != nil {
		p.logf("nothing answered on %s:%d: %v", entry.box, entry.port, err)
		return
	}

	conn, br, err := p.dial(ctx, addr)
	if err != nil {
		localConn.Close()
		return
	}

	if err := WriteWork(conn, publishID, workID); err != nil {
		conn.Close()
		localConn.Close()
		return
	}

	reply, err := br.ReadString('\n')
	if err != nil {
		conn.Close()
		localConn.Close()
		return
	}
	if !strings.Contains(reply, " 200 ") {
		conn.Close()
		localConn.Close()
		return
	}

	// The bytes go both ways until one of them ends.
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		io.Copy(conn, localConn)
		closeWrite(conn)
	}()
	go func() {
		defer wg.Done()
		io.Copy(localConn, conn)
		closeWrite(localConn)
	}()

	wg.Wait()
	conn.Close()
	localConn.Close()
}

// dialLocal opens the connection into the box.
//
// The box is asked again when the first attempt fails: the box may have
// been restarted, and it has another address now. The machine is the only
// one that knows.
func (p *Publisher) dialLocal(ctx context.Context, local LocalDialer) (net.Conn, error) {
	if local == nil {
		return nil, fmt.Errorf("the publish has no way into the box")
	}

	conn, err := local(ctx, false)
	if err == nil {
		return conn, nil
	}

	conn, refreshErr := local(ctx, true)
	if refreshErr != nil {
		return nil, err
	}
	return conn, nil
}

// dial opens a TLS connection to the gateway.
func (p *Publisher) dial(ctx context.Context, addr string) (net.Conn, *bufio.Reader, error) {
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to the gateway %s: %w", addr, err)
	}

	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if p.TLSConfig != nil {
		fresh, err := p.TLSConfig(ctx)
		if err != nil {
			raw.Close()
			return nil, nil, err
		}
		if fresh != nil {
			cfg = fresh.Clone()
		}
	}
	if cfg.ServerName == "" {
		if host, _, err := net.SplitHostPort(addr); err == nil && host != "" {
			cfg.ServerName = machineServerName(host)
		}
	}

	conn := tls.Client(raw, cfg)
	if err := conn.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, nil, fmt.Errorf("tls handshake with the gateway %s: %w", addr, err)
	}
	return conn, bufio.NewReader(conn), nil
}

// machineServerName is the server name a machine presents to the gateway.
//
// The gateway tells a client from a machine by the server name: a client
// names its publish, a machine names the gateway. So the name a machine
// uses must not look like the name of a publish — a gateway that lives at
// `gw.tnthub.app` would be taken for a client, and the machine could never
// register.
//
// It is always the gateway's own name, no matter which address the machine
// dials. The server certificate carries `tnthub.app`, and using the name
// rather than the address lets a gateway be reached at an IP address too.
func machineServerName(string) string {
	return "tnthub.app"
}

// closeWrite half-closes a connection, so the other side sees the end.
func closeWrite(conn net.Conn) {
	if c, ok := conn.(interface{ CloseWrite() error }); ok {
		c.CloseWrite()
		return
	}
	conn.Close()
}

// WritePublish writes the publish frame.
//
// The machine says which node it is, so the gateway can check that the
// machine publishing the port is the one carrying the box.
//
// The port is zero for a publish of a box's shell: the session runs in
// the box, and there is no port of it to name.
func WritePublish(w io.Writer, id, nodeID string, port int) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("the publish needs an id")
	}
	if strings.TrimSpace(nodeID) == "" {
		return fmt.Errorf("the publish needs a node")
	}
	if port < 0 || port > 65535 {
		return fmt.Errorf("the publish needs a port")
	}
	_, err := fmt.Fprintf(w, "%s %s id=%s node=%s port=%d\n", ProtocolVersion, VerbPublish, id, nodeID, port)
	return err
}

// ParsePublish pulls the id, the node and the port out of a publish frame.
//
// It is the gateway's half: the gateway reads the frame and learns which
// name this tunnel is published under, and by which machine.
func ParsePublish(line string) (id string, nodeID string, port int, ok bool) {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) < 2 || fields[0] != ProtocolVersion || fields[1] != VerbPublish {
		return "", "", 0, false
	}
	for _, field := range fields[2:] {
		name, value, found := strings.Cut(field, "=")
		if !found {
			continue
		}
		switch name {
		case "id":
			id = value
		case "node":
			nodeID = value
		case "port":
			n, err := strconv.Atoi(value)
			if err != nil {
				return "", "", 0, false
			}
			port = n
		}
	}
	if id == "" || nodeID == "" {
		return "", "", 0, false
	}
	return id, nodeID, port, true
}

// WriteWork writes the work frame: this connection carries the work
// connection the gateway asked for.
func WriteWork(w io.Writer, publishID, workID string) error {
	if strings.TrimSpace(publishID) == "" {
		return fmt.Errorf("the work connection needs a publish")
	}
	if strings.TrimSpace(workID) == "" {
		return fmt.Errorf("the work connection needs an id")
	}
	_, err := fmt.Fprintf(w, "%s %s id=%s work=%s\n", ProtocolVersion, VerbWork, publishID, workID)
	return err
}

// ParseWorkFrame pulls the publish and the work id out of the frame a
// machine opens a connection with.
//
// It is the gateway's half: the gateway asked for the connection, and the
// machine says which work it is.
func ParseWorkFrame(line string) (publishID string, workID string, ok bool) {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) < 2 || fields[0] != ProtocolVersion || fields[1] != VerbWork {
		return "", "", false
	}
	for _, field := range fields[2:] {
		name, value, found := strings.Cut(field, "=")
		if !found {
			continue
		}
		switch name {
		case "id":
			publishID = value
		case "work":
			workID = value
		}
	}
	if publishID == "" || workID == "" {
		return "", "", false
	}
	return publishID, workID, true
}

// ParseWork pulls the work id out of the gateway's request.
//
// It is the machine's half: the gateway asks for a connection, and the
// machine opens one.
func ParseWork(line string) (workID string, ok bool) {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) < 2 || fields[0] != ProtocolVersion || fields[1] != VerbWork {
		return "", false
	}
	for _, field := range fields[2:] {
		name, value, found := strings.Cut(field, "=")
		if !found {
			continue
		}
		if name == "work" {
			workID = value
		}
	}
	if workID == "" {
		return "", false
	}
	return workID, true
}
