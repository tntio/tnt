package cli

import (
	"context"
	"fmt"
	"strings"

	"gitea.com/tnthub/tnt/internal/platform"
	"gitea.com/tnthub/tnt/internal/store"
)

// DefaultServerAddr is the address the platform API server listens on.
//
// It is a loopback address on purpose: the server hands out projects to anyone
// who asks, so it has no business being reachable from outside the
// machine unless the user says so.
const DefaultServerAddr = "127.0.0.1:8080"

// runServer starts the platform API server.
//
// The server is a stand-in for the platform: it speaks the same API, so the
// CLI can be pointed at it with --endpoint and exercise the real HTTP path
// while the platform itself does not exist yet.
//
// Every server option comes from the YAML file named by --config; the
// command line takes no other server flags.
//
// `tnt server service …` manages the server as a long-running service
// instead of running it in the foreground.
func runServer(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) > 0 && args[0] == "service" {
		return runService(ctx, g, args[1:], env, "server")
	}

	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt server: %v\n", err)
		return ExitUsage
	}
	if err := rejectServerOptions(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt server: %v\n", err)
		return ExitUsage
	}
	if len(args) != 0 {
		fmt.Fprintln(env.Stderr, "tnt server: expected no arguments")
		return ExitUsage
	}

	configPath := DefaultServerConfigPath()
	if g.configSet {
		if strings.TrimSpace(g.config) == "" {
			fmt.Fprintln(env.Stderr, "tnt server: --config requires a file path")
			return ExitUsage
		}
		configPath = g.config
	}
	cfg, err := LoadServerConfig(configPath)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt server: %v\n", err)
		return ExitUsage
	}

	stateDSN, err := platform.ResolveStateDSN(cfg.Database.DSN)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt server: %v\n", err)
		return ExitError
	}

	srv := platform.NewLocalServer(stateDSN)
	srv.SetQuotas(platform.Quotas{
		MaxProjects:         cfg.Quotas.MaxProjects,
		MaxBlocksPerProject: cfg.Quotas.MaxBlocksPerProject,
		MaxBlockSizeBytes:   cfg.MaxBlockSizeBytes(),
	})

	if cfg.Blocks.Repository != "" {
		if err := srv.SetBlockRepository(cfg.Blocks.Repository); err != nil {
			fmt.Fprintf(env.Stderr, "tnt server: %v\n", err)
			return ExitUsage
		}
	}

	// The request log goes to stderr, so stdout stays clean for the
	// banner — and for piping.
	if cfg.RequestLogEnabled() {
		srv.SetLogger(env.Stderr)
	}

	// The gateway's address is what the machines are told to publish to,
	// and what the clients are told to dial: the platform knows where its
	// own data plane is.
	srv.SetGatewayAddr(cfg.Server.Gateway)

	// The listener is opened before anything is printed, so the address
	// that goes out is the one that is really being served — including
	// the port when the user asked for port 0.
	ln, err := srv.Listen(cfg.Server.Address)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt server: %v\n", err)
		return ExitError
	}

	listenAddr := ln.Addr().String()
	fmt.Fprintf(env.Stdout, "tnt server listening on %s\n", listenAddr)
	fmt.Fprintf(env.Stdout, "platform API base URL: http://%s%s\n", listenAddr, platform.APIPrefix)
	fmt.Fprintf(env.Stdout, "gateway: %s\n", cfg.Server.Gateway)
	fmt.Fprintf(env.Stdout, "state database: %s\n", store.RedactDSN(stateDSN))

	// The channel is served next to the API: both go away together.
	if err := srv.Serve(ctx, ln); err != nil {
		fmt.Fprintf(env.Stderr, "tnt server: %v\n", err)
		return ExitError
	}
	return ExitOK
}

// rejectServerOptions reports a server option given on the command line.
//
// Every server option moved into the configuration file, so the server
// has a single flag: --config. Saying which field the flag became turns a
// rejected old command line into an easy fix.
func rejectServerOptions(g *globals) error {
	for _, f := range []struct {
		given bool
		name  string
		field string
	}{
		{g.addrSet, "--addr", "server.address"},
		{g.gatewaySet, "--gateway", "server.gateway"},
		{g.stateSet, "--state", "database.dsn"},
		{g.quietSet, "--quiet", "logging.requests"},
		{g.blockRepositorySet, "--block-repository", "blocks.repository"},
		{g.publicTimeoutSet, "--public-timeout", ""},
	} {
		if !f.given {
			continue
		}
		if f.field == "" {
			return fmt.Errorf("%s belongs to `tnt gateway`", f.name)
		}
		return fmt.Errorf("%s moved to the configuration file — set %s there", f.name, f.field)
	}
	return nil
}
