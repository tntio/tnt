// Package gateway talks to the TNTHub gateway.
//
// The gateway is the way in to a box. The trick that makes it work is TLS
// SNI: the connection is made to a single gateway address, and the
// **publish** is identified by the server name presented in the TLS
// handshake.
//
//	SNI = <publish-id>.tnthub.app
//
// A publish is one client's way into one port of one box: the client asks
// the platform for it, and the platform answers with a name. So the
// gateway sees which tunnel the client wants before a single byte of
// application data is exchanged, and it can route the connection without
// needing a session, a cookie, or a second round trip.
//
// **Who is asking is the client certificate.** The client trades its token
// for one at the platform and presents it in the same handshake, so the
// gateway knows the account before the tunnel opens and the token never
// travels to it.
package gateway

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strings"
)

// SNISuffix is the domain suffix used for published server names.
const SNISuffix = ".tnthub.app"

// DefaultAddr is the gateway address.
const DefaultAddr = "tnthub.app:443"

// PublishHost returns the TLS server name that identifies a publish.
//
// This is the whole routing scheme: one DNS name per publish, presented
// as SNI.
func PublishHost(publishID string) string {
	return publishID + SNISuffix
}

// ValidatePublishID checks that a publish id can be used in a server name.
//
// The id goes straight into SNI, so it has to be a plain DNS label —
// lowercase letters, digits and hyphens.
func ValidatePublishID(id string) error {
	return ValidateName("publish", id)
}

// ValidateBoxName checks that a box name can be used in a server name.
//
// The name goes straight into SNI, so it has to be a plain DNS label —
// lowercase letters, digits and hyphens. Anything else is rejected rather
// than silently mangled, because a mangled name would route to the wrong
// box (or to no box at all).
//
// A box name ends up in a host name and in a file path, so the rules are
// the strict ones: lowercase letters, digits and hyphens.
func ValidateBoxName(name string) error {
	return ValidateName("box", name)
}

// ValidateName checks that a name is a valid DNS label.
//
// Boxes and fleets are both named by a label, so they share the rules.
// The kind is only there so the message names the thing that is wrong.
func ValidateName(kind, name string) error {
	if name == "" {
		return fmt.Errorf("%s name is required", kind)
	}
	if len(name) > 63 {
		return fmt.Errorf("%s name %q is longer than 63 characters", kind, name)
	}
	if name[0] == '-' || name[len(name)-1] == '-' {
		return fmt.Errorf("%s name %q must not start or end with a hyphen", kind, name)
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '-':
		default:
			return fmt.Errorf("%s name %q must contain only lowercase letters, digits and hyphens", kind, name)
		}
	}
	return nil
}

// Dialer opens TLS connections to the gateway.
type Dialer struct {
	// Addr is the gateway address, e.g. "tnthub.app:443".
	Addr string

	// TLSConfig is the base TLS configuration. ServerName is overridden
	// per box; everything else (root CAs, client certificates) is kept.
	TLSConfig *tls.Config

	// TLSConfigFunc, when set, builds the configuration for each new
	// connection. It is how a long-running command keeps up with a
	// short-lived client certificate: the certificate is fetched again
	// when the config it is in is about to expire, and every connection
	// after that uses the fresh one. When it is nil, TLSConfig is used as
	// it is.
	TLSConfigFunc func(ctx context.Context) (*tls.Config, error)

	// DialContext opens the raw TCP connection. nil means net.Dialer.
	// Tests inject a custom dialer here.
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
}

// NewDialer returns a dialer for the default gateway.
func NewDialer() *Dialer {
	return &Dialer{Addr: DefaultAddr}
}

// Dial opens a TLS connection to the gateway for the given publish.
//
// The returned connection has completed its handshake, so the caller can
// write the request frame immediately.
func (d *Dialer) Dial(ctx context.Context, publishID string) (net.Conn, error) {
	if err := ValidatePublishID(publishID); err != nil {
		return nil, err
	}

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
		return nil, fmt.Errorf("connect to gateway %s: %w", addr, err)
	}

	var cfg *tls.Config
	switch {
	case d.TLSConfigFunc != nil:
		fresh, err := d.TLSConfigFunc(ctx)
		if err != nil {
			raw.Close()
			return nil, err
		}
		if fresh != nil {
			cfg = fresh.Clone()
		}
	case d.TLSConfig != nil:
		cfg = d.TLSConfig.Clone()
	}
	if cfg == nil {
		cfg = &tls.Config{}
	}
	// This is the routing: the gateway reads the server name to know
	// which publish the client wants.
	cfg.ServerName = PublishHost(publishID)

	conn := tls.Client(raw, cfg)
	if err := conn.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, fmt.Errorf("tls handshake with gateway %s: %w", addr, err)
	}
	return conn, nil
}

// PublishIDFromSNI extracts the publish id from a TLS server name.
//
// It is the inverse of PublishHost. The gateway uses it to work out which
// publish a connection is for; the CLI uses it in tests and when reporting
// what it is connected to.
func PublishIDFromSNI(sni string) (string, error) {
	if !strings.HasSuffix(sni, SNISuffix) {
		return "", fmt.Errorf("server name %q is not a publish name", sni)
	}
	id := strings.TrimSuffix(sni, SNISuffix)
	if err := ValidatePublishID(id); err != nil {
		return "", err
	}
	return id, nil
}
