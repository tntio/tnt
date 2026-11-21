package platform

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/store"
)

// brokenSandbox is a machine whose boxes never come up.
//
// It stands in for a rootfs whose init gives up: the box cannot be
// started, and the machine has to say why.
type brokenSandbox struct{}

// Ensure fails: the box does not come up.
func (brokenSandbox) Ensure(context.Context, string, int) (string, error) {
	return "", fmt.Errorf("the box cannot boot: this init gives up")
}

// Refresh forgets what the machine knows.
func (brokenSandbox) Refresh(string) {}

// Remove takes the box away.
func (brokenSandbox) Remove(context.Context, string) error { return nil }

// Stop puts the box to sleep.
func (brokenSandbox) Stop(context.Context, string) error { return nil }

// SetLimits says how much of the machine the box may use.
func (brokenSandbox) SetLimits(int, int) {}

// TestNodeHub_箱子起不来平台记成error is the whole way round.
//
// Somebody connects; the machine tries to start the box and cannot; the
// platform is told, and the box is in error with the reason in its
// events.
func TestNodeHub_箱子起不来平台记成error(t *testing.T) {
	srv, ts, statePath := startHub(t)
	startMachineWith(t, srv, ts, "tok_abc", "team", "web-01", false, nil, brokenSandbox{})
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	backend := store.NewBackend(store.NewStore(statePath), "tok_abc")
	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	// The platform asks the machine to publish the box's port. The
	// machine tries to start the box first, and that is where it fails.
	srv.hub.Assign(box.Node, "pub_1", box.ID, "web", 22)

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
