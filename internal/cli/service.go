package cli

import (
	"context"
	"fmt"
	"os"

	"tnthub.com/tnt/internal/service"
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

	if g.hasToken {
		fmt.Fprintf(env.Stderr, "tnt %s service: --token belongs to `tnt auth login`; service commands use the stored credential\n", group)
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

	descriptor, err := serviceDescriptor(group, g, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt %s service install: %v\n", group, err)
		return ExitUsage
	}

	manager := service.NewManager(env.ServiceDir)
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

// serviceDescriptor returns the descriptor for the group's service.
func serviceDescriptor(group string, g *globals, env *Env) (service.Descriptor, error) {
	exe, err := os.Executable()
	if err != nil {
		return service.Descriptor{}, fmt.Errorf("find the tnt executable: %w", err)
	}

	switch group {
	case "fleet":
		if g.endpoint == "" {
			return service.Descriptor{}, fmt.Errorf(
				"the fleet node needs a platform endpoint — log in with `tnt auth login --endpoint <url>` or set TNT_BASE_URL")
		}
		return service.Fleet(exe, g.endpoint, g.fleetDir), nil
	case "gateway":
		addr := g.addr
		if addr == "" {
			addr = DefaultGatewayAddr
		}
		return service.Gateway(exe, addr, g.state), nil
	default:
		addr := g.addr
		if addr == "" {
			addr = DefaultServerAddr
		}
		gatewayAddr := g.gateway
		if gatewayAddr == "" {
			gatewayAddr = DefaultGatewayAddr
		}
		return service.Server(exe, addr, g.state, gatewayAddr), nil
	}
}
