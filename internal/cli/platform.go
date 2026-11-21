package cli

import (
	"context"
	"crypto/tls"
	"fmt"
	"strings"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/gateway"
	"tnthub.com/tnt/internal/pki"
	"tnthub.com/tnt/internal/platform"
)

// The client speaks two protocols, and both of them go to a server:
//
//   - the platform API, over HTTP
//   - the gateway, over TLS with SNI
//
// It never opens the platform's state file itself. The server owns that.
// Without an endpoint the client starts the platform inside its own
// process and talks to that over a loopback socket, so the command line
// works offline without anything to set up.

// platformConn is a connection to a platform API server.
type platformConn struct {
	// client talks to the platform API.
	client *api.Client
	// endpoint is the base URL the client is talking to. It is the one
	// that was asked for, or the loopback address of the platform this
	// process started.
	endpoint string
	// cleanup stops whatever the connection started.
	cleanup func()
}

// close stops the connection.
func (c *platformConn) close() {
	if c.cleanup != nil {
		c.cleanup()
	}
}

// openPlatform connects the CLI to a platform API server.
//
// With an endpoint the client talks to that server — the real platform, or
// a `tnt server` running next to it. Without one it starts the platform
// inside this process, so the command line works with nothing set up.
func (g *globals) openPlatform(ctx context.Context, env *Env, token string) (*platformConn, error) {
	if g.endpoint != "" {
		return &platformConn{
			client:   &api.Client{Endpoint: g.endpoint, Token: token},
			endpoint: g.endpoint,
			cleanup:  func() {},
		}, nil
	}

	srv := platform.NewLocalServer(env.statePath())
	ln, err := srv.Listen(platform.LoopbackAddr)
	if err != nil {
		return nil, err
	}

	// The server runs until the command is done. Closing the listener is
	// what stops it.
	go srv.Serve(ctx, ln)

	endpoint := "http://" + ln.Addr().String() + platform.APIPrefix
	return &platformConn{
		client:   &api.Client{Endpoint: endpoint, Token: token},
		endpoint: endpoint,
		cleanup:  func() { ln.Close() },
	}, nil
}

// openTunnel returns the dialer for the box tunnel.
//
// The ticket into the gateway is a **client certificate**, not the token:
// the token is traded for one at the platform, and the gateway asks for the
// certificate during the TLS handshake. The token itself never goes near
// the gateway.
//
// gatewayAddress says where the gateway is.
//
// The platform knows: the machine published its port to the gateway the
// platform named, so the client has to go to the same one. A gateway named
// on the command line wins — a deployment may put an edge in front.
func (g *globals) gatewayAddress(fromPlatform string) string {
	if addr := strings.TrimSpace(g.gateway); addr != "" {
		return addr
	}
	return strings.TrimSpace(fromPlatform)
}

// openTunnel returns the dialer for the box tunnel.
//
// The ticket into the gateway is a **client certificate**, not the token:
// the token is traded for one at the platform, and the gateway asks for the
// certificate during the TLS handshake. The token itself never goes near
// the gateway.
//
// The address is the gateway's: there is no in-process gateway here,
// because the tunnel the client wants lives in the gateway the machine
// published to.
func (g *globals) openTunnel(ctx context.Context, env *Env, conn *platformConn, addr string) (*gateway.Dialer, func(), error) {
	issued, err := conn.client.IssueCertificate(ctx)
	if err != nil {
		return nil, nil, err
	}

	if env.Dialer != nil {
		// An injected dialer wins — that is how the tests point at a
		// fake. It still gets the certificate the platform issued, so the
		// exchange is part of what is being tested.
		cert, err := tls.X509KeyPair([]byte(issued.Certificate), []byte(issued.PrivateKey))
		if err != nil {
			return nil, nil, fmt.Errorf("load the client certificate: %w", err)
		}
		cfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if env.Dialer.TLSConfig != nil {
			cfg = env.Dialer.TLSConfig.Clone()
		}
		cfg.Certificates = []tls.Certificate{cert}
		dialer := *env.Dialer
		dialer.TLSConfig = cfg
		return &dialer, func() {}, nil
	}

	cfg, err := pki.ClientConfig(
		[]byte(issued.Certificate),
		[]byte(issued.PrivateKey),
		[]byte(issued.CA),
	)
	if err != nil {
		return nil, nil, err
	}

	if strings.TrimSpace(addr) == "" {
		return nil, nil, fmt.Errorf("the platform did not say where the gateway is — pass --gateway")
	}
	return &gateway.Dialer{Addr: addr, TLSConfig: cfg}, func() {}, nil
}
