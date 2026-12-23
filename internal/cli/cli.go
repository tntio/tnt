// Package cli implements the tnt command line.
//
// Every message this package prints is in English. The feature files may be
// in Chinese, but the CLI is a tool for people who did not write the
// feature files, and the messages end up in logs, CI output and bug
// reports. English is the lingua franca there.
//
// Layout of a command:
//
//	tnt <group> <command> [args] [flags]
//
// Global flags may appear anywhere on the line:
//
//	--project <name>       speak for this project instead of the current one
//	--output <text|json>   output format (default text)
//	--json                 shorthand for --output json
//
// The platform is not a global flag: it is remembered with the project,
// and later commands talk to the platform that project belongs to.
// `--endpoint` belongs to `tnt project create`, and $TNT_BASE_URL is the
// unattended escape hatch. When none of those names a platform, the
// command talks to api.DefaultEndpoint; if it cannot be reached, the
// command fails.
package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/gateway"
	"gitea.com/tnthub/tnt/internal/platform"
	"gitea.com/tnthub/tnt/internal/project"
	"gitea.com/tnthub/tnt/internal/sandbox"
)

// Version is the tnt version.
//
// A release sets it from the tag with -ldflags. A binary built with
// `go install gitea.com/tnthub/tnt@vX.Y.Z` has no -ldflags, but Go stamps the
// module version into the binary, so buildVersion reads it from there. A
// local `go build` reports "dev".
var Version = ""

func init() {
	if Version == "" {
		Version = buildVersion()
	}
}

func buildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	v := info.Main.Version
	if v == "" || v == "(devel)" {
		return "dev"
	}
	return strings.TrimPrefix(v, "v")
}

// Exit codes.
const (
	ExitOK    = 0
	ExitError = 1
	ExitUsage = 2
)

// Env is the runtime environment of a command.
type Env struct {
	// Endpoint is the platform API base URL. Empty means use the
	// project's remembered endpoint, then api.DefaultEndpoint.
	Endpoint string
	// Gateway is the gateway address. Empty means use the address the
	// platform names.
	Gateway string
	// Project names the local project a command speaks for. Empty means
	// the current one.
	Project string
	// Output is the output format: "text" or "json".
	Output string
	// Store keeps the local projects and their keys.
	Store *project.Store
	// StateDSN is the MySQL/TiDB DSN of the platform's database (projects,
	// boxes). The server owns the database; the client only passes the DSN
	// on.
	StateDSN string
	// ServiceDir is where the service files live — the unit files, the
	// pid files and the logs. Empty means the default, next to the
	// project config.
	ServiceDir string
	// NodePath is the local node file: which fleet this machine serves.
	// Empty means the default, next to the project config.
	NodePath string
	// Dialer opens connections to the gateway. nil means the CLI dials
	// the gateway the platform names.
	Dialer *gateway.Dialer
	// Sandbox is the sandbox a machine runs its boxes in. nil means the
	// node makes its own.
	//
	// It is here so that the tests can hold on to the stand-in and ask
	// it what it knows: a box's network is the machine's own business,
	// and there is no other way to look at it.
	Sandbox sandbox.Sandbox
	// Stdin, Stdout and Stderr are the process streams.
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// DefaultEnv returns an Env with the default settings.
//
// The endpoint is empty on purpose: the command uses the project's
// remembered endpoint, or the default platform. The gateway is empty
// because the platform names it.
func DefaultEnv() *Env {
	return &Env{
		Endpoint: "",
		Gateway:  "",
		Output:   "text",
		Store:    project.NewStore(),
		StateDSN: "",
		Dialer:   nil,
		Stdin:    os.Stdin,
		Stdout:   os.Stdout,
		Stderr:   os.Stderr,
	}
}

// stateDSN returns the DSN of the platform database.
//
// The database belongs to the platform server. The client passes the DSN
// on but never opens the database itself.
func (env *Env) stateDSN(flag string) (string, error) {
	value := flag
	if value == "" {
		value = env.StateDSN
	}
	return platform.ResolveStateDSN(value)
}

// globals holds the parsed global flags plus the remaining positional args.
type globals struct {
	// endpoint is the platform API base URL. Run resolves it from the
	// flag, environment, project, or default before dispatch.
	endpoint string
	// endpointSet records whether --endpoint was given. It belongs to
	// `tnt project create`: after that, the endpoint comes with the
	// project.
	endpointSet bool
	// gateway is the gateway address. Empty means use the address the
	// platform names.
	gateway    string
	gatewaySet bool
	// config is the YAML configuration file of `tnt server`.
	config    string
	configSet bool
	// name is the public name `tnt box publish` asks for. Empty means
	// the platform picks one.
	name    string
	nameSet bool
	// publicTimeout is how long the gateway waits for a public
	// connection's box. It belongs to `tnt gateway`.
	publicTimeout    time.Duration
	publicTimeoutSet bool
	// project names the local project the command speaks for. Empty
	// means the current one.
	project string
	// projectSet records whether --project was given.
	projectSet bool
	// fleetJoinProject is the project `tnt fleet join --project` adds to
	// a fleet's member list. It is an id, not a local project name: the
	// project may belong to somebody else.
	fleetJoinProject    string
	fleetJoinProjectSet bool
	output              string

	// addr is the listen address for `tnt server`.
	addr string
	// addrSet records whether --addr was given.
	addrSet bool
	// state is the MySQL/TiDB DSN for `tnt server` and `tnt gateway`.
	state string
	// stateSet records whether --state was given.
	stateSet bool
	// quiet turns the server's request log off.
	quiet bool
	// quietSet records whether --quiet was given.
	quietSet bool
	// fleet names the fleet a machine joins as a node.
	fleet string
	// fleetSet records whether --fleet was given.
	fleetSet bool
	// sandbox says how a machine runs its boxes: "auto" (the default),
	// "podman" or "stub".
	sandbox string
	// fleetDir is where a machine keeps the rootfs and the boxes.
	fleetDir string
	// idleMinutes is how long a box of a new fleet may sit idle
	// before the machine puts it to sleep.
	idleMinutes int
	// cpus and memoryMiB are how big the boxes of a new fleet are.
	cpus      int
	memoryMiB int
	// oversubscriptionRatio is how full a machine of a new fleet may
	// get.
	oversubscriptionRatio float64
	// fleetSettingsSet records whether any of the fleet's settings was
	// given, so that they can be refused where they mean nothing.
	fleetSettingsSet bool

	// stdio says the box's shell is reached by piping the bytes: the
	// system's own ssh does the talking.
	stdio    bool
	stdioSet bool

	// printConfig says the ssh configuration is wanted, not a session.
	printConfig bool

	// size, fs, from and block belong to the block and box commands.
	size     string
	sizeSet  bool
	fs       string
	fsSet    bool
	from     string
	fromSet  bool
	block    string
	blockSet bool
	// readOnly mounts a block read-only without taking its writer lease.
	readOnly    bool
	readOnlySet bool
	// force allows `tnt block recover` to release an unexpired lease.
	force    bool
	forceSet bool
	// blockRepository is the object store the platform keeps block
	// bytes in. It belongs to `tnt server`.
	blockRepository    string
	blockRepositorySet bool

	// forward says which local port is forwarded into the box.
	forward    string
	forwardSet bool
	// agent says the client's ssh agent is forwarded into the box.
	agent    bool
	agentSet bool
	// user is the name the session runs as inside the box.
	user    string
	userSet bool
	// sftp says the session is the sftp subsystem.
	sftp    bool
	sftpSet bool
	// remoteForwards are the ports that are forwarded from the box.
	remoteForwards   []string
	remoteForwardSet bool
	// tty says the session is given a terminal even when it runs a
	// command.
	tty    bool
	ttySet bool
	// env are the variables the session is given.
	env    []string
	envSet bool

	rest    []string
	unknown []string
	// trailing is what came after the separator.
	//
	// Everything after `--` belongs to the command being run, not to
	// tnt: its flags are the command's flags.
	trailing []string
}

// parseGlobals extracts the global flags, leaving positionals in rest.
//
// Global flags are accepted before or after the command:
// `tnt --json box create web` and `tnt box create web --json` are the same.
//
// Unrecognised flags are collected rather than rejected here — the command
// has to be known first before an option can be judged. runAPI-style
// commands validate their own options.
func parseGlobals(args []string, env *Env) (*globals, error) {
	g := &globals{
		endpoint: env.Endpoint,
		gateway:  env.Gateway,
		project:  env.Project,
		output:   env.Output,
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]

		// Everything after the separator belongs to the command that
		// is being run: `tnt box ssh web -- ls -l` runs `ls -l`, and
		// the `-l` is the command's flag, not tnt's.
		if arg == "--" {
			g.trailing = append(g.trailing, args[i+1:]...)
			break
		}

		if !strings.HasPrefix(arg, "-") {
			g.rest = append(g.rest, arg)
			continue
		}

		name, value, hasValue := strings.Cut(arg, "=")
		needValue := func() (string, error) {
			if hasValue {
				return value, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("flag %s requires a value", name)
			}
			i++
			return args[i], nil
		}

		switch name {
		case "--endpoint":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.endpoint = v
			g.endpointSet = true
		case "--gateway":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.gateway = v
			g.gatewaySet = true
		case "--config":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.config = v
			g.configSet = true
		case "--name":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.name = v
			g.nameSet = true
		case "--public-timeout":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 {
				return nil, fmt.Errorf("--public-timeout must be a duration, like 60s")
			}
			g.publicTimeout = d
			g.publicTimeoutSet = true
		case "--project":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.project = v
			g.projectSet = true
		case "--output":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			if v != "text" && v != "json" {
				return nil, fmt.Errorf("--output must be text or json, got %q", v)
			}
			g.output = v
		case "--json":
			g.output = "json"
		case "--addr":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.addr = v
			g.addrSet = true
		case "--state":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.state = v
			g.stateSet = true
		case "--quiet":
			g.quiet = true
			g.quietSet = true
		case "--fleet":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.fleet = v
			g.fleetSet = true
		case "--size":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.size = v
			g.sizeSet = true
		case "--fs":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.fs = v
			g.fsSet = true
		case "--from":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.from = v
			g.fromSet = true
		case "--block":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.block = v
			g.blockSet = true
		case "--block-repository":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.blockRepository = v
			g.blockRepositorySet = true
		case "--read-only":
			g.readOnly = true
			g.readOnlySet = true
		case "--force":
			g.force = true
			g.forceSet = true
		case "--stdio":
			g.stdio = true
			g.stdioSet = true
		case "--print-config":
			g.printConfig = true
		case "--forward":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.forward = v
			g.forwardSet = true
		case "--agent":
			g.agent = true
			g.agentSet = true
		case "--user":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.user = v
			g.userSet = true
		case "--sftp":
			g.sftp = true
			g.sftpSet = true
		case "--remote-forward":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.remoteForwards = append(g.remoteForwards, v)
			g.remoteForwardSet = true
		case "--tty":
			g.tty = true
			g.ttySet = true
		case "--env":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.env = append(g.env, v)
			g.envSet = true
		case "--sandbox":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			switch v {
			case "auto", "podman", "stub":
			default:
				return nil, fmt.Errorf("--sandbox must be auto, podman or stub, got %q", v)
			}
			g.sandbox = v
		case "--fleet-dir":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.fleetDir = v
		case "--idle-minutes":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("--idle-minutes must be a number of minutes")
			}
			g.idleMinutes = n
			g.fleetSettingsSet = true
		case "--cpus":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("--cpus must be a number of CPUs")
			}
			g.cpus = n
			g.fleetSettingsSet = true
		case "--memory-mib":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("--memory-mib must be a number of MiB")
			}
			g.memoryMiB = n
			g.fleetSettingsSet = true
		case "--oversubscription-ratio":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			n, err := strconv.ParseFloat(v, 64)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("--oversubscription-ratio must be a factor, like 1.0 or 2.0")
			}
			g.oversubscriptionRatio = n
			g.fleetSettingsSet = true
		default:
			g.unknown = append(g.unknown, arg)
		}
	}

	// On `tnt fleet join`, --project names the project to add rather than
	// the local credential speaking. The caller is still the current
	// project (or TNT_PROJECT), so moving the value keeps the system
	// project authenticated while the target can be any project id.
	if len(g.rest) >= 2 && g.rest[0] == "fleet" && g.rest[1] == "join" && g.projectSet {
		g.fleetJoinProject = g.project
		g.fleetJoinProjectSet = true
		g.project = env.Project
		g.projectSet = false
	}

	return g, nil
}

// Run executes one tnt command and returns the process exit code.
func Run(ctx context.Context, args []string, env *Env) int {
	g, err := parseGlobals(args, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt: %v\n", err)
		return ExitUsage
	}

	// Environment overrides for the endpoints. The flags win over these.
	if g.endpoint == "" {
		if v := strings.TrimSpace(os.Getenv("TNT_BASE_URL")); v != "" {
			g.endpoint = v
		}
	}
	if g.gateway == "" {
		if v := strings.TrimSpace(os.Getenv("TNT_GATEWAY")); v != "" {
			g.gateway = v
		}
	}

	// The platform is remembered with the project: a command does not
	// repeat the endpoint that was given once. $TNT_BASE_URL and
	// --endpoint are for running unattended, or for creating a project
	// somewhere new. With nothing configured, use the default platform;
	// there is no embedded platform to fall back to.
	if g.endpoint == "" {
		g.endpoint = g.rememberedEndpoint(env)
	}
	if g.endpoint == "" {
		g.endpoint = api.DefaultEndpoint
	}
	g.endpoint = normalizeEndpoint(g.endpoint)

	// --version is the one flag that is also a command: it has no group,
	// so it would otherwise look like an empty command line.
	if len(g.rest) == 0 {
		for _, u := range g.unknown {
			if u == "--version" || u == "-v" {
				fmt.Fprintf(env.Stdout, "tnt %s\n", Version)
				return ExitOK
			}
		}
	}

	// Help is answered before dispatch: `tnt box --help` and
	// `tnt box create --help` are how the groups and commands explain
	// themselves, and `tnt help box` and `tnt box help` are the same
	// thing.
	path, helpWord := helpPath(g.rest)
	if wantsHelp(args) || helpWord {
		if !helpWord {
			path = g.rest
		}
		if !printHelp(env.Stdout, path, g.isSystem(ctx, env)) {
			switch {
			case len(path) == 0:
				topHelp(env.Stderr, false)
				return ExitUsage
			case len(path) > 1:
				fmt.Fprintf(env.Stderr, "tnt %s: unknown subcommand %q\n", path[0], path[1])
				return ExitUsage
			default:
				return unknownCommand(path[0], false, env)
			}
		}
		return ExitOK
	}

	// The endpoint is named once, at login. Every other command talks to
	// the platform that account logged in to, or to $TNT_BASE_URL when it
	// runs unattended.
	if g.endpointSet && !endpointFlagAllowed(g.rest) {
		group := "tnt"
		if len(g.rest) > 0 {
			group = "tnt " + g.rest[0]
		}
		fmt.Fprintf(env.Stderr, "%s: --endpoint belongs to `tnt project create`\n", group)
		return ExitUsage
	}

	if len(g.rest) == 0 {
		topHelp(env.Stderr, g.isSystem(ctx, env))
		return ExitUsage
	}

	group := g.rest[0]
	rest := g.rest[1:]

	// The flags that belong to one command are refused everywhere else.
	// Silently ignoring them would hide a wrong command line.
	if foreign, owner := foreignFlag(g, group, rest); foreign != "" {
		fmt.Fprintf(env.Stderr, "tnt: %s belongs to %s\n", foreign, owner)
		return ExitUsage
	}

	switch group {
	case "project":
		return runProject(ctx, g, rest, env)
	case "box":
		return runBox(ctx, g, rest, env)
	case "block":
		return runBlock(ctx, g, rest, env)
	case "fleet":
		// The fleet commands are the system project's tools. To everybody
		// else they do not exist at all — not "forbidden", not "hidden in
		// the help": absent, exactly like a command this build does not
		// have. Anything else would tell an ordinary project that the
		// concept is there and it is being kept out, which is a lot more
		// than it needs to know.
		if !g.isSystem(ctx, env) {
			return unknownCommand(group, false, env)
		}
		return runFleet(ctx, g, rest, env)
	case "server":
		return runServer(ctx, g, rest, env)
	case "gateway":
		return runGateway(ctx, g, rest, env)
	case "version", "--version", "-v":
		fmt.Fprintf(env.Stdout, "tnt %s\n", Version)
		return ExitOK
	default:
		return unknownCommand(group, g.isSystem(ctx, env), env)
	}
}

// endpointFlagAllowed says whether a command may name the platform.
//
// Creating a project is where the platform is chosen — that is the one
// moment a project is made. Everything else talks to the platform its
// project belongs to, and that address is remembered.
func endpointFlagAllowed(rest []string) bool {
	return len(rest) >= 2 && rest[0] == "project" && rest[1] == "create"
}

// unknownCommand is what a command that does not exist says.
//
// It is also what `tnt fleet …` says to an account that is not an
// system project: the fleet commands are not there for that account, and
// pretending otherwise would only tell it about a concept it is not
// supposed to see.
func unknownCommand(group string, system bool, env *Env) int {
	fmt.Fprintf(env.Stderr, "tnt: unknown command %q\n", group)
	topHelp(env.Stderr, system)
	return ExitUsage
}

// foreignFlag says which flag was given to a command it does not
// belong to.
//
// The flags of `tnt box ssh` mean nothing anywhere else, and ignoring
// them would hide a wrong command line.
func foreignFlag(g *globals, group string, rest []string) (string, string) {
	sub := ""
	if len(rest) > 0 {
		sub = rest[0]
	}
	ssh := group == "box" && sub == "ssh"
	publish := group == "box" && sub == "publish"
	boxCreate := group == "box" && sub == "create"
	blockCreate := group == "block" && sub == "create"
	blockResize := group == "block" && sub == "resize"
	blockFork := group == "block" && sub == "fork"
	blockMount := group == "block" && sub == "mount"
	blockRecover := group == "block" && sub == "recover"
	blockExport := group == "block" && sub == "export"
	blockImport := group == "block" && sub == "import"
	blockUmount := group == "block" && (sub == "umount" || sub == "unmount")

	for _, f := range []struct {
		given   bool
		name    string
		owners  []string
		allowed bool
	}{
		{g.configSet, "--config", []string{"tnt server"}, group == "server"},
		{g.stdioSet, "--stdio", []string{"tnt box ssh"}, ssh},
		{g.printConfig, "--print-config", []string{"tnt box ssh"}, ssh},
		{g.forwardSet, "--forward", []string{"tnt box ssh"}, ssh},
		{g.agentSet, "--agent", []string{"tnt box ssh"}, ssh},
		{g.userSet, "--user", []string{"tnt box ssh"}, ssh},
		{g.sftpSet, "--sftp", []string{"tnt box ssh"}, ssh},
		{g.remoteForwardSet, "--remote-forward", []string{"tnt box ssh"}, ssh},
		{g.ttySet, "--tty", []string{"tnt box ssh"}, ssh},
		{g.envSet, "--env", []string{"tnt box ssh"}, ssh},
		{g.nameSet, "--name", []string{"tnt box publish"}, publish},
		{g.sizeSet, "--size", []string{"tnt block create", "tnt block resize"}, blockCreate || blockResize},
		{g.fsSet, "--fs", []string{"tnt block create"}, blockCreate},
		{g.fromSet, "--from", []string{"tnt block fork", "tnt box create"}, blockFork || boxCreate},
		{g.blockSet, "--block", []string{"tnt box create"}, boxCreate},
		{g.readOnlySet, "--read-only", []string{"tnt block mount"}, blockMount},
		{g.forceSet, "--force", []string{"tnt block recover", "tnt block export", "tnt block import", "tnt block umount"}, blockRecover || blockExport || blockImport || blockUmount},
	} {
		if f.given && !f.allowed {
			quoted := make([]string, len(f.owners))
			for i, owner := range f.owners {
				quoted[i] = "`" + owner + "`"
			}
			if len(quoted) > 1 {
				return f.name, strings.Join(quoted[:len(quoted)-1], ", ") + " or " + quoted[len(quoted)-1]
			}
			return f.name, quoted[0]
		}
	}
	return "", ""
}

// rejectUnknown reports the first unrecognised flag.
func rejectUnknown(unknown []string) error {
	if len(unknown) == 0 {
		return nil
	}
	name, _, _ := strings.Cut(unknown[0], "=")
	return fmt.Errorf("unknown flag %s", name)
}

// rejectServerFlags reports a server flag used with a command that is not
// `tnt gateway` or a server service.
//
// The flags are global so they can be written before or after the command,
// but they only mean something for those commands — silently ignoring
// them would be a trap. `tnt server` itself takes only --config; its
// options live in the YAML file.
func rejectServerFlags(g *globals) error {
	if g.addrSet {
		return fmt.Errorf("--addr belongs to `tnt gateway`")
	}
	if g.stateSet {
		return fmt.Errorf("--state belongs to `tnt gateway`")
	}
	if g.quietSet {
		return fmt.Errorf("--quiet belongs to `tnt gateway`")
	}
	if g.publicTimeoutSet {
		return fmt.Errorf("--public-timeout belongs to `tnt gateway`")
	}
	if g.blockRepositorySet {
		return fmt.Errorf("--block-repository moved to the tnt server configuration file")
	}
	return nil
}

// rejectFleetSettings reports the fleet's settings used where they mean
// nothing.
//
// They say what a fleet's boxes are like, and only `tnt fleet create`
// makes a fleet.
func rejectFleetSettings(g *globals) error {
	if g.fleetSettingsSet {
		return fmt.Errorf("--idle-minutes, --cpus, --memory-mib and --oversubscription-ratio belong to `tnt fleet create`")
	}
	return nil
}

// rejectFleetFlag reports --fleet used where it means nothing.
//
// The flag names the fleet a node joins. Everywhere else it is a mistake —
// a box does not choose its fleet, the platform does — and quietly ignoring
// it would hide a wrong command line.
func rejectFleetFlag(g *globals) error {
	if g.fleetSet {
		return fmt.Errorf("--fleet belongs to `tnt fleet connect` and `tnt fleet service install`")
	}
	return nil
}

// credentialFor returns the project a command speaks for.
//
// The name comes from --project, then from $TNT_PROJECT, then from the
// current project of the machine. The key may come from the environment
// instead of a file, which is how an unattended run works.
//
// A machine with no project at all gets ErrNotFound: the caller decides
// what to do about it — usually to make one.
func credentialFor(env *Env, name string) (*project.Credential, error) {
	return env.Store.Select(name)
}

// savedEndpoint says which platform to remember with a project.
//
// Every command has an effective endpoint by the time it runs, whether
// from a flag, the environment, another project, or the default. The
// project remembers where that platform is, without the API prefix:
// the prefix is the protocol's business, not the user's.
func (g *globals) savedEndpoint() string {
	return platformAddress(g.endpoint)
}

// rememberedEndpoint says which platform the command talks to.
//
// The endpoint belongs to the project: a project is on one platform, and
// the address is remembered with it. $TNT_BASE_URL overrides it, which is
// what an unattended run does.
func (g *globals) rememberedEndpoint(env *Env) string {
	if v := strings.TrimSpace(os.Getenv("TNT_BASE_URL")); v != "" {
		return v
	}
	name := g.project
	if name == "" {
		name = strings.TrimSpace(os.Getenv("TNT_PROJECT"))
	}
	if name != "" {
		if entry, err := env.Store.Entry(name); err == nil {
			return entry.Endpoint
		}
		return ""
	}
	if entry, err := env.Store.Current(); err == nil {
		return entry.Endpoint
	}
	return ""
}
