package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestManager_TheBoxAndTheMachineHaveAnAddressEach is what the machine and the box
// look like to each other.
//
// A port that is forwarded to a box is the box's own address, and a
// port that is forwarded from a box is the machine's.
func TestManager_TheBoxAndTheMachineHaveAnAddressEach(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	network, err := manager.Network(context.Background(), "web")
	if err != nil {
		t.Fatalf("Network failed: %v", err)
	}
	if network.Box != "10.89.0.2" {
		t.Errorf("the box's own address is %q, want the one the runtime gave", network.Box)
	}
	if network.Host != "10.89.0.1" {
		t.Errorf("the machine's address is %q, want the one the runtime gave", network.Host)
	}
}

// TestManager_ASocketCanBeMadeInTheBox is the socket inside the box.
//
// The socket is in the box's own rootfs, so the box reaches it at the
// path that was asked for.
func TestManager_ASocketCanBeMadeInTheBox(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	// A socket's path is a fixed-size field, and the test's own
	// directory is long. The boxes are given a short one.
	boxes, err := os.MkdirTemp("", "tnt")
	if err != nil {
		t.Fatalf("make the boxes' directory: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(boxes) })
	manager.opts.BoxesDir = boxes

	listener, err := manager.Socket(context.Background(), "web", "/run/tnt/forward.sock")
	if err != nil {
		t.Fatalf("Socket failed: %v", err)
	}
	defer listener.Close()

	rootfs := filepath.Join(manager.opts.BoxesDir, boxDir("web"), "rootfs")
	onDisk := filepath.Join(rootfs, "run", "tnt", "forward.sock")
	if _, err := os.Stat(onDisk); err != nil {
		t.Fatalf("the socket is not in the box's rootfs: %v", err)
	}
}

// TestManager_ASocketThatGoesOutOfTheBoxIsRefused is the socket that goes out of
// the box.
//
// The socket is the box's, and the box's filesystem is where it
// belongs.
func TestManager_ASocketThatGoesOutOfTheBoxIsRefused(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	for _, path := range []string{"", "run/app.sock", "/../elsewhere.sock", "/run/../../elsewhere.sock"} {
		if _, err := manager.Socket(context.Background(), "web", path); err == nil {
			t.Errorf("the socket %q was accepted, want it refused", path)
		}
	}
}

// TestSocketPath_ThePathIsClean is the path itself.
//
// The path is the box's, so it has to be inside the box.
func TestSocketPath_ThePathIsClean(t *testing.T) {
	clean, err := socketPath("/run/app.sock")
	if err != nil {
		t.Fatalf("socketPath failed: %v", err)
	}
	if clean != "/run/app.sock" {
		t.Errorf("the path is %q, want it as it was written", clean)
	}

	if _, err := socketPath("/run/../etc/passwd"); err != nil {
		// The path is cleaned before it is used, and a path that
		// stays inside the box is fine.
		if !strings.Contains(err.Error(), "goes out of the box") {
			t.Errorf("the error is %v, want it about leaving the box", err)
		}
	}
}
