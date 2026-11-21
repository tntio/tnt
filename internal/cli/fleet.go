package cli

import (
	"context"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/gateway"
)

// runFleet dispatches the fleet subcommands.
//
// A fleet is a group of sandboxes. It is also the unit of access: the
// accounts that may use a fleet may create and delete boxes in it, and
// only the account that created it may delete the fleet itself.
//
// The whole group belongs to administrators, and Run only gets here for
// one: for anybody else `tnt fleet` is an unknown command.
func runFleet(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) == 0 {
		fmt.Fprintln(env.Stderr, "tnt fleet: expected a subcommand (create, list, delete, join, service, agent)")
		return ExitUsage
	}

	// The token belongs to the auth group. The fleet commands take it
	// from the stored credential or $TNT_TOKEN, so pointing --token at
	// them is probably a mistake — say so instead of silently using it.
	if g.hasToken {
		fmt.Fprintln(env.Stderr, "tnt fleet: --token belongs to `tnt auth login`; fleet commands use the stored credential")
		return ExitUsage
	}

	if err := rejectServerFlags(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet: %v\n", err)
		return ExitUsage
	}

	sub := args[0]
	rest := args[1:]

	switch sub {
	case "create", "list", "ls", "delete", "rm", "join", "service", "agent":
	default:
		fmt.Fprintf(env.Stderr, "tnt fleet: unknown subcommand %q\n", sub)
		return ExitUsage
	}

	switch sub {
	case "create":
		return fleetCreate(ctx, g, rest, env)
	case "list", "ls":
		return fleetList(ctx, g, rest, env)
	case "delete", "rm":
		return fleetDelete(ctx, g, rest, env)
	case "join":
		return fleetJoin(ctx, g, rest, env)
	case "service":
		return runService(ctx, g, rest, env, "fleet")
	case "agent":
		return fleetAgent(ctx, g, rest, env)
	}
	return ExitUsage
}

// fleetCreate creates a fleet owned by the current account.
func fleetCreate(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet create: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet create: %v\n", err)
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt fleet create: expected exactly one fleet name")
		return ExitUsage
	}

	name := args[0]
	if err := gateway.ValidateName("fleet", name); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet create: %v\n", err)
		return ExitUsage
	}

	token, err := tokenFromStore(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet create: %v\n", err)
		return ExitError
	}

	conn, err := g.openPlatform(ctx, env, token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet create: %v\n", err)
		return ExitError
	}
	defer conn.close()

	fleet, err := conn.client.CreateFleet(ctx, name)
	if err != nil {
		reportAPIError(env, "tnt fleet create", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, fleet)
	}
	fmt.Fprintf(env.Stdout, "Fleet %s created (id=%s)\n", fleet.Name, fleet.ID)
	return ExitOK
}

// fleetList lists the fleets the current account can use.
func fleetList(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet list: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet list: %v\n", err)
		return ExitUsage
	}
	if len(args) != 0 {
		fmt.Fprintln(env.Stderr, "tnt fleet list: expected no arguments")
		return ExitUsage
	}

	token, err := tokenFromStore(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet list: %v\n", err)
		return ExitError
	}

	conn, err := g.openPlatform(ctx, env, token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet list: %v\n", err)
		return ExitError
	}
	defer conn.close()

	fleets, err := conn.client.ListFleets(ctx)
	if err != nil {
		reportAPIError(env, "tnt fleet list", err)
		return ExitError
	}
	if fleets == nil {
		fleets = []api.Fleet{}
	}

	if g.output == "json" {
		return reportJSON(env, fleets)
	}

	if len(fleets) == 0 {
		fmt.Fprintln(env.Stdout, "No fleets found.")
		return ExitOK
	}

	w := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tID\tOWNER\tACCESS\tBOXES")
	for _, f := range fleets {
		owner := f.OwnerLogin
		if owner == "" {
			owner = f.Owner
		}
		access := f.Access
		if access == "" {
			access = "unknown"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\n", f.Name, f.ID, owner, access, f.Boxes)
	}
	if err := w.Flush(); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet list: %v\n", err)
		return ExitError
	}
	return ExitOK
}

// fleetDelete deletes a fleet the current account owns.
func fleetDelete(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet delete: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet delete: %v\n", err)
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt fleet delete: expected exactly one fleet name")
		return ExitUsage
	}

	token, err := tokenFromStore(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet delete: %v\n", err)
		return ExitError
	}

	conn, err := g.openPlatform(ctx, env, token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet delete: %v\n", err)
		return ExitError
	}
	defer conn.close()

	if err := conn.client.DeleteFleet(ctx, args[0]); err != nil {
		reportAPIError(env, "tnt fleet delete", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{"deleted": args[0]})
	}
	fmt.Fprintf(env.Stdout, "Fleet %s deleted\n", args[0])
	return ExitOK
}

// fleetJoin joins the current account to a fleet.
func fleetJoin(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet join: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet join: %v\n", err)
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt fleet join: expected exactly one fleet name")
		return ExitUsage
	}

	token, err := tokenFromStore(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet join: %v\n", err)
		return ExitError
	}

	conn, err := g.openPlatform(ctx, env, token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet join: %v\n", err)
		return ExitError
	}
	defer conn.close()

	fleet, err := conn.client.JoinFleet(ctx, args[0])
	if err != nil {
		reportAPIError(env, "tnt fleet join", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, fleet)
	}
	fmt.Fprintf(env.Stdout, "Joined fleet %s (id=%s)\n", fleet.Name, fleet.ID)
	return ExitOK
}

// fleetAgent runs the fleet agent: it joins this machine to a fleet and
// keeps checking in.
//
// The agent is what the fleet service runs. It needs a platform endpoint,
// because it is a separate process — it cannot start a platform inside
// itself and expect it to stay.
func fleetAgent(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet agent: %v\n", err)
		return ExitUsage
	}
	if len(args) != 0 {
		fmt.Fprintln(env.Stderr, "tnt fleet agent: expected no arguments")
		return ExitUsage
	}
	if g.endpoint == "" {
		fmt.Fprintln(env.Stderr, "tnt fleet agent: the agent needs a platform endpoint — pass --endpoint or set TNT_BASE_URL")
		return ExitUsage
	}

	token, err := tokenFromStore(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet agent: %v\n", err)
		return ExitError
	}

	conn, err := g.openPlatform(ctx, env, token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet agent: %v\n", err)
		return ExitError
	}
	defer conn.close()

	fleet, err := agentFleet(ctx, conn.client, g.fleet)
	if err != nil {
		reportAPIError(env, "tnt fleet agent", err)
		return ExitError
	}

	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}

	node, err := conn.client.RegisterNode(ctx, fleet.Name, host)
	if err != nil {
		reportAPIError(env, "tnt fleet agent", err)
		return ExitError
	}

	fmt.Fprintf(env.Stdout, "fleet agent joined %s (node=%s, host=%s)\n", fleet.Name, node.ID, host)

	// Check in every 30 seconds until the agent is stopped. Checking in
	// is the same call as registering, so a node that restarts keeps its
	// identity.
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ExitOK
		case <-ticker.C:
			if _, err := conn.client.RegisterNode(ctx, fleet.Name, host); err != nil {
				fmt.Fprintf(env.Stderr, "tnt fleet agent: check in failed: %v\n", err)
			}
		}
	}
}

// agentFleet decides which fleet the agent serves.
//
// An explicit --fleet wins. Otherwise the agent serves the one fleet the
// account owns or joined — and refuses to guess when there is more than
// one.
func agentFleet(ctx context.Context, client *api.Client, requested string) (*api.Fleet, error) {
	if requested != "" {
		fleets, err := client.ListFleets(ctx)
		if err != nil {
			return nil, err
		}
		for i := range fleets {
			if fleets[i].Name == requested {
				return &fleets[i], nil
			}
		}
		return nil, fmt.Errorf("fleet %q does not exist", requested)
	}

	fleets, err := client.ListFleets(ctx)
	if err != nil {
		return nil, err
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
