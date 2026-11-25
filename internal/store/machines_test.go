package store

import (
	"context"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
)

// TestRegisterNode_AFleetHasOneMachine is the fleet's rule about machines.
//
// A fleet's boxes live in the machine's fleet directory. Two machines
// that keep their directories on their own disks cannot hand a box
// over — the box would come back without its files — so a fleet has one
// machine until that is not a problem.
func TestRegisterNode_AFleetHasOneMachine(t *testing.T) {
	_, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")

	// The first machine keeps its boxes on its own disk.
	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-01", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}

	// A second machine with its own disk cannot join.
	_, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-02", false)
	if err == nil {
		t.Fatal("the second machine was let in, but its boxes live on its own disk")
	}
	fault, _ := api.AsFault(err)
	if fault == nil || fault.Code != api.CodeFleetMachineConflict {
		t.Errorf("error = %v, want a fleet_machine_conflict fault", err)
	}

	// The fleet still has one machine.
	nodes, err := backend.ListNodes(context.Background(), fleetIDOf(t, backend, "team"))
	if err != nil {
		t.Fatalf("ListNodes failed: %v", err)
	}
	if len(nodes) != 1 {
		t.Errorf("the fleet has %d machines, want 1", len(nodes))
	}
}

// TestRegisterNode_AMachineWithASharedDirectoryMayJoin is the other half.
//
// When every machine keeps its fleet directory on JuiceFS, the files
// are the same wherever the box goes, and a second machine is allowed.
func TestRegisterNode_AMachineWithASharedDirectoryMayJoin(t *testing.T) {
	_, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")

	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-01", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-02", true); err != nil {
		t.Fatalf("the second machine was refused: %v", err)
	}

	nodes, err := backend.ListNodes(context.Background(), fleetIDOf(t, backend, "team"))
	if err != nil {
		t.Fatalf("ListNodes failed: %v", err)
	}
	if len(nodes) != 2 {
		t.Errorf("the fleet has %d machines, want 2", len(nodes))
	}
}

// TestRegisterNode_ASecondMachineNeedsASharedDirectory is the rule from the other
// side.
//
// The machine that is already there keeps its boxes on its own disk,
// so a second machine would break the rule whatever it says about
// itself.
func TestRegisterNode_ASecondMachineNeedsASharedDirectory(t *testing.T) {
	_, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")

	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-01", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}

	// The second machine is on JuiceFS, but the first one is not: the
	// fleet still may not have two machines.
	_, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-02", true)
	if err == nil {
		t.Fatal("the second machine was let in, but the first one keeps its boxes on its own disk")
	}
	fault, _ := api.AsFault(err)
	if fault == nil || fault.Code != api.CodeFleetMachineConflict {
		t.Errorf("error = %v, want a fleet_machine_conflict fault", err)
	}
}

// TestRegisterNode_TheSameMachineComingBackIsNotASecondOne is the machine that comes
// back.
//
// A machine that lost its connection and comes back is the machine that
// was there: it is not a second machine, and the rule does not turn it
// away.
func TestRegisterNode_TheSameMachineComingBackIsNotASecondOne(t *testing.T) {
	_, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")

	first, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-01", false)
	if err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	again, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-01", false)
	if err != nil {
		t.Fatalf("the machine could not come back: %v", err)
	}
	if first.ID != again.ID {
		t.Errorf("the machine changed identity: %q then %q", first.ID, again.ID)
	}
}

// TestRegisterNode_FleetsAreIndependent is the other principle.
//
// The rule is about one fleet's machines: a machine of another fleet
// says nothing about this one.
func TestRegisterNode_FleetsAreIndependent(t *testing.T) {
	_, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	usableFleet(t, backend, "other")

	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-01", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	// A machine of another fleet may have its own disk: the boxes of
	// this fleet never go there.
	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "other"), "other-01", false); err != nil {
		t.Fatalf("the machine of the other fleet was refused: %v", err)
	}
}

// Gherkin scenario: 沙箱落在机群的机器上 (features/machines.feature)
// TestPlaceBox_ABoxDoesNotCrossFleets is the box's rule.
//
// A box stays in the fleet it was placed in: the machine it runs on is
// a machine of that fleet, and of no other.
func TestPlaceBox_ABoxDoesNotCrossFleets(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")

	// The newest fleet is the one a new box goes into, so the other
	// fleet is made first.
	usableFleet(t, backend, "other")
	usableFleet(t, backend, "team")

	// Two machines of the fleet that holds the box, and one of the
	// other fleet.
	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-01", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-02", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "other"), "other-01", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}

	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	// The machine that carried the box goes away.
	if err := store.MarkNodeLost("team", "web-01"); err != nil {
		t.Fatalf("MarkNodeLost failed: %v", err)
	}

	placed, node, _, err := store.PlaceBox(box.ID)
	if err != nil {
		t.Fatalf("PlaceBox failed: %v", err)
	}
	if node.Host == "other-01" {
		t.Errorf("the box went to %q, which is a machine of another fleet", node.Host)
	}
	if node.Fleet != placed.Fleet {
		t.Errorf("the box is on a machine of fleet %q, but the box belongs to fleet %q", node.Fleet, placed.Fleet)
	}
}

// TestPlaceBox_TheOldMachineLetsGoWhenTheBoxMoves is the handover.
//
// A box that moves to another machine leaves a container behind: the
// machine that carried it has to stop it, or two machines would write
// to one box's files.
func TestPlaceBox_TheOldMachineLetsGoWhenTheBoxMoves(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")

	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-01", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-02", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	// The machine that carried the box goes away.
	if err := store.MarkNodeLost("team", "web-01"); err != nil {
		t.Fatalf("MarkNodeLost failed: %v", err)
	}

	_, node, left, err := store.PlaceBox(box.ID)
	if err != nil {
		t.Fatalf("PlaceBox failed: %v", err)
	}
	if node.Host != "web-02" {
		t.Fatalf("the box went to %q, want the machine that is there (%q)", node.Host, "web-02")
	}

	// The machine that carried it has to let the box go.
	if left == "" {
		t.Fatal("the machine that carried the box was not named")
	}
	if left == node.ID {
		t.Error("the machine that carries the box now was named as the one that left")
	}
}

// TestPlaceBox_TheMachineKeepsItWhenTheBoxDoesNotMove is the other half.
//
// A box that stays where it is leaves nothing behind.
func TestPlaceBox_TheMachineKeepsItWhenTheBoxDoesNotMove(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")

	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-01", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	placed, _, left, err := store.PlaceBox(box.ID)
	if err != nil {
		t.Fatalf("PlaceBox failed: %v", err)
	}
	if left != "" {
		t.Errorf("the box was said to have left %q, but it did not move", left)
	}
	if placed.Node == "" {
		t.Error("the box is not on a machine")
	}
}
