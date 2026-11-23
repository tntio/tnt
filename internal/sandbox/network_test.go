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
// port that is forwarded from a box is the machine's. Both are on the
// box's own network: the machine is at that network's gateway, and the
// box is at an address of its own on it.
func TestManager_TheBoxAndTheMachineHaveAnAddressEach(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	network, err := manager.Network(context.Background(), "web")
	if err != nil {
		t.Fatalf("Network failed: %v", err)
	}
	if network.Name != NetworkName("web") {
		t.Errorf("the box is on the network %q, want its own %q", network.Name, NetworkName("web"))
	}
	if network.Box != "10.89.1.2" {
		t.Errorf("the box's own address is %q, want the one the runtime gave", network.Box)
	}
	if network.Host != "10.89.1.1" {
		t.Errorf("the machine's address is %q, want the one the runtime gave", network.Host)
	}
}

// TestManager_EveryBoxHasItsOwnNetwork is the isolation.
//
// The machine carries many boxes. Two boxes on one network would be
// neighbours, and one of them could reach the other — so every box gets
// a network of its own, with an address of its own on it.
func TestManager_EveryBoxHasItsOwnNetwork(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	first, err := manager.Network(context.Background(), "web")
	if err != nil {
		t.Fatalf("Network failed: %v", err)
	}
	second, err := manager.Network(context.Background(), "api")
	if err != nil {
		t.Fatalf("Network failed: %v", err)
	}

	if first.Name == second.Name {
		t.Errorf("the two boxes are on the same network %q", first.Name)
	}
	if first.Box == second.Box {
		t.Errorf("the two boxes have the same address %q", first.Box)
	}
	if first.Host == second.Host {
		t.Errorf("the two boxes reach the machine at the same address %q", first.Host)
	}

	// The machine's answer is the runtime's: it has one network per
	// box, and no more.
	networks, err := manager.Networks(context.Background())
	if err != nil {
		t.Fatalf("Networks failed: %v", err)
	}
	if len(networks) != 2 {
		t.Errorf("the machine has %d networks, want 2: %v", len(networks), networks)
	}
}

// TestManager_TheBoxWakesUpOnItsOwnNetwork is the sleeping box.
//
// The box is asleep, not gone: it wakes up on the same network, with the
// same address of its own. The network goes when the box is deleted.
func TestManager_TheBoxWakesUpOnItsOwnNetwork(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	before, err := manager.Network(context.Background(), "web")
	if err != nil {
		t.Fatalf("Network failed: %v", err)
	}

	if err := manager.Stop(context.Background(), "web"); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}

	after, err := manager.Network(context.Background(), "web")
	if err != nil {
		t.Fatalf("the box did not wake up: %v", err)
	}
	if after.Name != before.Name {
		t.Errorf("the box woke up on the network %q, want its own %q", after.Name, before.Name)
	}
	if after.Box != before.Box {
		t.Errorf("the box woke up at %q, want the address it had: %q", after.Box, before.Box)
	}
	if after.Host != before.Host {
		t.Errorf("the box reaches the machine at %q, want the gateway of its own network: %q", after.Host, before.Host)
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
