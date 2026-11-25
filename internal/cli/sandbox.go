package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"gitea.com/tnthub/tnt/internal/sandbox"
)

// nodeSandbox builds the sandbox a machine runs its boxes in.
//
// A fleet node runs boxes in containers: the machine makes a container out
// of the fleet's rootfs, boots it with the rootfs's own init, and dials it
// directly. That is the podman sandbox, and it needs Linux — a fleet node
// is a Linux machine, and saying so here is better than failing later in a
// way nobody can read.
//
// The stand-in answers in place of a container, and says in its answer that
// it is a simulation. It exists so the protocol can be exercised without a
// container runtime: the tests use it, and so does anybody who wants to
// see the platform work before they have a fleet's rootfs.
//
// A sandbox that is handed to the command is used as it is: the tests keep
// hold of the stand-in that way, so they can ask it what it knows.
//
// The fleet directory holds the rootfs every box is made from:
//
//	<dir>/rootfs            the template
//	<dir>/boxes/<box>       the boxes' own copies
func nodeSandbox(ctx context.Context, g *globals, dir string, env *Env) (sandbox.Sandbox, error) {
	if env != nil && env.Sandbox != nil {
		return env.Sandbox, nil
	}

	rootfs := filepath.Join(dir, "rootfs")
	boxes := filepath.Join(dir, "boxes")

	switch g.sandbox {
	case "stub":
		return sandbox.NewStub(), nil
	case "podman":
		return newPodmanSandbox(ctx, g, rootfs, boxes, env)
	}

	// The automatic choice: a machine with a rootfs runs boxes in
	// containers, and a machine without one cannot run boxes at all.
	if runtime.GOOS != "linux" {
		return nil, fmt.Errorf("a fleet node runs its boxes in containers, and that needs Linux — this is %s (--sandbox stub runs the stand-in instead)", runtime.GOOS)
	}
	if _, err := os.Stat(rootfs); err != nil {
		return nil, fmt.Errorf("the fleet directory %s has no rootfs — put the fleet's rootfs at %s, or use --sandbox stub to run the stand-in instead", dir, rootfs)
	}
	return newPodmanSandbox(ctx, g, rootfs, boxes, env)
}

// newPodmanSandbox returns the sandbox that runs boxes in containers.
func newPodmanSandbox(ctx context.Context, g *globals, rootfs, boxes string, env *Env) (sandbox.Sandbox, error) {
	return sandbox.New(ctx, sandbox.Options{
		Binary:   strings.TrimSpace(os.Getenv("TNT_PODMAN")),
		RootFS:   rootfs,
		BoxesDir: boxes,
		Logf:     func(format string, args ...any) { fmt.Fprintf(env.Stderr, format+"\n", args...) },
	})
}

// fleetDir is where this machine keeps the rootfs and the boxes.
//
// The flag wins, then the environment, then the usual place. The
// directory is the machine's own: it is where its boxes live, and
// where they are when another machine takes them over.
func fleetDir(g *globals) string {
	if dir := strings.TrimSpace(g.fleetDir); dir != "" {
		return dir
	}
	return defaultFleetDir()
}

// defaultFleetDir is where a machine keeps the rootfs and the boxes.
func defaultFleetDir() string {
	if dir := strings.TrimSpace(os.Getenv("TNT_FLEET_DIR")); dir != "" {
		return dir
	}
	if dir := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); dir != "" {
		return filepath.Join(dir, "tnt", "fleet")
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "fleet"
	}
	return filepath.Join(home, ".local", "share", "tnt", "fleet")
}
