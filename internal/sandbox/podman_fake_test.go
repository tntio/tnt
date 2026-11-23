package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// TestPodman_SaysWhyTheBoxDidNotComeUp is the reason a box did not come up.
//
// The container is run with --rm, so the runtime takes it away when it
// exits — and with it the reason. The machine runs the box once more
// without --rm, so what the box said is still there to be read, and that
// is what the operator is told.
func TestPodman_SaysWhyTheBoxDidNotComeUp(t *testing.T) {
	fake := &fakePodman{dies: true}
	manager := newFakeManager(t, fake)

	_, err := manager.Ensure(context.Background(), "web", 22)
	if err == nil {
		t.Fatal("the box came up, but the runtime never made it")
	}
	if !strings.Contains(err.Error(), "did not come up") {
		t.Errorf("the error does not say the box did not come up: %v", err)
	}
	if !strings.Contains(err.Error(), "the box cannot boot") {
		t.Errorf("the error does not say what the box said: %v", err)
	}
	if !strings.Contains(err.Error(), "code 1") {
		t.Errorf("the error does not say what the box exited with: %v", err)
	}

	// The first run is the way boxes are run: with --rm, so nothing is
	// left behind on the machine.
	if len(fake.starts) < 1 {
		t.Fatalf("the box was never run: %v", fake.calls)
	}
	if !hasFlag(fake.starts[0], "--rm") {
		t.Errorf("the box was not run with --rm: %s", strings.Join(fake.starts[0], " "))
	}

	// The second run keeps the container: that is where the reason is.
	if len(fake.starts) < 2 {
		t.Fatalf("the box was not run again to find out why: %v", fake.calls)
	}
	if hasFlag(fake.starts[1], "--rm") {
		t.Errorf("the run that looks for the reason took the container away: %s", strings.Join(fake.starts[1], " "))
	}

	// And the container of that second run is taken away afterwards: the
	// machine keeps nothing.
	if fake.there {
		t.Error("the container was left behind")
	}
}

// TestPodman_NoContainerIsLeftBehind is the ordinary box.
//
// The container is run with --rm, so the runtime takes it away when it
// exits, and a box that sleeps leaves nothing behind on the machine.
func TestPodman_NoContainerIsLeftBehind(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	address, err := manager.Ensure(context.Background(), "web", 22)
	if err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}
	if address == "" {
		t.Fatal("the box has no address")
	}
	if len(fake.starts) != 1 {
		t.Fatalf("the box was run %d times, want 1", len(fake.starts))
	}
	if !hasFlag(fake.starts[0], "--rm") {
		t.Errorf("the box was not run with --rm: %s", strings.Join(fake.starts[0], " "))
	}
	if !fake.there {
		t.Error("the box is not running")
	}

	// A box that goes to sleep leaves nothing behind.
	if err := manager.Stop(context.Background(), "web"); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if fake.there {
		t.Error("the container was left behind")
	}
}

// newFakeManager returns a sandbox that asks a stand-in runtime.
func newFakeManager(t *testing.T, fake *fakePodman) *Manager {
	t.Helper()

	return &Manager{
		opts: Options{
			RootFS:   tempRootfs(t, true),
			BoxesDir: t.TempDir(),
		},
		binary: "podman",
		boxes:  map[string]*box{},
		runner: fake.run,
	}
}

// fakePodman is a runtime that is not a runtime.
//
// It answers what the sandbox asks and remembers what it was asked, so
// the shapes of the calls can be checked without a container runtime.
type fakePodman struct {
	mu sync.Mutex

	// dies says the box falls over right away: a container that was run
	// with --rm is taken away with it, and one that was run without is
	// there, stopped, with the reason in it.
	dies bool
	// there says the container is there.
	there bool
	// up says the container is running.
	up bool
	// starts holds every run, in order.
	starts [][]string
	// calls holds every call, in order.
	calls [][]string
}

// run answers one podman call.
func (f *fakePodman) run(ctx context.Context, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, args)

	if len(args) == 0 {
		return nil, nil
	}

	switch args[0] {
	case "info":
		return []byte("false"), nil

	case "run":
		f.starts = append(f.starts, args)
		removed := hasFlag(args, "--rm")
		switch {
		case !f.dies:
			f.there = true
			f.up = true
		case removed:
			// The runtime took it away when it exited.
			f.there = false
			f.up = false
		default:
			// It is there, stopped, and it says why.
			f.there = true
			f.up = false
		}
		return nil, nil

	case "inspect":
		format := ""
		for i, arg := range args {
			if arg == "--format" && i+1 < len(args) {
				format = args[i+1]
			}
		}
		if !f.there {
			return []byte(fmt.Sprintf("Error: no such object: %q", args[1])), errors.New("exit status 1")
		}
		if strings.Contains(format, "ExitCode") {
			return []byte("1"), nil
		}
		if strings.Contains(format, "Gateway") {
			// The box's own address, and the address the box
			// reaches the machine at.
			if f.up {
				return []byte("10.89.0.2|10.89.0.1"), nil
			}
			return []byte("|"), nil
		}
		if f.up {
			return []byte("true|10.89.0.2"), nil
		}
		return []byte("false|"), nil

	case "logs":
		return []byte("the box cannot boot: this init gives up"), nil

	case "stop", "rm":
		f.there = false
		f.up = false
		return nil, nil
	}

	return nil, nil
}

// hasFlag says whether the command has that flag.
func hasFlag(args []string, flag string) bool {
	for _, arg := range args {
		if arg == flag {
			return true
		}
	}
	return false
}
