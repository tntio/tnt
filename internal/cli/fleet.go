package cli

import (
	"context"
	"fmt"
	"text/tabwriter"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/gateway"
)

// runFleet dispatches the fleet subcommands.
//
// A fleet is a group of sandboxes. It is also the unit of access: the
// accounts on its member list — and everybody, when it is public — may
// create and delete boxes in it. A fleet has no owner: it belongs to the
// platform, and every administrator manages it.
//
// The whole group belongs to administrators, and Run only gets here for
// one: for anybody else `tnt fleet` is an unknown command.
func runFleet(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) == 0 {
		fmt.Fprintln(env.Stderr, "tnt fleet: expected a subcommand (create, list, delete, join, connect, disconnect, node, service)")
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
	case "create", "list", "ls", "delete", "rm", "join", "connect", "disconnect", "node", "service":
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
	case "connect":
		return fleetConnect(ctx, g, rest, env)
	case "disconnect":
		return fleetDisconnect(ctx, g, rest, env)
	case "node":
		return fleetNode(ctx, g, rest, env)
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

	settings := api.FleetSettings{
		IdleMinutes:           g.idleMinutes,
		CPUs:                  g.cpus,
		MemoryMiB:             g.memoryMiB,
		OversubscriptionRatio: g.oversubscriptionRatio,
	}
	fleet, err := conn.client.CreateFleet(ctx, name, settings)
	if err != nil {
		reportAPIError(env, "tnt fleet create", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, fleet)
	}
	fmt.Fprintf(env.Stdout, "Fleet %s created (id=%s)\n", fleet.Name, fleet.ID)
	if fleet.IdleMinutes > 0 {
		fmt.Fprintf(env.Stdout, "boxes sleep after %d idle minutes\n", fleet.IdleMinutes)
	}
	if fleet.CPUs > 0 || fleet.MemoryMiB > 0 {
		fmt.Fprintf(env.Stdout, "each box gets %d CPUs and %d MiB\n", fleet.CPUs, fleet.MemoryMiB)
	}
	if fleet.OversubscriptionRatio > 0 {
		fmt.Fprintf(env.Stdout, "a machine is full at %.2f times its size\n", fleet.OversubscriptionRatio)
	}
	return ExitOK
}

// fleetList lists the fleets the current account can use.
func fleetList(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet list: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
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

	// NODES is the size of the pool — the machines serving it — and
	// BOXES is the work running on them. There is no owner column: a
	// fleet belongs to the platform, and every administrator manages it.
	w := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tID\tACCESS\tMEMBERS\tNODES\tBOXES")
	for _, f := range fleets {
		access := f.Access
		if access == "" {
			access = "unknown"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%d\n", f.Name, f.ID, access, f.Members, f.Nodes, f.Boxes)
	}
	if err := w.Flush(); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet list: %v\n", err)
		return ExitError
	}
	return ExitOK
}

// fleetDelete deletes a fleet.
func fleetDelete(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet delete: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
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
	if err := rejectFleetSettings(g); err != nil {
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

	// Joining is adding yourself to the fleet's member list: a member of
	// the collection, not a verb.
	fleet, err := conn.client.AddFleetMember(ctx, args[0], "")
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
