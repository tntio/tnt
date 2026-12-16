package cli

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/gateway"
)

// runFleet dispatches the fleet subcommands.
//
// A fleet is a pool of machines — the ones a project may put its
// sandboxes on. It is also the unit of access: the accounts on its member
// list — and everybody, when it is public — may place their own boxes on
// those machines. That is all it gives: a fleet is not a way into
// another project's boxes.
//
// A fleet has no owner: it belongs to the platform, and the system project
// manages it. Managing a fleet and using one are two different things:
// the system project manages every fleet, and it uses one only when it
// is on the member list or the fleet is public.
//
// The whole group belongs to the system project, and Run only gets here for
// one: for anybody else `tnt fleet` is an unknown command.
func runFleet(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) == 0 {
		fmt.Fprintln(env.Stderr, "tnt fleet: expected a subcommand (create, list, delete, join, connect, disconnect, node, service)")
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

	conn, err := g.connect(ctx, env)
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

// fleetList lists the fleets the current account manages.
//
// The system project manages them all: it creates them, puts machines in
// them and takes them away. What it may not do is use them for its own
// boxes unless it is on the member list — that is what the ACCESS column
// says.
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

	conn, err := g.connect(ctx, env)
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
	// fleet belongs to the platform, and the system project manages it.
	// ACCESS says whether this project may put its own boxes there.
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
		fmt.Fprintln(env.Stderr, "tnt fleet delete: expected exactly one fleet")
		return ExitUsage
	}

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet delete: %v\n", err)
		return ExitError
	}
	defer conn.close()

	fleet, err := resolveFleet(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt fleet delete", err)
		return ExitError
	}

	if err := conn.client.DeleteFleet(ctx, fleet.ID); err != nil {
		reportAPIError(env, "tnt fleet delete", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{"deleted": fleet.ID, "name": fleet.Name})
	}
	fmt.Fprintf(env.Stdout, "Fleet %s deleted\n", fleet.Name)
	return ExitOK
}

// fleetJoin puts a project on a fleet's member list.
//
// With no --project it is the current project; --project names any
// project by id, including one that belongs to somebody else.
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
		fmt.Fprintln(env.Stderr, "tnt fleet join: expected exactly one fleet")
		return ExitUsage
	}
	target := strings.TrimSpace(g.fleetJoinProject)
	if g.fleetJoinProjectSet && target == "" {
		fmt.Fprintln(env.Stderr, "tnt fleet join: --project needs a project id")
		return ExitUsage
	}

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet join: %v\n", err)
		return ExitError
	}
	defer conn.close()

	fleet, err := resolveFleet(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt fleet join", err)
		return ExitError
	}

	// Joining is adding a project to the fleet's member list: a member of
	// the collection, not a verb.
	joined, err := conn.client.AddFleetMember(ctx, fleet.ID, target)
	if err != nil {
		reportAPIError(env, "tnt fleet join", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, joined)
	}
	fmt.Fprintf(env.Stdout, "Joined fleet %s (id=%s)\n", joined.Name, joined.ID)
	return ExitOK
}
