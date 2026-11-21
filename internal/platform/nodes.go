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
	"net/http"
	"strings"
	"time"

	"tnthub.com/tnt/internal/node"
	"tnthub.com/tnt/internal/pki"
	"tnthub.com/tnt/internal/store"
)

// NodeChannel is the listener where fleet nodes hold their connection.
//
// It is the platform's control plane for machines: a node connects once
// and keeps the connection open, and while it is open the node is online.
// The platform marks it lost when the connection drops — there is no
// heartbeat timer to tune and no check-in to miss.
//
// The connection is TLS and the node presents a client certificate, the
// same one the gateway uses. The certificate says which account the node
// belongs to, so the token never travels here either.
type NodeChannel struct {
	store  *store.Store
	cert   tls.Certificate
	client *x509.CertPool
	logger *log.Logger

	// pingInterval is how often the platform says something on an idle
	// connection. A connection that has gone quiet is not enough to call
	// a node lost — the network may simply be slow — so the platform
	// writes, and a write to a dead peer is what tells the truth.
	pingInterval time.Duration

	ln   net.Listener
	addr string
}

// DefaultPingInterval is how often the platform pings an idle node.
const DefaultPingInterval = 15 * time.Second

// NewNodeChannel prepares a node channel over the state at path.
//
// The authority comes from the PKI directory next to the state file — the
// same one the platform issues client certificates from, which is what
// lets a node prove who it is.
func NewNodeChannel(statePath string) (*NodeChannel, error) {
	authority, err := pki.Load(pki.DirForState(statePath))
	if err != nil {
		return nil, err
	}

	issued, err := authority.IssueServer("tnt platform", pki.ServerLifetime)
	if err != nil {
		return nil, err
	}
	cert, err := tls.X509KeyPair(issued.Certificate, issued.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("load the node channel certificate: %w", err)
	}

	return &NodeChannel{
		store:        store.NewStore(statePath),
		cert:         cert,
		client:       authority.Pool(),
		pingInterval: DefaultPingInterval,
	}, nil
}

// SetPingInterval sets how often the platform pings an idle node.
//
// Zero turns the ping off. The tests shorten it; a deployment leaves it
// alone.
func (c *NodeChannel) SetPingInterval(d time.Duration) {
	c.pingInterval = d
}

// SetLogger sends the node log to w. Passing nil turns it off.
func (c *NodeChannel) SetLogger(w io.Writer) {
	if w == nil {
		c.logger = nil
		return
	}
	c.logger = log.New(w, "", log.LstdFlags|log.Lmicroseconds)
}

// Listen opens the channel's listener. An empty address means a loopback
// port the operating system picks.
func (c *NodeChannel) Listen(addr string) (net.Listener, error) {
	if addr == "" {
		addr = LoopbackAddr
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen for the node channel: %w", err)
	}
	c.ln = ln
	c.addr = ln.Addr().String()
	return ln, nil
}

// Addr returns the address the channel listens on.
func (c *NodeChannel) Addr() string {
	return c.addr
}

// Serve accepts connections until the context is cancelled or the listener
// is closed.
func (c *NodeChannel) Serve(ctx context.Context, ln net.Listener) error {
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
		go c.handle(raw)
	}
}

// Close stops the channel.
func (c *NodeChannel) Close() error {
	if c.ln == nil {
		return nil
	}
	return c.ln.Close()
}

// handle serves one node.
//
// The connection is held open on purpose: as long as it is there, the node
// is online. The only thing the platform reads from it is the first line —
// which fleet the node serves and what the machine is called.
func (c *NodeChannel) handle(raw net.Conn) {
	defer raw.Close()

	conn := tls.Server(raw, &tls.Config{
		Certificates: []tls.Certificate{c.cert},
		// The whole point: a connection without a certificate the
		// platform signed is not a connection at all.
		ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs:  c.client,
	})
	if err := conn.Handshake(); err != nil {
		return
	}

	state := conn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return
	}
	// The account is the common name; that is what the platform put
	// there when it issued the certificate.
	account := state.PeerCertificates[0].Subject.CommonName

	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil {
		return
	}
	req := node.ParseRequest(line)

	if _, err := c.store.RegisterNodeFor(account, req.Fleet, req.Host); err != nil {
		c.logf("refused account=%s fleet=%s host=%s: %v", account, req.Fleet, req.Host, err)
		conn.Write([]byte("TNT/1 403 refused\n"))
		return
	}

	c.logf("connected account=%s fleet=%s host=%s from=%s",
		account, req.Fleet, req.Host, raw.RemoteAddr().String())

	if _, err := conn.Write([]byte("TNT/1 200 ok\n")); err != nil {
		return
	}

	// Hold the connection open.
	if err := c.hold(conn, br); err != nil {
		c.logf("the node went away: %v", err)
	}

	if err := c.store.MarkNodeLost(req.Fleet, req.Host); err != nil {
		c.logf("could not mark the node lost: %v", err)
	}
	c.logf("disconnected account=%s fleet=%s host=%s", account, req.Fleet, req.Host)
}

// hold keeps the connection open until the node goes away.
//
// The node says nothing, so the platform pings: a write to a node that has
// gone is what tells the truth. A connection that merely went quiet is not
// enough — the network may be slow, and the node may still be there.
func (c *NodeChannel) hold(conn net.Conn, br *bufio.Reader) error {
	done := make(chan error, 1)
	go func() {
		for {
			if _, err := br.ReadString('\n'); err != nil {
				done <- err
				return
			}
		}
	}()

	var ping <-chan time.Time
	if c.pingInterval > 0 {
		ticker := time.NewTicker(c.pingInterval)
		defer ticker.Stop()
		ping = ticker.C
	}

	for {
		select {
		case err := <-done:
			return err
		case <-ping:
			if _, err := conn.Write([]byte("TNT/1 ping\n")); err != nil {
				return err
			}
		}
	}
}

// logf writes one log line, if logging is on.
func (c *NodeChannel) logf(format string, args ...any) {
	if c.logger != nil {
		c.logger.Printf(format, args...)
	}
}

// nodeChannelInfo is what the API tells a node about the channel.
type nodeChannelInfo struct {
	// Address is where the node channel listens.
	Address string `json:"address"`
}

// nodeChannelAddress returns the address a node should dial.
//
// The node learns it from the API rather than from a flag: the platform
// knows where its own control plane is, and in a real deployment that is
// not the address the API is reached at.
//
// A platform that listens on every interface says so with a wildcard
// address — "0.0.0.0" or "[::]". A node cannot dial that, so the host is
// taken from the request instead: the node reached the platform at some
// host, and the channel is on the same machine.
func (s *Server) nodeChannelAddress(r *http.Request) string {
	addr := s.nodeChannelAddr
	if addr == "" {
		addr = node.DefaultAddr
	}

	host, port, err := net.SplitHostPort(addr)
	if err != nil || !isWildcardHost(host) {
		return addr
	}

	if r == nil {
		return addr
	}
	if reqHost, _, err := net.SplitHostPort(r.Host); err == nil && reqHost != "" {
		return net.JoinHostPort(reqHost, port)
	}
	if r.Host != "" {
		return net.JoinHostPort(r.Host, port)
	}
	return addr
}

// isWildcardHost reports whether the host means "every interface".
func isWildcardHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" || host == "0.0.0.0" || host == "::" || host == "[::]" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsUnspecified()
	}
	return false
}

// writeNodeChannel answers with the node channel's address.
func (s *Server) writeNodeChannel(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, nodeChannelInfo{Address: s.nodeChannelAddress(r)})
}
