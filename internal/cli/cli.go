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
//	--token <token>        use this token instead of the stored one
//	--output <text|json>   output format (default text)
//	--json                 shorthand for --output json
//
// The platform is not a global flag: it is remembered from `tnt auth
// login`, and later commands talk to the platform that account logged in
// to. `--endpoint` belongs to the login, and $TNT_BASE_URL is the
// unattended escape hatch.
package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"tnthub.com/tnt/internal/credential"
	"tnthub.com/tnt/internal/gateway"
	"tnthub.com/tnt/internal/platform"
)

// Version is the tnt version.
const Version = "0.1.0"

// Exit codes.
const (
	ExitOK    = 0
	ExitError = 1
	ExitUsage = 2
)

// Env is the runtime environment of a command.
type Env struct {
	// Endpoint is the platform API base URL. Empty means the command
	// starts a platform server in this process.
	Endpoint string
	// Gateway is the gateway address. Empty means the command starts a
	// gateway in this process.
	Gateway string
	// Token overrides the stored credential when set.
	Token string
	// Output is the output format: "text" or "json".
	Output string
	// Store persists the token locally.
	Store *credential.Store
	// StatePath is the path of the platform's state file (users, boxes).
	// The server owns the file; the client only passes the path on.
	StatePath string
	// ServiceDir is where the service files live — the unit files, the
	// pid files and the logs. Empty means the default, next to the
	// credential file.
	ServiceDir string
	// NodePath is the local node file: which fleet this machine serves.
	// Empty means the default, next to the credential file.
	NodePath string
	// Dialer opens connections to the gateway. nil means the CLI picks
	// one: the real gateway, or an in-process one.
	Dialer *gateway.Dialer
	// Stdin, Stdout and Stderr are the process streams.
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// DefaultEnv returns an Env with the default settings.
//
// The endpoint and the gateway are empty on purpose: it means "start one
// in this process". The real platform is reached by naming it.
func DefaultEnv() *Env {
	return &Env{
		Endpoint:  "",
		Gateway:   "",
		Output:    "text",
		Store:     credential.NewStore(),
		StatePath: platform.DefaultStatePath(),
		Dialer:    nil,
		Stdin:     os.Stdin,
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
	}
}

// statePath returns the path of the local state file.
// statePath returns the path of the state file.
//
// The state file belongs to the platform server. The client passes the path
// on but never opens the file itself.
func (env *Env) statePath() string {
	if env.StatePath != "" {
		return env.StatePath
	}
	return platform.DefaultStatePath()
}

// globals holds the parsed global flags plus the remaining positional args.
type globals struct {
	// endpoint is the platform API base URL. Empty means the client starts
	// a platform server in this process.
	endpoint string
	// endpointSet records whether --endpoint was given. It is the login's
	// flag: after that, the endpoint comes from the credential.
	endpointSet bool
	// gateway is the gateway address. Empty means the client starts a
	// gateway in this process.
	gateway  string
	token    string
	hasToken bool
	output   string

	// addr is the listen address for `tnt server`.
	addr string
	// addrSet records whether --addr was given.
	addrSet bool
	// state is the state file for `tnt server`.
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

	rest    []string
	unknown []string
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
		token:    env.Token,
		output:   env.Output,
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]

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
		case "--token":
			v, err := needValue()
			if err != nil {
				return nil, err
			}
			g.token = v
			g.hasToken = true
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

	// After login the platform is remembered: a command does not repeat
	// the endpoint that was given once. $TNT_BASE_URL and --endpoint are
	// for running unattended, or for logging in somewhere new.
	if g.endpoint == "" {
		if c, err := env.Store.Load(); err == nil {
			g.endpoint = c.Endpoint
		}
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
		if !printHelp(env.Stdout, path, g.isAdmin(ctx, env)) {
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
		fmt.Fprintf(env.Stderr, "%s: --endpoint belongs to `tnt auth login`\n", group)
		return ExitUsage
	}

	if len(g.rest) == 0 {
		topHelp(env.Stderr, g.isAdmin(ctx, env))
		return ExitUsage
	}

	group := g.rest[0]
	rest := g.rest[1:]

	switch group {
	case "auth":
		return runAuth(ctx, g, rest, env)
	case "box":
		return runBox(ctx, g, rest, env)
	case "fleet":
		// The fleet commands are an administrator's tools. To everybody
		// else they do not exist at all — not "forbidden", not "hidden in
		// the help": absent, exactly like a command this build does not
		// have. Anything else would tell an ordinary account that the
		// concept is there and it is being kept out, which is a lot more
		// than it needs to know.
		if !g.isAdmin(ctx, env) {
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
		return unknownCommand(group, g.isAdmin(ctx, env), env)
	}
}

// endpointFlagAllowed says whether a command may name the platform.
//
// Logging in is where the platform is chosen, and logging out may have to
// reach the platform the token came from even when the stored address is
// wrong. Nothing else repeats the endpoint: it is remembered.
func endpointFlagAllowed(rest []string) bool {
	if len(rest) < 2 || rest[0] != "auth" {
		return false
	}
	return rest[1] == "login" || rest[1] == "logout"
}

// unknownCommand is what a command that does not exist says.
//
// It is also what `tnt fleet …` says to an account that is not an
// administrator: the fleet commands are not there for that account, and
// pretending otherwise would only tell it about a concept it is not
// supposed to see.
func unknownCommand(group string, admin bool, env *Env) int {
	fmt.Fprintf(env.Stderr, "tnt: unknown command %q\n", group)
	topHelp(env.Stderr, admin)
	return ExitUsage
}

// rejectUnknown reports the first unrecognised flag.
func rejectUnknown(unknown []string) error {
	if len(unknown) == 0 {
		return nil
	}
	name, _, _ := strings.Cut(unknown[0], "=")
	return fmt.Errorf("unknown flag %s", name)
}

// rejectServerFlags reports a flag that belongs to `tnt server` or
// `tnt gateway` used with another command.
//
// The flags are global so they can be written before or after the command,
// but they only mean something for the two server groups — silently
// ignoring them would be a trap.
func rejectServerFlags(g *globals) error {
	if g.addrSet {
		return fmt.Errorf("--addr belongs to `tnt server` and `tnt gateway`")
	}
	if g.stateSet {
		return fmt.Errorf("--state belongs to `tnt server` and `tnt gateway`")
	}
	if g.quietSet {
		return fmt.Errorf("--quiet belongs to `tnt server` and `tnt gateway`")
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

// tokenFromStore returns the token to use.
//
// $TNT_TOKEN wins over the stored credential: that is the way to run
// unattended (CI, containers) without a flag on every command line.
func tokenFromStore(env *Env) (string, error) {
	if v := strings.TrimSpace(os.Getenv("TNT_TOKEN")); v != "" {
		return v, nil
	}
	c, err := env.Store.Load()
	if err == credential.ErrNotFound {
		return "", fmt.Errorf("not logged in — run `tnt auth login` first")
	}
	if err != nil {
		return "", err
	}
	return c.Token, nil
}
