package cli

import (
	"context"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/gateway"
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
			client:  &api.Client{Endpoint: g.endpoint, Token: token},
			cleanup: func() {},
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
		client:  &api.Client{Endpoint: endpoint, Token: token},
		cleanup: func() { ln.Close() },
	}, nil
}

// openGateway returns the dialer for the box tunnel.
//
// With an address the client talks to the real gateway. Without one it
// starts the gateway inside this process — the same TLS and SNI scheme, so
// the client code path does not change.
func (g *globals) openGateway(env *Env) (*gateway.Dialer, func(), error) {
	// An injected dialer wins — that is how the tests point at a fake.
	if env.Dialer != nil {
		return env.Dialer, func() {}, nil
	}

	if g.gateway != "" {
		d := gateway.NewDialer()
		d.Addr = g.gateway
		return d, func() {}, nil
	}

	gw, err := platform.NewLocalGateway(env.statePath())
	if err != nil {
		return nil, nil, err
	}
	return &gateway.Dialer{Addr: gw.Addr(), TLSConfig: gw.TLSConfig()}, func() { gw.Close() }, nil
}
