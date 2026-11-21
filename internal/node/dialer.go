package node

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"strings"
)

// DefaultAddr is where the node channel listens when nothing says
// otherwise.
//
// It is a loopback address, like the platform API and the gateway: this
// is a mock, and the node runs on the same machine as the platform.
const DefaultAddr = "127.0.0.1:8444"

// Dialer opens TLS connections to the node channel.
type Dialer struct {
	// Addr is the node channel address, e.g. "127.0.0.1:8444".
	Addr string

	// TLSConfig is the TLS configuration. It carries the client
	// certificate the node presents and the authority it trusts.
	TLSConfig *tls.Config

	// DialContext opens the raw TCP connection. nil means net.Dialer.
	// Tests inject a custom dialer here.
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
}

// NewDialer returns a dialer for the default node channel.
func NewDialer() *Dialer {
	return &Dialer{Addr: DefaultAddr}
}

// Dial opens a TLS connection to the node channel.
//
// The returned connection has completed its handshake, so the caller can
// write the request frame immediately.
func (d *Dialer) Dial(ctx context.Context) (net.Conn, error) {
	addr := d.Addr
	if addr == "" {
		addr = DefaultAddr
	}

	dial := d.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}

	raw, err := dial(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("connect to the node channel %s: %w", addr, err)
	}

	cfg := &tls.Config{}
	if d.TLSConfig != nil {
		cfg = d.TLSConfig.Clone()
	}
	// The channel's certificate names the host it is reached at. The
	// node channel is not routed by name, so the address is the name.
	if cfg.ServerName == "" {
		if host, _, err := net.SplitHostPort(addr); err == nil && host != "" {
			cfg.ServerName = host
		}
	}

	conn := tls.Client(raw, cfg)
	if err := conn.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, fmt.Errorf("tls handshake with the node channel %s: %w", addr, err)
	}
	return conn, nil
}

// Host returns the machine's name, the way the node reports it.
func Host() string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		return "unknown"
	}
	return host
}
