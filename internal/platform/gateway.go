package platform

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"time"

	"tnthub.com/tnt/internal/pki"
	"tnthub.com/tnt/internal/store"
)

// Gateway is a stand-in for the real gateway.
//
// It speaks the same scheme as the real one — TLS with the box in the SNI —
// and it asks for a **client certificate**, which is how it knows who is
// asking. The token never reaches this process: the client traded it for a
// certificate at the platform, and the certificate is what arrives in the
// handshake.
//
// The box it routes to is a local simulation rather than a real sandbox:
//   - port 22 echoes, so `tnt box ssh-proxy` has something to talk to
//   - any other port answers with a small HTTP response, so `curl` through
//     `tnt box port-forward` shows something recognisable
type Gateway struct {
	store  *store.Store
	cert   tls.Certificate
	client *x509.CertPool
	logger *log.Logger

	ln   net.Listener
	addr string
}

// NewGateway prepares a gateway over the state at the store's path.
//
// The certificate authority comes from the PKI directory next to the state
// file — the same one the platform issues client certificates from, which
// is what lets the two sides verify each other.
func NewGateway(store *store.Store) (*Gateway, error) {
	authority, err := pki.Load(pki.DirForState(store.Path()))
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

	return &Gateway{store: store, cert: cert, client: authority.Pool()}, nil
}

// NewGatewayAt opens a gateway over the state file at path.
//
// It is the constructor the command line uses: the client-side packages are
// not allowed to reach into the store, so the path is enough.
func NewGatewayAt(statePath string) (*Gateway, error) {
	return NewGateway(store.NewStore(statePath))
}

// SetLogger sends the tunnel log to w. Passing nil turns it off.
func (g *Gateway) SetLogger(w io.Writer) {
	if w == nil {
		g.logger = nil
		return
	}
	g.logger = log.New(w, "", log.LstdFlags|log.Lmicroseconds)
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

// Close stops the gateway.
func (g *Gateway) Close() error {
	if g.ln == nil {
		return nil
	}
	return g.ln.Close()
}

// NewLocalGateway starts a gateway on a loopback port, backed by the state
// file at path.
//
// This is the gateway the client opens when it was not told about a real
// one — the same scheme, the same certificates, just running next to the
// client instead of across the internet.
func NewLocalGateway(ctx context.Context, statePath string) (*Gateway, error) {
	gw, err := NewGatewayAt(statePath)
	if err != nil {
		return nil, err
	}
	ln, err := gw.Listen(LoopbackAddr)
	if err != nil {
		return nil, err
	}
	go gw.Serve(ctx, ln)
	return gw, nil
}

func (g *Gateway) handle(raw net.Conn) {
	defer raw.Close()

	conn := tls.Server(raw, &tls.Config{
		Certificates: []tls.Certificate{g.cert},
		// The whole point: a connection without a certificate the
		// platform signed is not a connection at all.
		ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs:  g.client,
	})
	if err := conn.Handshake(); err != nil {
		return
	}

	state := conn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return
	}
	// The account is the common name; that is what the platform put there
	// when it issued the certificate.
	account := state.PeerCertificates[0].Subject.CommonName
	boxName := strings.TrimSuffix(state.ServerName, ".tnthub.app")
	from := raw.RemoteAddr().String()

	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil {
		return
	}
	port := parseRequest(line)

	if _, ok := g.store.BoxByOwner(account, boxName); !ok {
		g.logf("refused account=%s box=%s port=%d from=%s", account, boxName, port, from)
		conn.Write([]byte("TNT/1 404 no such box\n"))
		return
	}

	g.logf("tunnel account=%s box=%s port=%d from=%s", account, boxName, port, from)
	if _, err := conn.Write([]byte("TNT/1 200 ok\n")); err != nil {
		return
	}

	if port == 22 {
		g.echo(conn, br)
		return
	}
	g.serveHTTP(conn, br, boxName, port)
}

// logf writes one log line, if logging is on.
func (g *Gateway) logf(format string, args ...any) {
	if g.logger != nil {
		g.logger.Printf(format, args...)
	}
}

// echo mirrors everything back, which is what a fake sshd would do.
func (g *Gateway) echo(conn net.Conn, br *bufio.Reader) {
	buf := make([]byte, 32*1024)
	for {
		n, err := br.Read(buf)
		if n > 0 {
			if _, werr := conn.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// serveHTTP answers with a small HTTP response describing the simulated box.
func (g *Gateway) serveHTTP(conn net.Conn, br *bufio.Reader, boxName string, port int) {
	// Read the request line, then whatever headers follow. A client may
	// send a bare request line with no newline and no headers, so the
	// reads have deadlines — waiting for a blank line that never comes
	// would hang the connection.
	conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	first, err := br.ReadString('\n')
	if err != nil && first == "" {
		return
	}

	conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	for {
		line, err := br.ReadString('\n')
		if err != nil || strings.TrimSpace(line) == "" {
			break
		}
	}
	conn.SetReadDeadline(time.Time{})

	body := fmt.Sprintf("TNT local box %q (simulated) on port %d\n", boxName, port)
	resp := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		len(body), body)
	conn.Write([]byte(resp))
}

// parseRequest pulls the port out of a request frame.
//
// Who is asking is not in the frame — that came from the certificate.
func parseRequest(line string) int {
	port := 0
	for _, field := range strings.Fields(strings.TrimSpace(line)) {
		if strings.HasPrefix(field, "port=") {
			fmt.Sscanf(strings.TrimPrefix(field, "port="), "%d", &port)
		}
	}
	return port
}
