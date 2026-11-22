package sshd

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLoadHostKey_TheMachinesKeyStaysOnTheMachine is the key.
//
// It belongs to the machine, not to a box: every box the machine
// carries is reached with the same key, and the key survives a restart,
// so a client that remembers it is not told something new every time
// the machine comes back.
func TestLoadHostKey_TheMachinesKeyStaysOnTheMachine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssh_host_ed25519")

	first, err := LoadHostKey(path)
	if err != nil {
		t.Fatalf("LoadHostKey failed: %v", err)
	}
	if first == nil {
		t.Fatal("no key was made")
	}

	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the key was not written: %v", err)
	}

	// The second time, the key that is there is the one that is used.
	second, err := LoadHostKey(path)
	if err != nil {
		t.Fatalf("LoadHostKey failed: %v", err)
	}
	if got, want := string(second.PublicKey().Marshal()), string(first.PublicKey().Marshal()); got != want {
		t.Error("the machine's key changed between two runs")
	}
}

// TestHostKeyPath_TheKeyFollowsTheNodeFile is where the key lives.
//
// It sits next to the node file, so $TNT_CONFIG_DIR moves both.
func TestHostKeyPath_TheKeyFollowsTheNodeFile(t *testing.T) {
	path := HostKeyPath("/home/somebody/.config/tnt/node.json")
	want := "/home/somebody/.config/tnt/ssh_host_ed25519"
	if path != want {
		t.Errorf("the key path is %q, want %q", path, want)
	}
}
