package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gitea.com/tnthub/tnt/internal/service"
)

// Service names. One per long-running daemon.
const (
	// ServerServiceName is the platform API server's service.
	ServerServiceName = "tnt-server"
	// GatewayServiceName is the box gateway's service.
	GatewayServiceName = "tnt-gateway"
	// FleetServiceName is the fleet node's service.
	FleetServiceName = "tnt-fleet"
)

// runService dispatches `tnt <group> service <action>`.
//
// The two services are managed the same way — install, start, stop,
// status — so they share one implementation and only differ in what they
// run.
func runService(ctx context.Context, g *globals, args []string, env *Env, group string) int {
	if len(args) == 0 {
		fmt.Fprintf(env.Stderr, "tnt %s service: expected an action (install, start, stop, status)\n", group)
		return ExitUsage
	}

	action := args[0]
	rest := args[1:]

	switch action {
	case "install":
		return serviceInstall(ctx, g, rest, env, group)
	case "start":
		return serviceStart(ctx, g, rest, env, group)
	case "stop":
		return serviceStop(ctx, g, rest, env, group)
	case "status":
		return serviceStatus(ctx, g, rest, env, group)
	default:
		fmt.Fprintf(env.Stderr, "tnt %s service: unknown action %q\n", group, action)
		return ExitUsage
	}
}

// serviceName returns the service name of the group.
func serviceName(group string) string {
	switch group {
	case "fleet":
		return FleetServiceName
	case "gateway":
		return GatewayServiceName
	}
	return ServerServiceName
}

// serviceInstall writes the service's unit file and remembers it.
func serviceInstall(ctx context.Context, g *globals, args []string, env *Env, group string) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service install: %v\n", group, err)
		return ExitUsage
	}
	if len(args) != 0 {
		fmt.Fprintf(env.Stderr, "tnt %s service install: expected no arguments\n", group)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service: %v\n", group, err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service install: %v\n", group, err)
		return ExitUsage
	}
	if group == "server" {
		if err := rejectServerOptions(g); err != nil {
			fmt.Fprintf(env.Stderr, "tnt server service install: %v\n", err)
			return ExitUsage
		}
	}

	manager := service.NewManager(env.ServiceDir)
	serverConfigPath := ""
	if group == "server" {
		path, err := serverServiceConfigPath(g, manager)
		if err != nil {
			fmt.Fprintf(env.Stderr, "tnt server service install: %v\n", err)
			return ExitUsage
		}
		serverConfigPath = path
	}

	descriptor, err := serviceDescriptor(group, g, env, serverConfigPath)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service install: %v\n", group, err)
		return ExitUsage
	}

	result, err := manager.Install(descriptor)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service install: %v\n", group, err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{
			"service": result.Name,
			"unit":    result.UnitPath,
		})
	}
	fmt.Fprintf(env.Stdout, "Service %s installed (unit: %s)\n", result.Name, result.UnitPath)
	return ExitOK
}

// serviceStart starts the service's daemon.
func serviceStart(ctx context.Context, g *globals, args []string, env *Env, group string) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service start: %v\n", group, err)
		return ExitUsage
	}
	if len(args) != 0 {
		fmt.Fprintf(env.Stderr, "tnt %s service start: expected no arguments\n", group)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service: %v\n", group, err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service start: %v\n", group, err)
		return ExitUsage
	}
	if group == "server" {
		if err := rejectServerOptions(g); err != nil {
			fmt.Fprintf(env.Stderr, "tnt server service start: %v\n", err)
			return ExitUsage
		}
		if g.configSet {
			fmt.Fprintln(env.Stderr, "tnt server service start: --config belongs to `tnt server service install`")
			return ExitUsage
		}
	}

	manager := service.NewManager(env.ServiceDir)
	result, err := manager.Start(serviceName(group))
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service start: %v\n", group, err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{
			"service": result.Name,
			"pid":     result.PID,
			"log":     result.LogPath,
		})
	}
	fmt.Fprintf(env.Stdout, "Service %s started (pid=%d, log: %s)\n", result.Name, result.PID, result.LogPath)
	return ExitOK
}

// serviceStop stops the service's daemon.
func serviceStop(ctx context.Context, g *globals, args []string, env *Env, group string) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service stop: %v\n", group, err)
		return ExitUsage
	}
	if len(args) != 0 {
		fmt.Fprintf(env.Stderr, "tnt %s service stop: expected no arguments\n", group)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service: %v\n", group, err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service stop: %v\n", group, err)
		return ExitUsage
	}
	if group == "server" {
		if err := rejectServerOptions(g); err != nil {
			fmt.Fprintf(env.Stderr, "tnt server service stop: %v\n", err)
			return ExitUsage
		}
		if g.configSet {
			fmt.Fprintln(env.Stderr, "tnt server service stop: --config belongs to `tnt server service install`")
			return ExitUsage
		}
	}

	manager := service.NewManager(env.ServiceDir)
	result, err := manager.Stop(serviceName(group))
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service stop: %v\n", group, err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{
			"service": result.Name,
			"stopped": result.Stopped,
		})
	}
	if !result.Stopped {
		fmt.Fprintf(env.Stdout, "Service %s is not running\n", result.Name)
		return ExitOK
	}
	fmt.Fprintf(env.Stdout, "Service %s stopped\n", result.Name)
	return ExitOK
}

// serviceStatus reports whether the service is running.
func serviceStatus(ctx context.Context, g *globals, args []string, env *Env, group string) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service status: %v\n", group, err)
		return ExitUsage
	}
	if len(args) != 0 {
		fmt.Fprintf(env.Stderr, "tnt %s service status: expected no arguments\n", group)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service: %v\n", group, err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service status: %v\n", group, err)
		return ExitUsage
	}
	if group == "server" {
		if err := rejectServerOptions(g); err != nil {
			fmt.Fprintf(env.Stderr, "tnt server service status: %v\n", err)
			return ExitUsage
		}
		if g.configSet {
			fmt.Fprintln(env.Stderr, "tnt server service status: --config belongs to `tnt server service install`")
			return ExitUsage
		}
	}

	manager := service.NewManager(env.ServiceDir)
	status, err := manager.Status(serviceName(group))
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service status: %v\n", group, err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{
			"service": status.Name,
			"running": status.Running,
			"pid":     status.PID,
			"since":   status.Since,
		})
	}
	if !status.Running {
		fmt.Fprintf(env.Stdout, "Service %s is not running\n", status.Name)
		return ExitOK
	}
	fmt.Fprintf(env.Stdout, "Service %s is running (pid=%d)\n", status.Name, status.PID)
	return ExitOK
}

// serverServiceConfigPath returns the configuration file a server service
// runs with.
//
// An explicit --config is used as it is — after it has been validated, so
// a broken file fails at install time rather than when the service starts.
// Without one, a default file is written into the service directory, so
// `tnt server service install` keeps working without the operator having
// to bring a file first.
func serverServiceConfigPath(g *globals, manager *service.Manager) (string, error) {
	if strings.TrimSpace(g.config) != "" {
		path, err := filepath.Abs(strings.TrimSpace(g.config))
		if err != nil {
			return "", fmt.Errorf("resolve the configuration file path: %w", err)
		}
		if _, err := LoadServerConfig(path); err != nil {
			return "", err
		}
		return path, nil
	}

	path := filepath.Join(manager.Dir, "tnt-server.yaml")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := WriteDefaultServerConfig(path); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", fmt.Errorf("stat the configuration file: %w", err)
	}
	if _, err := LoadServerConfig(path); err != nil {
		return "", err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve the configuration file path: %w", err)
	}
	return abs, nil
}

// serviceDescriptor returns the descriptor for the group's service.
func serviceDescriptor(group string, g *globals, env *Env, serverConfigPath string) (service.Descriptor, error) {
	exe, err := os.Executable()
	if err != nil {
		return service.Descriptor{}, fmt.Errorf("find the tnt executable: %w", err)
	}

	switch group {
	case "fleet":
		return service.Fleet(exe, g.endpoint, g.fleetDir), nil
	case "gateway":
		addr := g.addr
		if addr == "" {
			addr = DefaultGatewayAddr
		}
		return service.Gateway(exe, addr, g.state, g.endpoint), nil
	default:
		return service.Server(exe, serverConfigPath), nil
	}
}
