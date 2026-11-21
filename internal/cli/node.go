package cli

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"os"
	"time"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/node"
	"tnthub.com/tnt/internal/pki"
)

// fleetConnect joins this machine to a fleet.
//
// It is a one-off: the machine registers itself as a node, the platform
// remembers it, and the local file records what it joined. The long-running
// half is `tnt fleet node`, which holds the connection open.
//
// The account is the one from the stored credential — there is no separate
// join token. The certificate the node later presents is derived from that
// same account, so the machine is the account's, and the platform holds it
// to the same rules as everything else that account does.
func fleetConnect(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet connect: %v\n", err)
		return ExitUsage
	}
	if len(args) != 0 {
		fmt.Fprintln(env.Stderr, "tnt fleet connect: expected no arguments")
		return ExitUsage
	}

	token, err := tokenFromStore(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet connect: %v\n", err)
		return ExitError
	}

	conn, err := g.openPlatform(ctx, env, token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet connect: %v\n", err)
		return ExitError
	}
	defer conn.close()

	fleet, err := nodeFleet(ctx, conn.client, g.fleet)
	if err != nil {
		reportAPIError(env, "tnt fleet connect", err)
		return ExitError
	}

	host := node.Host()
	registered, err := conn.client.RegisterNode(ctx, fleet.Name, host)
	if err != nil {
		reportAPIError(env, "tnt fleet connect", err)
		return ExitError
	}

	if err := node.SaveConfig(env.nodePath(), &node.Config{
		NodeID:   registered.ID,
		Fleet:    fleet.Name,
		Host:     host,
		Endpoint: conn.endpoint,
	}); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet connect: %v\n", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{
			"node_id": registered.ID,
			"fleet":   fleet.Name,
			"host":    host,
		})
	}

	fmt.Fprintf(env.Stdout, "Connected to fleet %s as node %s (host=%s)\n",
		fleet.Name, registered.ID, host)
	fmt.Fprintln(env.Stdout, "Run `tnt fleet node` to hold the connection open.")
	return ExitOK
}

// fleetDisconnect takes this machine out of the pool it joined.
//
// The machine leaves: the platform forgets the node, and the local record
// goes away with it. The boxes that ran on it keep their record — a
// workload does not vanish because its machine left the pool.
func fleetDisconnect(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet disconnect: %v\n", err)
		return ExitUsage
	}
	if len(args) != 0 {
		fmt.Fprintln(env.Stderr, "tnt fleet disconnect: expected no arguments")
		return ExitUsage
	}

	cfg, err := node.LoadConfig(env.nodePath())
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet disconnect: %v\n", err)
		return ExitError
	}

	token, err := tokenFromStore(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet disconnect: %v\n", err)
		return ExitError
	}

	conn, err := g.openPlatform(ctx, env, token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet disconnect: %v\n", err)
		return ExitError
	}
	defer conn.close()

	if err := conn.client.RemoveNode(ctx, cfg.Fleet, cfg.Host); err != nil {
		reportAPIError(env, "tnt fleet disconnect", err)
		return ExitError
	}

	if err := node.ClearConfig(env.nodePath()); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet disconnect: %v\n", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{
			"removed": cfg.Host,
			"fleet":   cfg.Fleet,
		})
	}

	fmt.Fprintf(env.Stdout, "Left fleet %s (machine %s)\n", cfg.Fleet, cfg.Host)
	return ExitOK
}

// fleetNode is the long-running half: it holds the connection to the
// platform open.
//
// While the connection is there the node is online; when it drops the
// platform marks the node lost and this reconnects. There is no heartbeat
// to send and no timer to tune — the connection is the heartbeat.
//
// The node proves who it is with a certificate, the same way a tunnel
// does: it trades the token for a certificate at the platform and presents
// it in the handshake.
func fleetNode(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", err)
		return ExitUsage
	}
	// The fleet is whatever `tnt fleet connect` decided, and it is in the
	// node file. Naming it again here would let the two disagree.
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", err)
		return ExitUsage
	}
	if len(args) != 0 {
		fmt.Fprintln(env.Stderr, "tnt fleet node: expected no arguments")
		return ExitUsage
	}
	if g.endpoint == "" {
		fmt.Fprintln(env.Stderr, "tnt fleet node: the node needs a platform endpoint — pass --endpoint or set TNT_BASE_URL")
		return ExitUsage
	}

	cfg, err := node.LoadConfig(env.nodePath())
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", err)
		return ExitError
	}

	token, err := tokenFromStore(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", err)
		return ExitError
	}

	conn, err := g.openPlatform(ctx, env, token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", err)
		return ExitError
	}
	defer conn.close()

	channel, err := conn.client.NodeChannel(ctx)
	if err != nil {
		reportAPIError(env, "tnt fleet node", err)
		return ExitError
	}

	fmt.Fprintf(env.Stdout, "node %s serving fleet %s, channel %s\n",
		cfg.Host, cfg.Fleet, channel.Address)

	// The certificate is short-lived, so it is fetched again before it
	// expires rather than letting the connection die on a schedule.
	var tlsCfg *tls.Config
	var expires time.Time

	for {
		if ctx.Err() != nil {
			return ExitOK
		}

		if tlsCfg == nil || time.Until(expires) < time.Hour {
			issued, err := conn.client.IssueCertificate(ctx)
			if err != nil {
				reportAPIError(env, "tnt fleet node", err)
				return ExitError
			}
			expires, err = time.Parse(time.RFC3339, issued.ExpiresAt)
			if err != nil {
				expires = time.Now().Add(pki.ClientLifetime)
			}
			tlsCfg, err = pki.ClientConfig(
				[]byte(issued.Certificate),
				[]byte(issued.PrivateKey),
				[]byte(issued.CA),
			)
			if err != nil {
				fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", err)
				return ExitError
			}
		}

		if err := holdNode(ctx, channel.Address, cfg, tlsCfg); err != nil {
			fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", err)
		}

		// A moment before trying again, so a platform that is down
		// does not turn into a spin.
		select {
		case <-ctx.Done():
			return ExitOK
		case <-time.After(2 * time.Second):
		}
	}
}

// holdNode opens the connection to the node channel and keeps it open.
//
// It returns when the connection drops; the caller reconnects.
func holdNode(ctx context.Context, address string, cfg *node.Config, tlsCfg *tls.Config) error {
	dialer := &node.Dialer{Addr: address, TLSConfig: tlsCfg}

	conn, err := dialer.Dial(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	// The read below blocks until something happens, so the context has
	// to be able to interrupt it: closing the connection is what makes
	// the read return and the daemon exit.
	go func() {
		<-ctx.Done()
		conn.Close()
	}()

	fmt.Fprintf(os.Stderr, "DEBUG daemon connected fleet=%s host=%s\n", cfg.Fleet, cfg.Host)
	br, reply, err := node.Handshake(conn, node.Request{Fleet: cfg.Fleet, Host: cfg.Host})
	if err != nil {
		return err
	}
	if err := reply.Err(); err != nil {
		return err
	}

	// The platform holds the connection open and says nothing until
	// something happens. Reading is how we find out that it ended.
	if _, err := io.Copy(io.Discard, br); err != nil {
		return fmt.Errorf("the node channel closed: %w", err)
	}
	return nil
}

// nodeFleet decides which fleet the node serves.
//
// An explicit --fleet wins. Otherwise the node serves the one fleet the
// account owns or joined — and refuses to guess when there is more than
// one.
func nodeFleet(ctx context.Context, client *api.Client, requested string) (*api.Fleet, error) {
	fleets, err := client.ListFleets(ctx)
	if err != nil {
		return nil, err
	}

	if requested != "" {
		for i := range fleets {
			if fleets[i].Name == requested {
				return &fleets[i], nil
			}
		}
		return nil, fmt.Errorf("fleet %q does not exist", requested)
	}

	joined := []api.Fleet{}
	for _, f := range fleets {
		if f.Access == api.AccessOwner || f.Access == api.AccessMember {
			joined = append(joined, f)
		}
	}
	switch len(joined) {
	case 0:
		return nil, fmt.Errorf("no fleet to serve — join one with `tnt fleet join`, or name one with --fleet")
	case 1:
		return &joined[0], nil
	default:
		return nil, fmt.Errorf("several fleets to serve — name one with --fleet")
	}
}

// nodePath returns the path of the local node file.
func (e *Env) nodePath() string {
	if e.NodePath != "" {
		return e.NodePath
	}
	return node.DefaultConfigPath()
}
