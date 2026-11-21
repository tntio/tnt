package cli

import (
	"context"
	"fmt"

	"tnthub.com/tnt/internal/platform"
)

// DefaultServerAddr is the address the platform API server listens on.
//
// It is a loopback address on purpose: the server issues tokens to anyone
// who asks, so it has no business being reachable from outside the
// machine unless the user says so.
const DefaultServerAddr = "127.0.0.1:8080"

// DefaultNodeAddr is the address the node channel listens on.
//
// The node channel is the platform's control plane for machines: nodes
// connect to it and hold the connection open. It is TLS, because a node
// proves who it is with a certificate.
const DefaultNodeAddr = "127.0.0.1:8444"

// runServer starts the platform API server.
//
// The server is a stand-in for the platform: it speaks the same API, so the
// CLI can be pointed at it with --endpoint and exercise the real HTTP path
// while the platform itself does not exist yet.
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
	if len(args) != 0 {
		fmt.Fprintln(env.Stderr, "tnt server: expected no arguments")
		return ExitUsage
	}

	addr := g.addr
	if addr == "" {
		addr = DefaultServerAddr
	}

	statePath := g.state
	if statePath == "" {
		statePath = env.statePath()
	}

	srv := platform.NewLocalServer(statePath)

	// The request log goes to stderr, so stdout stays clean for the
	// banner — and for piping.
	if !g.quiet {
		srv.SetLogger(env.Stderr)
	}

	// The node channel is a second listener: the API is plain HTTP, the
	// channel is TLS because a node presents a certificate.
	nodeAddr := g.nodeAddr
	if nodeAddr == "" {
		nodeAddr = DefaultNodeAddr
	}
	channel, err := platform.NewNodeChannel(statePath)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt server: %v\n", err)
		return ExitError
	}
	if !g.quiet {
		channel.SetLogger(env.Stderr)
	}
	nodeLn, err := channel.Listen(nodeAddr)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt server: %v\n", err)
		return ExitError
	}
	srv.SetNodeChannelAddr(nodeLn.Addr().String())

	// The listener is opened before anything is printed, so the address
	// that goes out is the one that is really being served — including
	// the port when the user asked for port 0.
	ln, err := srv.Listen(addr)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt server: %v\n", err)
		return ExitError
	}

	listenAddr := ln.Addr().String()
	fmt.Fprintf(env.Stdout, "tnt server listening on %s\n", listenAddr)
	fmt.Fprintf(env.Stdout, "platform API base URL: http://%s%s\n", listenAddr, platform.APIPrefix)
	fmt.Fprintf(env.Stdout, "node channel: %s\n", nodeLn.Addr().String())
	fmt.Fprintf(env.Stdout, "state file: %s\n", statePath)

	// The channel is served next to the API: both go away together.
	go channel.Serve(ctx, nodeLn)

	if err := srv.Serve(ctx, ln); err != nil {
		fmt.Fprintf(env.Stderr, "tnt server: %v\n", err)
		return ExitError
	}
	return ExitOK
}
