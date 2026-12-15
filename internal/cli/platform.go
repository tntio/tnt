package cli

import (
	"context"
	"crypto/tls"
	"fmt"
	"os"
	"strings"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/gateway"
	"gitea.com/tnthub/tnt/internal/platform"
	"gitea.com/tnthub/tnt/internal/project"
	"gitea.com/tnthub/tnt/internal/sign"
)

// The client speaks two protocols, and both of them go to a server:
//
//   - the platform API, over HTTP
//   - the gateway, over TLS with SNI
//
// It never opens the platform's database itself. The server owns that.
// Without an endpoint the client starts the platform inside its own
// process and talks to that over a loopback socket, so the command line
// works offline without anything to set up.

// platformConn is a connection to a platform API server.
type platformConn struct {
	// client talks to the platform API.
	client *api.Client
	// credential is the project the client speaks for. It is nil when
	// the client does not sign — which is only the case while a project
	// is being created.
	credential *project.Credential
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

// normalizeEndpoint turns a platform address into the API base URL.
//
// The version prefix is part of the protocol, not something to type: both
// `https://tnthub.com` and `https://tnthub.com/api/v1` mean the same
// platform. An address that already carries the prefix is kept as it is.
func normalizeEndpoint(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	raw = strings.TrimRight(raw, "/")
	if raw == "" {
		return ""
	}
	if strings.HasSuffix(raw, platform.APIPrefix) {
		return raw
	}
	return raw + platform.APIPrefix
}

// platformAddress turns an API base URL back into the address of the
// platform.
//
// This is what the user is given: where the platform is. The version
// prefix is the product's business — the CLI puts it on when it talks to
// the API, and takes it off when it remembers where the platform lives.
// The user never has to type it, and never sees it in their own files.
func platformAddress(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	raw = strings.TrimRight(raw, "/")
	if raw == "" {
		return ""
	}
	return strings.TrimSuffix(raw, platform.APIPrefix)
}

// openPlatform connects the CLI to a platform API server.
//
// With an endpoint the client talks to that server — the real platform, or
// a `tnt server` running next to it. Without one it starts the platform
// inside this process, so the command line works with nothing to set up.
//
// The client it returns does not sign: the caller says which project it
// speaks for.
func (g *globals) openPlatform(ctx context.Context, env *Env) (*platformConn, error) {
	if g.endpoint != "" {
		return &platformConn{
			client:   &api.Client{Endpoint: g.endpoint},
			endpoint: g.endpoint,
			cleanup:  func() {},
		}, nil
	}

	srv := platform.NewLocalServer(env.statePath())
	if repo := strings.TrimSpace(os.Getenv("TNT_BLOCK_REPOSITORY")); repo != "" {
		if err := srv.SetBlockRepository(repo); err != nil {
			return nil, err
		}
	}
	ln, err := srv.Listen(platform.LoopbackAddr)
	if err != nil {
		return nil, err
	}

	// The server runs until the command is done. Closing the listener is
	// what stops it.
	go srv.Serve(ctx, ln)

	endpoint := "http://" + ln.Addr().String() + platform.APIPrefix
	return &platformConn{
		client:   &api.Client{Endpoint: endpoint},
		endpoint: endpoint,
		cleanup:  func() { ln.Close() },
	}, nil
}

// openProject opens a connection that speaks for one project.
//
// The project may not be the current one: `tnt project rotate other` acts
// for the project it is given, not for the one the machine happens to be
// on.
func (g *globals) openProject(ctx context.Context, env *Env, cred *project.Credential) (*platformConn, error) {
	conn, err := g.openPlatform(ctx, env)
	if err != nil {
		return nil, err
	}
	conn.credential = cred
	conn.client.Project = cred.ID
	conn.client.Key = &cred.Key
	return conn, nil
}

// connect opens a connection that signs its requests.
//
// The project is resolved first: --project, then $TNT_PROJECT, then the
// current project of the machine.
//
// A machine with no project at all gets one. The first command a person
// runs should work without a setup step, so a default project is made —
// called "default" — and it becomes the current one. That is also why the
// first project on a fresh platform is its system project.
func (g *globals) connect(ctx context.Context, env *Env) (*platformConn, error) {
	cred, err := credentialFor(env, g.project)
	if err == nil {
		return g.openProject(ctx, env, cred)
	}
	if !isNotFound(err) {
		return nil, err
	}
	return g.createDefaultProject(ctx, env)
}

// createDefaultProject makes the project a machine starts with.
func (g *globals) createDefaultProject(ctx context.Context, env *Env) (*platformConn, error) {
	conn, err := g.openPlatform(ctx, env)
	if err != nil {
		return nil, err
	}

	key, err := sign.Generate()
	if err != nil {
		conn.close()
		return nil, err
	}
	name := defaultProjectName()
	created, err := conn.client.CreateProject(ctx, name, key.PublicKeyBase64())
	if err != nil {
		conn.close()
		return nil, err
	}
	if err := saveProject(env, name, created.ID, g.savedEndpoint(), key); err != nil {
		conn.close()
		return nil, err
	}

	cred := &project.Credential{
		Name:     name,
		ID:       created.ID,
		Endpoint: conn.endpoint,
		Key:      key,
	}
	conn.credential = cred
	conn.client.Project = cred.ID
	conn.client.Key = &key
	return conn, nil
}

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
// The ticket into the gateway is a **client certificate**, not the key:
// the project is traded for one at the platform, and the gateway asks for
// the certificate during the TLS handshake. The private key itself never
// goes near the gateway.
//
// The certificate is fetched by the dialer, once per connection, and
// replaced before it expires — a `port-forward` that runs all afternoon
// keeps working without anyone restarting it.
//
// The address is the gateway's: there is no in-process gateway here,
// because the tunnel the client wants lives in the gateway the machine
// published to.
func (g *globals) openTunnel(ctx context.Context, env *Env, conn *platformConn, addr string) (*gateway.Dialer, func(), error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, nil, fmt.Errorf("the platform did not say where the gateway is — pass --gateway")
	}

	// The certificate is short-lived, so it is fetched by the dialer: once
	// per new connection, and replaced before it expires. A port-forward
	// that runs all afternoon keeps working without a restart.
	source := newCertificateSource(conn.client)

	if env.Dialer != nil {
		// An injected dialer wins — that is how the tests point at a
		// fake. It still gets the certificate the platform issued, so the
		// exchange is part of what is being tested.
		base := env.Dialer
		dialer := *base
		dialer.TLSConfigFunc = func(ctx context.Context) (*tls.Config, error) {
			fresh, err := source.TLSConfig(ctx)
			if err != nil {
				return nil, err
			}
			if base.TLSConfig == nil {
				return fresh, nil
			}
			// Keep the injected trust settings; only the identity
			// changes from connection to connection.
			cfg := base.TLSConfig.Clone()
			cfg.Certificates = fresh.Certificates
			return cfg, nil
		}
		return &dialer, func() {}, nil
	}

	return &gateway.Dialer{
		Addr:          addr,
		TLSConfigFunc: source.TLSConfig,
	}, func() {}, nil
}
