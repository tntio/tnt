package cli

import (
	"context"
	"fmt"

	"gitea.com/tnthub/tnt/internal/gateway"
	"gitea.com/tnthub/tnt/internal/platform"
	"gitea.com/tnthub/tnt/internal/store"
)

// DefaultGatewayAddr is the address the gateway listens on.
//
// A loopback address, like the platform server: this is a mock, and the
// gateway is reached by `tnt box port-forward` on the same machine. Where a
// real gateway listens is a deployment decision.
const DefaultGatewayAddr = "127.0.0.1:8443"

// runGateway starts the box gateway.
//
// The gateway is the data plane: it carries the tunnel into a box. It does
// not take keys — a client proves who it is with a certificate the
// platform issued, and the gateway checks that certificate against the
// platform's authority.
//
// `tnt gateway service …` manages it as a long-running service instead of
// running it in the foreground.
func runGateway(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) > 0 && args[0] == "service" {
		return runService(ctx, g, args[1:], env, "gateway")
	}

	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt gateway: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt gateway: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt gateway: %v\n", err)
		return ExitUsage
	}
	if len(args) != 0 {
		fmt.Fprintln(env.Stderr, "tnt gateway: expected no arguments")
		return ExitUsage
	}

	addr := g.addr
	if addr == "" {
		addr = DefaultGatewayAddr
	}

	stateDSN, err := env.stateDSN(g.state)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt gateway: %v\n", err)
		return ExitError
	}

	gw, err := platform.NewGatewayAt(stateDSN)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt gateway: %v\n", err)
		return ExitError
	}

	// A public connection to a sleeping box is woken through the
	// platform: the gateway knows the name, the platform knows the
	// machines. The platform's address is the one the project already
	// remembers, so there is nothing else to configure.
	if g.endpoint != "" {
		gw.SetPlatform(g.endpoint)
	}
	if g.publicTimeoutSet {
		gw.SetPublicTimeout(g.publicTimeout)
	}

	// The tunnel log goes to stderr, so stdout stays clean for the banner.
	if !g.quiet {
		gw.SetLogger(env.Stderr)
	}

	// The listener is opened before anything is printed, so the address
	// that goes out is the one that is really being served.
	ln, err := gw.Listen(addr)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt gateway: %v\n", err)
		return ExitError
	}

	fmt.Fprintf(env.Stdout, "tnt gateway listening on %s\n", ln.Addr().String())
	fmt.Fprintf(env.Stdout, "publishes: <publish-id>%s\n", gateway.SNISuffix)
	fmt.Fprintf(env.Stdout, "state database: %s\n", store.RedactDSN(stateDSN))

	if err := gw.Serve(ctx, ln); err != nil {
		fmt.Fprintf(env.Stderr, "tnt gateway: %v\n", err)
		return ExitError
	}
	return ExitOK
}
