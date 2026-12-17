package platform

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/sandbox"
	"gitea.com/tnthub/tnt/internal/store"
)

// countingSandbox remembers the boxes it was asked to start and to stop.
type countingSandbox struct {
	mu      sync.Mutex
	started []string
	stopped []string
}

func (s *countingSandbox) Start(_ context.Context, box string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = append(s.started, box)
	return nil
}

func (s *countingSandbox) startedBoxes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.started...)
}

func (s *countingSandbox) stoppedBoxes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.stopped...)
}

func (s *countingSandbox) Ensure(context.Context, string, int) (string, error) {
	return "127.0.0.1:1", nil
}

// Dial opens a connection to a port of the box, from inside the box.
//
// The stand-in has nothing to connect to.
func (s *countingSandbox) Dial(context.Context, string, string, int) (net.Conn, error) {
	return nil, fmt.Errorf("the box has no port")
}

func (s *countingSandbox) Refresh(string) {}

func (s *countingSandbox) Remove(context.Context, string) error { return nil }

func (s *countingSandbox) Stop(_ context.Context, box string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = append(s.stopped, box)
	return nil
}

func (s *countingSandbox) SetLimits(int, int) {}

// Exec pretends to run a command in a box.
//
// The stand-in has no container: it says what it would have run and
// comes back with a status.
func (s *countingSandbox) Exec(_ context.Context, box string, spec sandbox.ExecSpec, _ io.Reader, stdout, _ io.Writer) (int, error) {
	fmt.Fprintf(stdout, "ran %s in %s\n", spec.Command, box)
	return 0, nil
}

// Program says where a program is in the box.
//
// The stand-in has no programs: the tests that use it do not run any.
func (s *countingSandbox) Program(context.Context, string, string) (string, error) {
	return "", sandbox.ErrNoProgram
}

// AgentSocket makes a socket the box can reach.
//
// The stand-in has no box to put a socket in.
func (s *countingSandbox) AgentSocket(context.Context, string) (net.Listener, string, error) {
	return nil, "", fmt.Errorf("the stand-in has no socket to give")
}

// Socket makes a unix socket in the box.
//
// The stand-in has no box to put a socket in.
func (s *countingSandbox) Socket(context.Context, string, string) (net.Listener, error) {
	return nil, fmt.Errorf("the stand-in has no socket to give")
}

// Network says what the machine and the box look like to each other.
//
// The stand-in has no network of its own: both are on the loopback.
func (s *countingSandbox) Network(context.Context, string) (*sandbox.Network, error) {
	return &sandbox.Network{Box: "127.0.0.1", Host: "127.0.0.1"}, nil
}

// Networks says what networks the machine has. This stand-in has none of
// its own.
func (s *countingSandbox) Networks(context.Context) ([]string, error) { return nil, nil }

// Running says what the machine has running: the boxes it started and
// that it has not stopped.
func (s *countingSandbox) Running(context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	stopped := map[string]bool{}
	for _, box := range s.stopped {
		stopped[box] = true
	}
	boxes := []string{}
	for _, box := range s.started {
		if !stopped[box] {
			boxes = append(boxes, box)
		}
	}
	return boxes, nil
}

// Gherkin scenario: 新建的沙箱会被机器启动 (features/node.feature)
// TestCreateBox_TheMachineStartsTheNewBox is a box that was just made.
//
// A box is a machine: it is not asleep, it has to be booted. The platform
// puts it on a machine of its fleet and tells that machine to start it.
func TestCreateBox_TheMachineStartsTheNewBox(t *testing.T) {
	srv, ts, statePath := startHub(t)
	stand := &countingSandbox{}
	startMachineWith(t, srv, ts, "tok_abc", "team", "web-01", false, nil, stand)
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	code, out := do(t, srv, http.MethodPost, "/api/v1/boxes", "tok_abc", `{"name":"web","from":"rootfs"}`)
	if code != http.StatusCreated {
		t.Fatalf("create box: status = %d, want 201\nbody: %v", code, out)
	}
	box, _ := out["id"].(string)
	if box == "" {
		t.Fatalf("the box has no id: %v", out)
	}

	// The machine was told to start it.
	deadline := time.Now().Add(3 * time.Second)
	var started []string
	for time.Now().Before(deadline) {
		started = stand.startedBoxes()
		if len(started) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(started) != 1 || started[0] != box {
		t.Errorf("the machine was told to start %v, want %q", started, box)
	}

	// And the machine said what happened, so the platform wrote it down.
	deadline = time.Now().Add(3 * time.Second)
	var got boxRecord
	for time.Now().Before(deadline) {
		got = boxRecordOf(t, statePath, box)
		if len(got.Events) > 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got.State != api.BoxStateRunning {
		t.Errorf("the box is %q, want %q", got.State, api.BoxStateRunning)
	}
	if len(got.Events) < 2 {
		t.Fatalf("the box has %d events, want more: %+v", len(got.Events), got.Events)
	}
	newest := got.Events[len(got.Events)-1]
	if newest.Kind != api.BoxStateRunning || newest.Message != "the box came up" {
		t.Errorf("the newest event is %+v, want the box coming up", newest)
	}
}

// brokenSandbox is a machine whose boxes never come up.
//
// It stands in for a rootfs whose init gives up: the box cannot be
// started, and the machine has to say why.
type brokenSandbox struct{}

// Start fails: the box does not come up.
func (brokenSandbox) Start(context.Context, string) error {
	return fmt.Errorf("the box cannot boot: this init gives up")
}

// Ensure fails: the box does not come up.
func (brokenSandbox) Ensure(context.Context, string, int) (string, error) {
	return "", fmt.Errorf("the box cannot boot: this init gives up")
}

// Dial fails: the box does not come up.
func (brokenSandbox) Dial(context.Context, string, string, int) (net.Conn, error) {
	return nil, fmt.Errorf("the box cannot boot: this init gives up")
}

// Refresh forgets what the machine knows.
func (brokenSandbox) Refresh(string) {}

// Remove takes the box away.
func (brokenSandbox) Remove(context.Context, string) error { return nil }

// Stop puts the box to sleep.
func (brokenSandbox) Stop(context.Context, string) error { return nil }

// SetLimits says how much of the machine the box may use.
func (brokenSandbox) SetLimits(int, int) {}

// Exec fails: the box does not come up, so there is nothing to run in.
func (brokenSandbox) Exec(context.Context, string, sandbox.ExecSpec, io.Reader, io.Writer, io.Writer) (int, error) {
	return 0, fmt.Errorf("the box cannot boot: this init gives up")
}

// Program fails: the box does not come up, so it has nothing.
func (brokenSandbox) Program(context.Context, string, string) (string, error) {
	return "", fmt.Errorf("the box cannot boot: this init gives up")
}

// AgentSocket fails: the box does not come up, so it has nothing.
func (brokenSandbox) AgentSocket(context.Context, string) (net.Listener, string, error) {
	return nil, "", fmt.Errorf("the box cannot boot: this init gives up")
}

// Socket fails: the box does not come up, so it has nothing.
func (brokenSandbox) Socket(context.Context, string, string) (net.Listener, error) {
	return nil, fmt.Errorf("the box cannot boot: this init gives up")
}

// Network fails: the box does not come up, so it has nothing.
func (brokenSandbox) Network(context.Context, string) (*sandbox.Network, error) {
	return nil, fmt.Errorf("the box cannot boot: this init gives up")
}

// Running says what the machine has running: nothing, because the box
// never came up.
func (brokenSandbox) Running(context.Context) ([]string, error) { return nil, nil }

func (brokenSandbox) Networks(context.Context) ([]string, error) { return nil, nil }

// TestNodeHub_ABoxThatWillNotBootIsAnError is the whole way round.
//
// Somebody connects; the machine tries to start the box and cannot; the
// platform is told, and the box is in error with the reason in its
// events.
func TestNodeHub_ABoxThatWillNotBootIsAnError(t *testing.T) {
	srv, ts, statePath := startHub(t)
	startMachineWith(t, srv, ts, "tok_abc", "team", "web-01", false, nil, brokenSandbox{})
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	backend := testBackend(t, store.NewStore(statePath), "tok_abc")
	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	// The platform asks the machine to publish the box's port. The
	// machine tries to start the box first, and that is where it fails.
	srv.hub.Assign(box.Node, "pub_1", box.ID, "web", 22, api.PublishKindPort)

	deadline := time.Now().Add(3 * time.Second)
	var got boxRecord
	for time.Now().Before(deadline) {
		got = boxRecordOf(t, statePath, box.ID)
		if got.State == api.BoxStateError {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if got.State != api.BoxStateError {
		t.Fatalf("the box is %q, want %q", got.State, api.BoxStateError)
	}
	if len(got.Events) == 0 {
		t.Fatal("the box has no events")
	}
	newest := got.Events[len(got.Events)-1]
	if newest.Kind != api.BoxStateError {
		t.Errorf("the newest event is %q, want %q", newest.Kind, api.BoxStateError)
	}
	if !strings.Contains(newest.Message, "this init gives up") {
		t.Errorf("the event says %q, want the reason the box did not come up", newest.Message)
	}
}
