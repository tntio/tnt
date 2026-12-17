package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/gateway"
)

// eventCount is how many events `tnt box events` shows.
//
// Ten is what a person reads: what just happened, and what happened
// before that.
const eventCount = 10

// runBox dispatches the box subcommands.
func runBox(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) == 0 {
		fmt.Fprintln(env.Stderr, "tnt box: expected a subcommand (create, list, delete, start, stop, ssh, port-forward, publish, unpublish, events, connections)")
		return ExitUsage
	}

	if err := rejectServerFlags(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box: %v\n", err)
		return ExitUsage
	}

	sub := args[0]
	rest := args[1:]

	switch sub {
	case "create":
		return boxCreate(ctx, g, rest, env)
	case "list", "ls":
		return boxList(ctx, g, rest, env)
	case "delete", "rm":
		return boxDelete(ctx, g, rest, env)
	case "start":
		return boxStart(ctx, g, rest, env)
	case "stop":
		return boxStop(ctx, g, rest, env)
	case "ssh":
		return boxSSH(ctx, g, rest, env)
	case "port-forward":
		return boxPortForward(ctx, g, rest, env)
	case "publish":
		return boxPublish(ctx, g, rest, env)
	case "unpublish":
		return boxUnpublish(ctx, g, rest, env)
	case "events", "history":
		return boxEvents(ctx, g, rest, env)
	case "connections":
		return boxConnections(ctx, g, rest, env)
	default:
		fmt.Fprintf(env.Stderr, "tnt box: unknown subcommand %q\n", sub)
		return ExitUsage
	}
}

// boxEvents shows what happened to a box.
//
// The state says where the box is; the events say how it got there. The
// newest are first: what just happened is what a person is asking about.
func boxEvents(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box events: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box events: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box events: %v\n", err)
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt box events: expected exactly one box name")
		return ExitUsage
	}

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box events: %v\n", err)
		return ExitError
	}
	defer conn.close()

	box, err := resolveBox(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt box events", err)
		return ExitError
	}

	events, err := conn.client.ListEvents(ctx, box.ID, eventCount)
	if err != nil {
		reportAPIError(env, "tnt box events", err)
		return ExitError
	}
	if events == nil {
		events = []api.Event{}
	}

	if g.output == "json" {
		return reportJSON(env, events)
	}

	if len(events) == 0 {
		fmt.Fprintln(env.Stdout, "No events yet.")
		return ExitOK
	}

	w := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprint(w, "WHEN\tKIND\tMESSAGE\n")
	for _, e := range events {
		fmt.Fprintf(w, "%s\t%s\t%s\n", e.At, e.Kind, e.Message)
	}
	if err := w.Flush(); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box events: %v\n", err)
		return ExitError
	}
	return ExitOK
}

// boxConnections shows who is connected to a box.
//
// The connections are the gateway's picture of who is in the box right
// now: a client that arrives is written down, and it is forgotten when it
// goes. A box somebody is connected to is a box that stays awake — this
// is the list the platform looks at before it puts a box to sleep.
func boxConnections(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box connections: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box connections: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box connections: %v\n", err)
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt box connections: expected exactly one box name")
		return ExitUsage
	}

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box connections: %v\n", err)
		return ExitError
	}
	defer conn.close()

	box, err := resolveBox(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt box connections", err)
		return ExitError
	}

	connections, err := conn.client.ListConnections(ctx, box.ID)
	if err != nil {
		reportAPIError(env, "tnt box connections", err)
		return ExitError
	}
	if connections == nil {
		connections = []api.Connection{}
	}

	if g.output == "json" {
		return reportJSON(env, connections)
	}

	if len(connections) == 0 {
		fmt.Fprintln(env.Stdout, "Nobody is connected.")
		return ExitOK
	}

	w := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprint(w, "SINCE\tCLIENT\tPROJECT\n")
	for _, c := range connections {
		fmt.Fprintf(w, "%s\t%s\t%s\n", c.Since, c.Client, c.Project)
	}
	if err := w.Flush(); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box connections: %v\n", err)
		return ExitError
	}
	return ExitOK
}

// boxList lists the boxes that belong to the current account.
func boxList(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box list: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box list: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box list: %v\n", err)
		return ExitUsage
	}
	if len(args) != 0 {
		fmt.Fprintln(env.Stderr, "tnt box list: expected no arguments")
		return ExitUsage
	}

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box list: %v\n", err)
		return ExitError
	}
	defer conn.close()

	boxes, err := conn.client.ListBoxes(ctx)
	if err != nil {
		reportAPIError(env, "tnt box list", err)
		return ExitError
	}
	if boxes == nil {
		boxes = []api.Box{}
	}

	if g.output == "json" {
		return reportJSON(env, boxes)
	}

	if len(boxes) == 0 {
		fmt.Fprintln(env.Stdout, "No boxes found.")
		return ExitOK
	}

	// A table, like kubectl: the name is what people read, the id and the
	// state are what they copy.
	//
	// The FLEET and NODE columns are there when the platform tells us
	// them, which it only does for the system project: an ordinary project
	// does not see the concept at all. The node is the machine the box
	// runs on.
	showFleet := false
	showNode := false
	for _, b := range boxes {
		if b.Fleet != "" {
			showFleet = true
		}
		if b.NodeHost != "" {
			showNode = true
		}
	}

	w := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprint(w, "NAME\tID\tSTATE")
	if showFleet {
		fmt.Fprint(w, "\tFLEET")
	}
	if showNode {
		fmt.Fprint(w, "\tNODE")
	}
	fmt.Fprintln(w, "")

	for _, b := range boxes {
		state := b.State
		if state == "" {
			state = "unknown"
		}
		fmt.Fprintf(w, "%s\t%s\t%s", b.Name, b.ID, state)
		if showFleet {
			fleet := b.Fleet
			if fleet == "" {
				fleet = "-"
			}
			fmt.Fprintf(w, "\t%s", fleet)
		}
		if showNode {
			host := b.NodeHost
			if host == "" {
				host = "-"
			}
			fmt.Fprintf(w, "\t%s", host)
		}
		fmt.Fprintln(w, "")
	}
	if err := w.Flush(); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box list: %v\n", err)
		return ExitError
	}
	return ExitOK
}

// boxDelete deletes a sandbox.
//
// Only the project that owns the box may delete it: a project is the unit
// of isolation, and a box that sits on the machines of a fleet somebody
// else may use is still that project's box.
func boxDelete(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box delete: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box delete: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box delete: %v\n", err)
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt box delete: expected exactly one box name")
		return ExitUsage
	}

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box delete: %v\n", err)
		return ExitError
	}
	defer conn.close()

	box, err := resolveBox(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt box delete", err)
		return ExitError
	}

	if err := conn.client.DeleteBox(ctx, box.ID); err != nil {
		reportAPIError(env, "tnt box delete", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{"deleted": box.ID, "name": box.Name})
	}
	fmt.Fprintf(env.Stdout, "Box %s deleted\n", box.Name)
	return ExitOK
}

// boxStart starts a sandbox by hand.
//
// A box wakes up when somebody connects to it, and it falls asleep when
// nobody has been in it for a while. This is the other half: the box is
// started now, and it stays up until it is stopped or it falls asleep on
// its own.
func boxStart(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box start: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box start: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box start: %v\n", err)
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt box start: expected exactly one box name")
		return ExitUsage
	}

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box start: %v\n", err)
		return ExitError
	}
	defer conn.close()

	box, err := resolveBox(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt box start", err)
		return ExitError
	}

	// A box that is already up stays up: there is nothing to start.
	alreadyRunning := box.State == api.BoxStateRunning

	started, err := conn.client.StartBox(ctx, box.ID)
	if err != nil {
		reportAPIError(env, "tnt box start", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, started)
	}
	if alreadyRunning {
		fmt.Fprintf(env.Stdout, "Box %s is already running (id=%s, state=%s)\n",
			started.Name, started.ID, boxState(started.State))
		return ExitOK
	}
	fmt.Fprintf(env.Stdout, "Box %s started (id=%s, state=%s)\n",
		started.Name, started.ID, boxState(started.State))
	return ExitOK
}

// boxStop puts a sandbox to sleep by hand.
//
// The container stops and the files are kept: the box is asleep, not
// gone, and the next start brings it back.
func boxStop(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box stop: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box stop: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box stop: %v\n", err)
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt box stop: expected exactly one box name")
		return ExitUsage
	}

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box stop: %v\n", err)
		return ExitError
	}
	defer conn.close()

	box, err := resolveBox(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt box stop", err)
		return ExitError
	}

	// A box that is already asleep stays asleep: there is nothing to
	// stop.
	alreadyAsleep := box.State == api.BoxStateSuspend

	stopped, err := conn.client.StopBox(ctx, box.ID)
	if err != nil {
		reportAPIError(env, "tnt box stop", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, stopped)
	}
	if alreadyAsleep {
		fmt.Fprintf(env.Stdout, "Box %s is already asleep (id=%s, state=%s)\n",
			stopped.Name, stopped.ID, boxState(stopped.State))
		return ExitOK
	}
	fmt.Fprintf(env.Stdout, "Box %s stopped (id=%s, state=%s)\n",
		stopped.Name, stopped.ID, boxState(stopped.State))
	return ExitOK
}

// boxState is what a box's state reads as when it is not known.
func boxState(state string) string {
	if state == "" {
		return "unknown"
	}
	return state
}

// boxCreate creates a sandbox.
//
// The client does not choose the fleet: the platform puts the box into the
// newest fleet the account may use, and says nothing about it to an
// ordinary project. There is no --fleet here for that reason.
func boxCreate(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box create: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box create: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box create: %v\n", err)
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt box create: expected exactly one box name")
		return ExitUsage
	}

	name := args[0]

	if g.blockSet && g.fromSet {
		fmt.Fprintln(env.Stderr, "tnt box create: --block and --from cannot be used together")
		return ExitUsage
	}
	if g.blockSet && strings.TrimSpace(g.block) == "" {
		fmt.Fprintln(env.Stderr, "tnt box create: --block needs a block name")
		return ExitUsage
	}
	if g.fromSet && strings.TrimSpace(g.from) == "" {
		fmt.Fprintln(env.Stderr, "tnt box create: --from needs a block name")
		return ExitUsage
	}
	from := g.from
	fromSet := g.fromSet
	if !g.blockSet && !fromSet {
		from = api.DefaultBoxFrom
		fromSet = true
	}

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box create: %v\n", err)
		return ExitError
	}
	defer conn.close()

	blockID := ""
	if g.blockSet {
		block, err := resolveBlock(ctx, conn.client, g.block)
		if err != nil {
			reportAPIError(env, "tnt box create", err)
			return ExitError
		}
		blockID = block.ID
	}
	fromID := ""
	if fromSet {
		var parent api.Block
		if !g.blockSet && !g.fromSet {
			parent, err = resolveDefaultRootfsBlock(ctx, conn.client)
		} else {
			parent, err = resolveFromBlock(ctx, conn.client, from)
		}
		if err != nil {
			reportAPIError(env, "tnt box create", err)
			return ExitError
		}
		fromID = parent.ID
	}
	var box *api.Box
	if fromSet {
		box, err = conn.client.CreateBoxFromBlock(ctx, name, fromID)
	} else {
		box, err = conn.client.CreateBoxWithBlock(ctx, name, blockID)
	}
	if err != nil {
		reportAPIError(env, "tnt box create", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, box)
	}

	state := box.State
	if state == "" {
		state = "unknown"
	}
	// The platform tells the system project which fleet the box went into
	// and which machine it landed on. An ordinary project is told
	// neither: that layer is not its business.
	if box.Fleet == "" {
		fmt.Fprintf(env.Stdout, "Box %s created (id=%s, state=%s)\n", box.Name, box.ID, state)
		return ExitOK
	}
	if box.NodeHost == "" {
		fmt.Fprintf(env.Stdout, "Box %s created (id=%s, state=%s, fleet=%s)\n", box.Name, box.ID, state, box.Fleet)
	} else {
		fmt.Fprintf(env.Stdout, "Box %s created (id=%s, state=%s, fleet=%s, node=%s)\n",
			box.Name, box.ID, state, box.Fleet, box.NodeHost)
	}
	// The box has no machine to run on: it waits for one. The
	// system project is the one who can bring one, so the client says so
	// instead of leaving the box to wait in silence.
	if state == api.BoxStateWaitingCapacity {
		fmt.Fprintf(env.Stdout,
			"The box is waiting for a machine of fleet %s — connect one with `tnt fleet connect`\n",
			box.Fleet)
	}
	return ExitOK
}

// boxPublish publishes a port to anybody who knows the name.
//
// It is not port-forward: port-forward is a private way in, with a
// client certificate and a tnt process alive for as long as the tunnel.
// Publishing hands the port a name of its own. The CLI exits, and the
// name keeps working for as long as the box runs — or wakes it when
// somebody connects.
//
// The name is the address, not a credential. `tnt box publish` is the
// moment a person says the port may be reached by anyone.
func boxPublish(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box publish: %v\n", err)
		return ExitUsage
	}
	if err := rejectServerFlags(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box publish: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box publish: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box publish: %v\n", err)
		return ExitUsage
	}

	// `tnt box publish list <box>` looks at the publishes; anything else
	// is a new one.
	if len(args) > 0 && args[0] == "list" {
		return boxPublishList(ctx, g, args[1:], env)
	}

	if len(args) != 2 {
		fmt.Fprintln(env.Stderr, "tnt box publish: usage: tnt box publish <box> <port> [--name <name>]")
		return ExitUsage
	}

	port, err := strconv.Atoi(args[1])
	if err != nil || port < 1 || port > 65535 {
		fmt.Fprintf(env.Stderr, "tnt box publish: %q is not a port\n", args[1])
		return ExitUsage
	}

	name := ""
	if g.nameSet {
		name = strings.TrimSpace(g.name)
		// The name goes into a host name. A name that is not a DNS
		// label is a command-line mistake, not a platform error.
		if err := gateway.ValidateName("publish", name); err != nil {
			fmt.Fprintf(env.Stderr, "tnt box publish: %v\n", err)
			return ExitUsage
		}
	}

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box publish: %v\n", err)
		return ExitError
	}
	defer conn.close()

	box, err := resolveBox(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt box publish", err)
		return ExitError
	}

	publish, err := conn.client.CreatePublicPublish(ctx, box.ID, port, name)
	if err != nil {
		reportAPIError(env, "tnt box publish", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, publish)
	}
	fmt.Fprintf(env.Stdout, "Published https://%s -> %s:%d\n",
		publish.Host, box.Name, publish.Port)
	return ExitOK
}

// boxPublishList shows the public publishes on a box.
func boxPublishList(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt box publish list: expected exactly one box name")
		return ExitUsage
	}

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box publish list: %v\n", err)
		return ExitError
	}
	defer conn.close()

	box, err := resolveBox(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt box publish list", err)
		return ExitError
	}

	publishes, err := conn.client.ListPublishes(ctx, box.ID)
	if err != nil {
		reportAPIError(env, "tnt box publish list", err)
		return ExitError
	}

	// Port-forwards are publishes too, but they are private: a list of
	// what the box publishes is a list of what anybody can reach.
	public := []api.Publish{}
	for _, publish := range publishes {
		if publish.Public {
			public = append(public, publish)
		}
	}

	if g.output == "json" {
		return reportJSON(env, public)
	}
	if len(public) == 0 {
		fmt.Fprintln(env.Stdout, "No publishes found.")
		return ExitOK
	}

	w := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprint(w, "NAME\tPORT\tURL\n")
	for _, publish := range public {
		fmt.Fprintf(w, "%s\t%d\thttps://%s\n", publish.ID, publish.Port, publish.Host)
	}
	if err := w.Flush(); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box publish list: %v\n", err)
		return ExitError
	}
	return ExitOK
}

// boxUnpublish takes a name away.
//
// The record goes, and so does the registration: the name stops leading
// into the box. The box itself is untouched.
func boxUnpublish(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box unpublish: %v\n", err)
		return ExitUsage
	}
	if err := rejectServerFlags(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box unpublish: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box unpublish: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box unpublish: %v\n", err)
		return ExitUsage
	}
	if len(args) != 2 {
		fmt.Fprintln(env.Stderr, "tnt box unpublish: usage: tnt box unpublish <box> <name>")
		return ExitUsage
	}

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box unpublish: %v\n", err)
		return ExitError
	}
	defer conn.close()

	box, err := resolveBox(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt box unpublish", err)
		return ExitError
	}

	publishes, err := conn.client.ListPublishes(ctx, box.ID)
	if err != nil {
		reportAPIError(env, "tnt box unpublish", err)
		return ExitError
	}
	name := strings.TrimSpace(args[1])
	var found *api.Publish
	for i := range publishes {
		if !publishes[i].Public {
			continue
		}
		if publishes[i].ID == name || publishes[i].Host == name {
			found = &publishes[i]
			break
		}
	}
	if found == nil {
		fmt.Fprintf(env.Stderr, "tnt box unpublish: no publish named %q on box %q\n", name, box.Name)
		return ExitError
	}

	if err := conn.client.DeletePublish(ctx, box.ID, found.ID); err != nil {
		reportAPIError(env, "tnt box unpublish", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]string{"unpublished": found.ID})
	}
	fmt.Fprintf(env.Stdout, "Unpublished https://%s\n", found.Host)
	return ExitOK
}

// boxPortForward forwards a local port to a port inside the box.
//
// It follows kubectl port-forward: the local listener accepts connections
// and each one is tunnelled to the remote port through the gateway.
func boxPortForward(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box port-forward: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box port-forward: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box port-forward: %v\n", err)
		return ExitUsage
	}
	if len(args) < 1 || len(args) > 2 {
		fmt.Fprintln(env.Stderr, "tnt box port-forward: usage: tnt box port-forward <box> [LOCAL_PORT:]REMOTE_PORT")
		return ExitUsage
	}

	specText := "22"
	if len(args) == 2 {
		specText = args[1]
	}
	spec, err := ParsePortSpec(specText)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box port-forward: %v\n", err)
		return ExitUsage
	}

	listener, err := net.Listen("tcp", spec.Address())
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box port-forward: %v\n", err)
		return ExitError
	}
	defer listener.Close()

	// The tunnel rides on a certificate the platform issues for this
	// project — the private key never reaches the gateway.
	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box port-forward: %v\n", err)
		return ExitError
	}
	defer conn.close()

	box, err := resolveBox(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt box port-forward", err)
		return ExitError
	}

	// The client asks the platform for a way in: the platform tells the
	// machine carrying the box to publish that port, and answers with
	// the name to use.
	publish, err := conn.client.CreatePublish(ctx, box.ID, spec.RemotePort)
	if err != nil {
		reportAPIError(env, "tnt box port-forward", err)
		return ExitError
	}
	defer conn.client.DeletePublish(ctx, box.ID, publish.ID)

	dialer, cleanup, err := g.openTunnel(ctx, env, conn, g.gatewayAddress(publish.Gateway))
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box port-forward: %v\n", err)
		return ExitError
	}
	defer cleanup()

	// The real local port matters when the user asked for an automatic one.
	local := listener.Addr().(*net.TCPAddr).Port
	fmt.Fprintf(env.Stdout, "Forwarding from %s -> %s:%d\n",
		net.JoinHostPort(spec.Host(), strconv.Itoa(local)), box.Name, spec.RemotePort)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() {
		<-ctx.Done()
		listener.Close()
	}()

	var wg sync.WaitGroup
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			fmt.Fprintf(env.Stderr, "tnt box port-forward: %v\n", err)
			break
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			defer conn.Close()
			if err := tunnel(ctx, dialer, publish.ID, conn); err != nil {
				fmt.Fprintf(env.Stderr, "tnt box port-forward: %v\n", err)
			}
		}()
	}

	wg.Wait()
	return ExitOK
}

// dialGateway opens a tunnel to the box and reads the gateway's reply.
//
// The client says nothing: the publish it wants is named in the TLS
// handshake, and the publish record says what that publish opens. So the
// reply is the only thing to read here — it says whether the tunnel is up.
//
// The returned reader must be used for the tunnel: it may already hold bytes
// that were buffered while reading the reply.
func dialGateway(ctx context.Context, dialer *gateway.Dialer, publishID string) (net.Conn, *bufio.Reader, error) {
	conn, err := dialer.Dial(ctx, publishID)
	if err != nil {
		return nil, nil, err
	}

	br, reply, err := gateway.Handshake(conn)
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	if err := reply.Err(); err != nil {
		conn.Close()
		return nil, nil, err
	}
	return conn, br, nil
}

// tunnel pipes a local connection through the gateway to the box.
func tunnel(ctx context.Context, dialer *gateway.Dialer, publishID string, local net.Conn) error {
	conn, br, err := dialGateway(ctx, dialer, publishID)
	if err != nil {
		return err
	}
	defer conn.Close()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		io.Copy(conn, local)
		if c, ok := conn.(interface{ CloseWrite() error }); ok {
			c.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		io.Copy(local, br)
	}()
	wg.Wait()
	return nil
}

// resolveDefaultRootfsBlock resolves the public rootfs block a box forks
// from when neither --block nor --from is given. The project may have its
// own block with the same name; the default is the public one.
func resolveDefaultRootfsBlock(ctx context.Context, client *api.Client) (api.Block, error) {
	blocks, err := client.ListBlocks(ctx)
	if err != nil {
		return api.Block{}, err
	}
	matches := []api.Block{}
	for _, b := range blocks {
		if b.Name == api.DefaultBoxFrom && b.Access == api.BlockAccessPublic {
			matches = append(matches, b)
		}
	}
	if len(matches) == 0 {
		return api.Block{}, fmt.Errorf("no public block named %q", api.DefaultBoxFrom)
	}
	if len(matches) > 1 {
		ids := make([]string, 0, len(matches))
		for _, b := range matches {
			ids = append(ids, b.ID)
		}
		return api.Block{}, fmt.Errorf("%q names %d blocks (%s) — use the id",
			api.DefaultBoxFrom, len(ids), strings.Join(ids, ", "))
	}
	return matches[0], nil
}

// resolveFromBlock resolves an explicit --from source. When a project has
// its own block with the requested name, that block wins over a public
// block of the same name; several own blocks with the same name are
// ambiguous and require an id.
func resolveFromBlock(ctx context.Context, client *api.Client, identity string) (api.Block, error) {
	blocks, err := client.ListBlocks(ctx)
	if err != nil {
		return api.Block{}, err
	}
	for _, b := range blocks {
		if b.ID == identity {
			return b, nil
		}
	}
	own := []api.Block{}
	public := []api.Block{}
	for _, b := range blocks {
		if b.Name != identity {
			continue
		}
		if b.Access == api.BlockAccessOwner {
			own = append(own, b)
		} else {
			public = append(public, b)
		}
	}
	matches := own
	if len(matches) == 0 {
		matches = public
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) == 0 {
		return api.Block{}, fmt.Errorf("no block matches %q", identity)
	}
	ids := make([]string, 0, len(matches))
	for _, b := range matches {
		ids = append(ids, b.ID)
	}
	return api.Block{}, fmt.Errorf("%q names %d blocks (%s) — use the id",
		identity, len(ids), strings.Join(ids, ", "))
}
