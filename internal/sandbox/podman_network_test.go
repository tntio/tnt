package sandbox

import (
	"context"
	"strings"
	"testing"
)

// TestPodman_TheBoxIsAskedForOnItsOwnNetwork is the address of a box.
//
// A box is on a network of its own, and its address is on that network.
// The runtime keeps the address in the network's own entry: a container
// that is on a network of its own has no address at the top level, and a
// machine that asked there would find nothing.
//
// So the machine asks the runtime for the address on the box's own
// network, and the address it gets is one it can dial.
func TestPodman_TheBoxIsAskedForOnItsOwnNetwork(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	address, err := manager.Ensure(context.Background(), "web", 22)
	if err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}
	if address == "" || strings.HasPrefix(address, ":") {
		t.Fatalf("the box has no address of its own: %q", address)
	}
	if !strings.HasSuffix(address, ":22") {
		t.Errorf("the address is %q, want the box's own address on port 22", address)
	}

	// The address came from the box's own network: the runtime was asked
	// for it there, and not at the top level where there is none.
	asked := false
	for _, call := range fake.calls {
		if len(call) < 2 || call[0] != "inspect" {
			continue
		}
		for _, arg := range call {
			if strings.Contains(arg, "index .NetworkSettings.Networks") &&
				strings.Contains(arg, NetworkName("web")) {
				asked = true
			}
		}
	}
	if !asked {
		t.Errorf("the machine did not ask the runtime for the address on the box's own network %s", NetworkName("web"))
	}
}

// TestPodman_RunningSaysWhichBoxesAreUp is what the machine has running.
//
// The runtime is the truth: a container that is up is a box that is
// running. The label on the container is what says which box it is.
func TestPodman_RunningSaysWhichBoxesAreUp(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	boxes, err := manager.Running(context.Background())
	if err != nil {
		t.Fatalf("Running failed: %v", err)
	}
	if len(boxes) != 0 {
		t.Errorf("the machine has %v, want nothing", boxes)
	}

	if _, err := manager.Ensure(context.Background(), "web", 22); err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}

	boxes, err = manager.Running(context.Background())
	if err != nil {
		t.Fatalf("Running failed: %v", err)
	}
	if len(boxes) != 1 || boxes[0] != "web" {
		t.Errorf("the machine has %v, want the box web", boxes)
	}
}

// TestPodman_RunningUnderstandsTheRuntimeThatAnswersInJSON is the shape of
// the answer.
//
// The runtime is asked for JSON, because the ways of naming one label in
// a template differ between the versions of the runtime — one has the
// labels as a map of names and another has them as a list of
// "name=value" strings — and only the JSON says the same thing in both.
func TestPodman_RunningUnderstandsTheRuntimeThatAnswersInJSON(t *testing.T) {
	out := []byte(`[{"Id":"abc","Labels":{"tnt.box":"box_1234"}}]`)

	boxes, err := runningBoxes(out)
	if err != nil {
		t.Fatalf("runningBoxes failed: %v", err)
	}
	if len(boxes) != 1 || boxes[0] != "box_1234" {
		t.Errorf("the runtime says %v, want the box box_1234", boxes)
	}

	// Nothing running is an empty list, not an error.
	boxes, err = runningBoxes([]byte(`[]`))
	if err != nil {
		t.Fatalf("runningBoxes failed: %v", err)
	}
	if len(boxes) != 0 {
		t.Errorf("the runtime says %v, want nothing", boxes)
	}
}
