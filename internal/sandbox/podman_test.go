package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestPodman_TheBoxIsARunningContainer is the real thing: a box in a container,
// with the rootfs's own init as its first process.
//
// It needs a fleet rootfs and a rootful podman, so it is skipped when
// either is missing — the machine running the tests may have neither, and
// a test that cannot run must say so rather than fail.
func TestPodman_TheBoxIsARunningContainer(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("a fleet node runs its boxes on Linux")
	}
	rootfs := strings.TrimSpace(os.Getenv("TNT_TEST_ROOTFS"))
	if rootfs == "" {
		t.Skip("TNT_TEST_ROOTFS is not set — there is no rootfs to make a box from")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman is not on PATH")
	}

	ctx := context.Background()
	manager, err := New(ctx, Options{
		RootFS:   rootfs,
		BoxesDir: t.TempDir(),
		Logf:     func(format string, args ...any) { t.Logf(format, args...) },
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	address, err := manager.Ensure(ctx, "web", 22)
	if err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}
	if address == "" {
		t.Fatal("the box has no address")
	}
	t.Cleanup(func() { manager.Remove(context.Background(), "web") })

	// The container's first process is the rootfs's own init. This is the
	// whole point: a box is a machine, and a machine boots an init.
	out, err := podmanRaw(ctx, "inspect", containerName("web"), "--format", "{{.Path}} {{.Args}}")
	if err != nil {
		t.Fatalf("the container is not there: %v: %s", err, out)
	}
	if !strings.Contains(out, initBinary) {
		t.Errorf("the container runs %q, want the rootfs's %s", strings.TrimSpace(out), initBinary)
	}

	// Another port of the same box does not restart the box: the box is
	// on the bridge, and a port is just an address on it.
	before := podmanOutput(t, ctx, "inspect", containerName("web"), "--format", "{{.Id}}")
	second, err := manager.Ensure(ctx, "web", 80)
	if err != nil {
		t.Fatalf("the second Ensure failed: %v", err)
	}
	if second == address {
		t.Errorf("the two ports have the same address: %q", second)
	}
	after := podmanOutput(t, ctx, "inspect", containerName("web"), "--format", "{{.Id}}")
	if before != after {
		t.Errorf("the box was restarted for the second port: %q then %q", before, after)
	}

	// A removed box leaves nothing behind.
	if err := manager.Remove(ctx, "web"); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}
	if out, err := podmanRaw(ctx, "inspect", containerName("web"), "--format", "{{.Id}}"); err == nil {
		t.Errorf("the container is still there: %s", out)
	}
}

// TestPodman_ASleepingBoxLeavesNoContainer is the sleeping box.
//
// A box that nobody uses is put to sleep, and the machine it sleeps on
// keeps nothing of it: the container is taken away when it exits, so
// there is no corpse lying around. The box's files stay, and waking it
// up is a new container over the same files.
func TestPodman_ASleepingBoxLeavesNoContainer(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("a fleet node runs its boxes on Linux")
	}
	rootfs := strings.TrimSpace(os.Getenv("TNT_TEST_ROOTFS"))
	if rootfs == "" {
		t.Skip("TNT_TEST_ROOTFS is not set — there is no rootfs to make a box from")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman is not on PATH")
	}

	ctx := context.Background()
	manager, err := New(ctx, Options{
		RootFS:   rootfs,
		BoxesDir: t.TempDir(),
		Logf:     func(format string, args ...any) { t.Logf(format, args...) },
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	t.Cleanup(func() { manager.Remove(context.Background(), "web") })

	if _, err := manager.Ensure(ctx, "web", 22); err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}

	// The box goes to sleep.
	if err := manager.Stop(ctx, "web"); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}

	// Nothing of it is left on the machine.
	if out, err := podmanRaw(ctx, "inspect", containerName("web"), "--format", "{{.Id}}"); err == nil {
		t.Errorf("the container is still there: %s", out)
	}

	// The box's files are still there: the box is asleep, not gone.
	dir := filepath.Join(manager.opts.BoxesDir, boxDir("web"), "rootfs")
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("the box's files are gone: %v", err)
	}

	// Waking it up is a new container over the same files.
	if _, err := manager.Ensure(ctx, "web", 22); err != nil {
		t.Fatalf("the second Ensure failed: %v", err)
	}
	out, err := podmanRaw(ctx, "inspect", containerName("web"), "--format", "{{.State.Running}}")
	if err != nil {
		t.Fatalf("the container is not there: %v: %s", err, out)
	}
	if strings.TrimSpace(out) != "true" {
		t.Errorf("the box did not wake up: %s", strings.TrimSpace(out))
	}
}

// podmanOutput runs a podman subcommand and returns what it said.
func podmanOutput(t *testing.T, ctx context.Context, args ...string) string {
	t.Helper()

	out, err := podmanRaw(ctx, args...)
	if err != nil {
		t.Fatalf("podman %s failed: %v: %s", strings.Join(args, " "), err, out)
	}
	return out
}

// podmanRaw runs a podman subcommand and returns what it said.
func podmanRaw(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, "podman", args...).CombinedOutput()
	return string(out), err
}
