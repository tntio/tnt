package platform

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"io"
	"math/big"
	"net"
	"strings"
	"time"

	"tnthub.com/tnt/internal/store"
)

// Gateway is an in-process stand-in for the real gateway.
//
// It speaks the same TLS+SNI scheme as the real one, so the client code
// path is identical — the only difference is that the box it routes to is a
// local simulation rather than a real sandbox.
//
// A simulated box answers:
//   - port 22 with an echo, so `tnt box ssh-proxy` has something to talk to
//   - any other port with a small HTTP response, so `curl` through
//     `tnt box port-forward` shows something recognisable
type Gateway struct {
	cert  tls.Certificate
	ln    net.Listener
	store *store.Store
}

// StartGateway starts the local gateway on a loopback port.
func StartGateway(store *store.Store) (*Gateway, error) {
	cert, err := selfSignedCert()
	if err != nil {
		return nil, err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for the local gateway: %w", err)
	}

	g := &Gateway{cert: cert, ln: ln, store: store}
	go g.serve()
	return g, nil
}

// NewLocalGateway starts the gateway on a loopback port, backed by the
// state file at path.
//
// This is the gateway the client opens when it was not told about a real
// one — the same scheme, the same routing, just running next to the
// client instead of across the internet.
func NewLocalGateway(statePath string) (*Gateway, error) {
	return StartGateway(store.NewStore(statePath))
}

// Addr returns the gateway address.
func (g *Gateway) Addr() string {
	return g.ln.Addr().String()
}

// TLSConfig returns a TLS config that trusts the local gateway.
func (g *Gateway) TLSConfig() *tls.Config {
	pool := x509.NewCertPool()
	if g.cert.Leaf != nil {
		pool.AddCert(g.cert.Leaf)
	}
	return &tls.Config{RootCAs: pool}
}

// Close stops the gateway.
func (g *Gateway) Close() error {
	return g.ln.Close()
}

func (g *Gateway) serve() {
	for {
		conn, err := g.ln.Accept()
		if err != nil {
			return
		}
		go g.handle(conn)
	}
}

func (g *Gateway) handle(raw net.Conn) {
	defer raw.Close()

	conn := tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{g.cert}})
	if err := conn.Handshake(); err != nil {
		return
	}

	// The box is identified by the SNI — exactly like the real gateway.
	boxName := strings.TrimSuffix(conn.ConnectionState().ServerName, ".tnthub.app")

	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil {
		return
	}

	port, token := parseRequest(line)

	if _, ok := g.store.BoxByName(token, boxName); !ok {
		conn.Write([]byte("TNT/1 404 no such box\n"))
		return
	}

	if _, err := conn.Write([]byte("TNT/1 200 ok\n")); err != nil {
		return
	}

	if port == 22 {
		g.echo(conn, br)
		return
	}
	g.serveHTTP(conn, br, boxName, port)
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

// parseRequest pulls the port and token out of a request frame.
func parseRequest(line string) (port int, token string) {
	for _, field := range strings.Fields(strings.TrimSpace(line)) {
		switch {
		case strings.HasPrefix(field, "port="):
			fmt.Sscanf(strings.TrimPrefix(field, "port="), "%d", &port)
		case strings.HasPrefix(field, "token="):
			token = strings.TrimPrefix(field, "token=")
		}
	}
	return port, token
}

// selfSignedCert makes a certificate for *.tnthub.app, so the client can
// verify the gateway the same way it would verify the real one.
func selfSignedCert() (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("generate key: %w", err)
	}

	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: "tnt local gateway"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              []string{"*.tnthub.app", "tnthub.app"},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("create certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("parse certificate: %w", err)
	}

	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, nil
}

var _ = io.EOF
