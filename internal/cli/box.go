package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"text/tabwriter"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/gateway"
)

// eventCount is how many events `tnt box events` shows.
//
// Ten is what a person reads: what just happened, and what happened
// before that.
const eventCount = 10

// runBox dispatches the box subcommands.
func runBox(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) == 0 {
		fmt.Fprintln(env.Stderr, "tnt box: expected a subcommand (create, list, delete, port-forward, ssh-proxy, events)")
		return ExitUsage
	}

	// The token belongs to the auth group. Box commands take it from the
	// stored credential or $TNT_TOKEN, so pointing --token at them is
	// probably a mistake — say so instead of silently using it.
	if g.hasToken {
		fmt.Fprintln(env.Stderr, "tnt box: --token belongs to `tnt auth login`; box commands use the stored credential")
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
	case "port-forward":
		return boxPortForward(ctx, g, rest, env)
	case "ssh-proxy":
		return boxSSHProxy(ctx, g, rest, env)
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

	name := args[0]
	if err := gateway.ValidateBoxName(name); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box events: %v\n", err)
		return ExitUsage
	}

	token, err := tokenFromStore(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box events: %v\n", err)
		return ExitError
	}

	conn, err := g.openPlatform(ctx, env, token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box events: %v\n", err)
		return ExitError
	}
	defer conn.close()

	events, err := conn.client.ListEvents(ctx, name, eventCount)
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

	name := args[0]
	if err := gateway.ValidateBoxName(name); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box connections: %v\n", err)
		return ExitUsage
	}

	token, err := tokenFromStore(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box connections: %v\n", err)
		return ExitError
	}

	conn, err := g.openPlatform(ctx, env, token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box connections: %v\n", err)
		return ExitError
	}
	defer conn.close()

	connections, err := conn.client.ListConnections(ctx, name)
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
	fmt.Fprint(w, "SINCE\tCLIENT\tACCOUNT\n")
	for _, c := range connections {
		fmt.Fprintf(w, "%s\t%s\t%s\n", c.Since, c.Client, c.Account)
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

	token, err := tokenFromStore(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box list: %v\n", err)
		return ExitError
	}

	conn, err := g.openPlatform(ctx, env, token)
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
	// them, which it only does for an administrator: an ordinary account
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
// The owner may always delete their own box. Everybody else needs access
// to the fleet the box lives in — that is what a fleet is for.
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

	name := args[0]
	if err := gateway.ValidateBoxName(name); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box delete: %v\n", err)
		return ExitUsage
	}

	token, err := tokenFromStore(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box delete: %v\n", err)
		return ExitError
	}

	conn, err := g.openPlatform(ctx, env, token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box delete: %v\n", err)
		return ExitError
	}
	defer conn.close()

	if err := conn.client.DeleteBox(ctx, name); err != nil {
		reportAPIError(env, "tnt box delete", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{"deleted": name})
	}
	fmt.Fprintf(env.Stdout, "Box %s deleted\n", name)
	return ExitOK
}

// boxCreate creates a sandbox.
//
// The client does not choose the fleet: the platform puts the box into the
// newest fleet the account may use, and says nothing about it to an
// ordinary account. There is no --fleet here for that reason.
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
	if err := gateway.ValidateBoxName(name); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box create: %v\n", err)
		return ExitUsage
	}

	token, err := tokenFromStore(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box create: %v\n", err)
		return ExitError
	}

	conn, err := g.openPlatform(ctx, env, token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box create: %v\n", err)
		return ExitError
	}
	defer conn.close()

	box, err := conn.client.CreateBox(ctx, name)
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
	// The platform tells an administrator which fleet the box went into
	// and which machine it landed on. An ordinary account is told
	// neither: that layer is not its business.
	if box.Fleet == "" {
		fmt.Fprintf(env.Stdout, "Box %s created (id=%s, state=%s)\n", box.Name, box.ID, state)
		return ExitOK
	}
	if box.NodeHost == "" {
		fmt.Fprintf(env.Stdout, "Box %s created (id=%s, state=%s, fleet=%s)\n", box.Name, box.ID, state, box.Fleet)
		return ExitOK
	}
	fmt.Fprintf(env.Stdout, "Box %s created (id=%s, state=%s, fleet=%s, node=%s)\n",
		box.Name, box.ID, state, box.Fleet, box.NodeHost)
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
		fmt.Fprintln(env.Stderr, "tnt box port-forward: usage: tnt box port-forward <box-name> [LOCAL_PORT:]REMOTE_PORT")
		return ExitUsage
	}

	name := args[0]
	if err := gateway.ValidateBoxName(name); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box port-forward: %v\n", err)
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

	token, err := tokenFromStore(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box port-forward: %v\n", err)
		return ExitError
	}

	listener, err := net.Listen("tcp", spec.Address())
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box port-forward: %v\n", err)
		return ExitError
	}
	defer listener.Close()

	// The tunnel rides on a certificate the platform issues for this
	// token — the token itself never reaches the gateway.
	conn, err := g.openPlatform(ctx, env, token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box port-forward: %v\n", err)
		return ExitError
	}
	defer conn.close()

	// The client asks the platform for a way in: the platform tells the
	// machine carrying the box to publish that port, and answers with
	// the name to use.
	publish, err := conn.client.CreatePublish(ctx, name, spec.RemotePort)
	if err != nil {
		reportAPIError(env, "tnt box port-forward", err)
		return ExitError
	}
	defer conn.client.DeletePublish(ctx, name, publish.ID)

	dialer, cleanup, err := g.openTunnel(ctx, env, conn, g.gatewayAddress(publish.Gateway))
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box port-forward: %v\n", err)
		return ExitError
	}
	defer cleanup()

	// The real local port matters when the user asked for an automatic one.
	local := listener.Addr().(*net.TCPAddr).Port
	fmt.Fprintf(env.Stdout, "Forwarding from %s -> %s:%d\n",
		net.JoinHostPort(spec.Host(), strconv.Itoa(local)), name, spec.RemotePort)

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
			if err := tunnel(ctx, dialer, publish.ID, spec.RemotePort, conn); err != nil {
				fmt.Fprintf(env.Stderr, "tnt box port-forward: %v\n", err)
			}
		}()
	}

	wg.Wait()
	return ExitOK
}

// boxSSHProxy proxies an SSH connection into the box.
//
// It is meant to be used as an sshd ProxyCommand:
//
//	Host mybox
//	  ProxyCommand tnt box ssh-proxy %h %p
//
// Nothing but tunnel bytes may reach stdout — ssh reads the stream and
// expects the SSH protocol, so every diagnostic goes to stderr.
func boxSSHProxy(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh-proxy: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh-proxy: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh-proxy: %v\n", err)
		return ExitUsage
	}
	if len(args) < 1 || len(args) > 2 {
		fmt.Fprintln(env.Stderr, "tnt box ssh-proxy: usage: tnt box ssh-proxy <box-name> [port]")
		return ExitUsage
	}

	name := args[0]
	if err := gateway.ValidateBoxName(name); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh-proxy: %v\n", err)
		return ExitUsage
	}

	remotePort := 22
	if len(args) == 2 {
		n, err := strconv.Atoi(args[1])
		if err != nil || n <= 0 || n > 65535 {
			fmt.Fprintf(env.Stderr, "tnt box ssh-proxy: invalid port %q\n", args[1])
			return ExitUsage
		}
		remotePort = n
	}

	token, err := tokenFromStore(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh-proxy: %v\n", err)
		return ExitError
	}

	// The tunnel rides on a certificate the platform issues for this
	// token — the token itself never reaches the gateway.
	platformConn, err := g.openPlatform(ctx, env, token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh-proxy: %v\n", err)
		return ExitError
	}
	defer platformConn.close()

	// The client asks the platform for a way in: the platform tells the
	// machine carrying the box to publish that port, and answers with
	// the name to use.
	publish, err := platformConn.client.CreatePublish(ctx, name, remotePort)
	if err != nil {
		reportAPIError(env, "tnt box ssh-proxy", err)
		return ExitError
	}
	defer platformConn.client.DeletePublish(ctx, name, publish.ID)

	dialer, cleanup, err := g.openTunnel(ctx, env, platformConn, g.gatewayAddress(publish.Gateway))
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh-proxy: %v\n", err)
		return ExitError
	}
	defer cleanup()

	conn, br, err := dialGateway(ctx, dialer, publish.ID, remotePort)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh-proxy: %v\n", err)
		return ExitError
	}
	defer conn.Close()

	// stdin -> tunnel, tunnel -> stdout.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		io.Copy(conn, env.Stdin)
		// Half-close so the remote side sees EOF.
		if c, ok := conn.(interface{ CloseWrite() error }); ok {
			c.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		io.Copy(env.Stdout, br)
	}()
	wg.Wait()

	return ExitOK
}

// dialGateway opens a tunnel to the box and performs the handshake.
//
// Who is asking was settled in the TLS handshake — the client certificate —
// so the request line carries only the port.
//
// The returned reader must be used for the tunnel: it may already hold bytes
// that were buffered while reading the reply.
func dialGateway(ctx context.Context, dialer *gateway.Dialer, publishID string, remotePort int) (net.Conn, *bufio.Reader, error) {
	conn, err := dialer.Dial(ctx, publishID)
	if err != nil {
		return nil, nil, err
	}

	br, reply, err := gateway.Handshake(conn, gateway.Request{RemotePort: remotePort})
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
func tunnel(ctx context.Context, dialer *gateway.Dialer, publishID string, remotePort int, local net.Conn) error {
	conn, br, err := dialGateway(ctx, dialer, publishID, remotePort)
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
