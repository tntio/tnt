package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockwriter"
	"gitea.com/tnthub/tnt/internal/node"
	"gitea.com/tnthub/tnt/internal/sandbox"
	"gitea.com/tnthub/tnt/internal/sshd"
)

// fleetConnect joins this machine to a fleet.
//
// It is a one-off: the machine registers itself as a node, the platform
// remembers it, and the local file records what it joined. The long-running
// half is `tnt fleet node`, which holds the connection open.
//
// The project is the one the machine speaks for — there is no separate
// join credential. The certificate the node later presents is derived from
// that same project, so the machine belongs to it, and the platform holds
// it to the same rules as everything else that project does.
func fleetConnect(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet connect: %v\n", err)
		return ExitUsage
	}
	if len(args) != 0 {
		fmt.Fprintln(env.Stderr, "tnt fleet connect: expected no arguments")
		return ExitUsage
	}

	conn, err := g.connect(ctx, env)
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

	// Where this machine keeps its boxes. The platform needs to know
	// whether that place is shared: a box can only be handed over to
	// another machine when both machines see the same files.
	dir := fleetDir(g)
	shared := node.SharedDir(dir)

	registered, err := conn.client.RegisterNode(ctx, fleet.ID, host, shared)
	if err != nil {
		reportAPIError(env, "tnt fleet connect", err)
		if api.ErrorCode(err) == api.CodeFleetMachineConflict {
			// The rule is about the directory, so the directory is
			// what the operator has to change.
			fmt.Fprintf(env.Stderr, "tnt fleet connect: the fleet directory used here is %s — point it at the shared one with --fleet-dir\n", dir)
		}
		return ExitError
	}

	if err := node.SaveConfig(env.nodePath(), &node.Config{
		NodeID:   registered.ID,
		Fleet:    fleet.Name,
		FleetID:  fleet.ID,
		Host:     host,
		Endpoint: conn.endpoint,
		FleetDir: dir,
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
	fmt.Fprintf(env.Stdout, "The boxes live in %s\n", dir)
	if shared {
		fmt.Fprintln(env.Stdout, "That place is shared — a box may run on any machine of the fleet")
	}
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

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet disconnect: %v\n", err)
		return ExitError
	}
	defer conn.close()

	// The node is named by id, not by host: the id is its identity, and
	// two machines may report the same host name.
	if cfg.NodeID == "" {
		fmt.Fprintln(env.Stderr, "tnt fleet disconnect: the node file has no node id — run `tnt fleet connect` again")
		return ExitError
	}

	// The fleet is named by its id. An older node file has only the
	// name, and the fleet is looked up by it.
	fleetID := cfg.FleetID
	if fleetID == "" {
		fleet, err := resolveFleet(ctx, conn.client, cfg.Fleet)
		if err != nil {
			reportAPIError(env, "tnt fleet disconnect", err)
			return ExitError
		}
		fleetID = fleet.ID
	}

	if err := conn.client.RemoveNode(ctx, fleetID, cfg.NodeID); err != nil {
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

// fleetNode is the long-running half: it holds the control connection to
// the platform open.
//
// While the connection is there the node is online; when it drops the
// platform marks the node lost and this reconnects. There is no heartbeat
// to send and no timer to tune — the connection is the heartbeat.
//
// The control channel is a WebSocket to the same server the API is on:
// there is no second listener and no address to look up. The platform
// says where the gateway is when the machine connects, and from then on
// the machine publishes the ports the platform asks for.
//
// The node proves who it is with a certificate, the same way a tunnel
// does: it trades the project for a certificate at the platform and presents
// it in the handshake.
func fleetNode(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", err)
		return ExitUsage
	}
	// The fleet is whatever `tnt fleet connect` decided, and it is in the
	// node file. Naming it again here would let the two disagree.
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", err)
		return ExitUsage
	}
	if len(args) != 0 {
		fmt.Fprintln(env.Stderr, "tnt fleet node: expected no arguments")
		return ExitUsage
	}
	if g.endpoint == "" {
		fmt.Fprintln(env.Stderr, "tnt fleet node: the node needs a platform endpoint — name the platform with `tnt project create <name> --endpoint <url>` or set TNT_BASE_URL")
		return ExitUsage
	}

	// The node file says which fleet this machine serves, and where it
	// keeps its boxes. It is read first, because it says where the
	// boxes live — but a machine that has not joined a fleet is only
	// told so after the sandbox is settled: a machine that cannot run
	// boxes at all is worth saying first.
	cfg, cfgErr := node.LoadConfig(env.nodePath())

	// Where this machine keeps its boxes. The flag wins; otherwise
	// the directory the machine joined the fleet with is used, because
	// that is the one the platform was told about.
	dir := fleetDirForNode(g, cfg)

	// The sandbox is the machine's half of a box: it runs them and says
	// where to reach them. It is settled before anything else, because
	// a machine that cannot run boxes is no use to anybody — and the
	// operator should hear about it now, not after a fleet's worth of
	// setup.
	boxes, err := nodeSandbox(ctx, g, dir, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", err)
		return ExitError
	}

	// Where the boxes live, and whether that place is shared: a fleet
	// may have more than one machine only when it is.
	shared := node.SharedDir(dir)

	if cfgErr != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", cfgErr)
		return ExitError
	}

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", err)
		return ExitError
	}
	defer conn.close()

	url, err := node.ControlURL(conn.endpoint)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", err)
		return ExitError
	}

	// The certificate is short-lived, so the publisher fetches a fresh one
	// as it goes: every new connection is opened with a certificate that
	// has a while left, and the control connection keeps running on the
	// one it was opened with.
	certificate := newCertificateSource(conn.client)

	logf := func(format string, args ...any) { fmt.Fprintf(env.Stderr, format+"\n", args...) }

	// The machine's SSH endpoint.
	//
	// It is not a socket: the connections come from the publisher, and
	// only for a publish of a box's shell. The sessions it serves run
	// in the boxes, so a box needs no sshd of its own.
	hostKey, err := sshd.LoadHostKey(sshd.HostKeyPath(env.nodePath()))
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", err)
		return ExitError
	}
	shell := sshd.New(boxes, hostKey)
	shell.Logf = logf

	publisher := node.NewPublisher(certificate.TLSConfig)
	publisher.Shell = shell
	publisher.Logf = logf

	go func() {
		if err := shell.Serve(ctx); err != nil {
			fmt.Fprintf(env.Stderr, "tnt fleet node: the ssh endpoint: %v\n", err)
		}
	}()

	client := &node.Client{
		URL:           url,
		Project:       conn.credential.ID,
		Key:           &conn.credential.Key,
		Publisher:     publisher,
		Sandbox:       boxes,
		Fleet:         cfg.Fleet,
		Host:          cfg.Host,
		Hostname:      cfg.Host,
		OS:            runtime.GOOS,
		DaemonVersion: Version,
		CPUs:          runtime.NumCPU(),
		MemoryMiB:     machineMemoryMiB(),
		SharedFS:      shared,
		FleetDir:      dir,
		Logf:          logf,
	}
	if _, isStub := boxes.(*sandbox.Stub); !isStub {
		if env.Sandbox == nil {
			client.BlockMounter = &nodeBlockMounter{client: &api.Client{
				Endpoint: conn.endpoint,
				Project:  conn.credential.ID,
				Key:      &conn.credential.Key,
			}, fleetDir: dir}
		}
	}
	defer client.Close()

	fmt.Fprintf(env.Stdout, "node %s serving fleet %s, control %s\n",
		cfg.Host, cfg.Fleet, url)
	fmt.Fprintf(env.Stdout, "boxes run in %s\n", sandboxName(boxes))
	if shared {
		fmt.Fprintf(env.Stdout, "the boxes live in %s (shared — a box may run on any machine of the fleet)\n", dir)
	} else {
		fmt.Fprintf(env.Stdout, "the boxes live in %s (this machine's own disk — the fleet may have no other machine)\n", dir)
	}

	if err := client.Run(ctx); err != nil {
		fmt.Fprintf(env.Stderr, "tnt fleet node: %v\n", err)
		if errors.Is(err, node.ErrRefused) {
			fmt.Fprintf(env.Stderr, "tnt fleet node: the fleet directory used here is %s\n", dir)
		}
		return ExitError
	}
	return ExitOK
}

// fleetDirForNode is where the machine keeps its boxes.
//
// The flag wins. Otherwise the directory the machine joined the fleet
// with is used: it is the one the platform was told about, and the two
// have to agree — a machine that says its boxes are somewhere else is
// a machine whose boxes are somewhere else.
func fleetDirForNode(g *globals, cfg *node.Config) string {
	if dir := strings.TrimSpace(g.fleetDir); dir != "" {
		return dir
	}
	if cfg != nil {
		if dir := strings.TrimSpace(cfg.FleetDir); dir != "" {
			return dir
		}
	}
	return defaultFleetDir()
}

// machineMemoryMiB is how much memory this machine has, in MiB.
//
// It is read from /proc/meminfo, which only Linux has: a machine that
// does not say how big it is is measured as if it had the default, and
// the platform says so in the node's shape.
func machineMemoryMiB() int {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kb, err := strconv.Atoi(fields[1])
		if err != nil || kb <= 0 {
			return 0
		}
		return kb / 1024
	}
	return 0
}

// nodeBlockMounter mounts box root blocks with the platform's writer API.
type nodeBlockMounter struct {
	client   *api.Client
	fleetDir string
}

func (m *nodeBlockMounter) MountRoot(ctx context.Context, boxID, mountpoint string, spec node.BlockStart) (node.BlockHandle, error) {
	return blockwriter.MountRoot(ctx, m.client, mountpoint, blockwriter.MountSpec{
		BlockID: spec.ID, BlockName: spec.Name, FS: spec.FS, Size: spec.Size,
		Writer: spec.Writer, Ticket: spec.Ticket,
	})
}

// nodeFleet decides which fleet the node serves.
//
// An explicit --fleet wins, and it may be the fleet's name or its id.
// Otherwise the node serves the one fleet the account owns or joined —
// and refuses to guess when there is more than one.
func nodeFleet(ctx context.Context, client *api.Client, requested string) (*api.Fleet, error) {
	fleets, err := client.ListFleets(ctx)
	if err != nil {
		return nil, err
	}

	if requested != "" {
		candidates := make([]api.Identity, 0, len(fleets))
		for _, f := range fleets {
			candidates = append(candidates, api.Identity{ID: f.ID, Name: f.Name})
		}
		found, err := api.Resolve(requested, candidates)
		if err != nil {
			return nil, identityError("fleet", "fleets", requested, err)
		}
		for i := range fleets {
			if fleets[i].ID == found.ID {
				return &fleets[i], nil
			}
		}
		return nil, fmt.Errorf("no fleet matches %q", requested)
	}

	// A machine serves a fleet the account is a member of. The system
	// project manages every fleet and may put a machine into any of
	// them, but only by naming it: "the fleet I joined" is still what
	// an unnamed fleet means.
	joined := []api.Fleet{}
	for _, f := range fleets {
		if f.Access == api.AccessMember {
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

// sandboxName says how the boxes are run.
//
// The stand-in is a simulation, and the banner says so: a machine that
// looks like it is serving boxes but is not must not pass for one.
func sandboxName(box sandbox.Sandbox) string {
	if _, ok := box.(*sandbox.Stub); ok {
		return "the stand-in sandbox (a simulation, not containers)"
	}
	return "podman containers"
}
