package store

import (
	"context"
	"testing"

	"tnthub.com/tnt/internal/api"
)

// TestRegisterNode_机群只能有一台机器 is the fleet's rule about machines.
//
// A fleet's boxes live in the machine's fleet directory. Two machines
// that keep their directories on their own disks cannot hand a box
// over — the box would come back without its files — so a fleet has one
// machine until that is not a problem.
func TestRegisterNode_机群只能有一台机器(t *testing.T) {
	_, backend := newFleetBackend(t, "tok_abc")
	createFleet(t, backend, "team")

	// The first machine keeps its boxes on its own disk.
	if _, err := backend.RegisterNode(context.Background(), "team", "web-01", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}

	// A second machine with its own disk cannot join.
	_, err := backend.RegisterNode(context.Background(), "team", "web-02", false)
	if err == nil {
		t.Fatal("the second machine was let in, but its boxes live on its own disk")
	}
	fault, _ := api.AsFault(err)
	if fault == nil || fault.Code != api.CodeFleetMachineConflict {
		t.Errorf("error = %v, want a fleet_machine_conflict fault", err)
	}

	// The fleet still has one machine.
	nodes, err := backend.ListNodes(context.Background(), "team")
	if err != nil {
		t.Fatalf("ListNodes failed: %v", err)
	}
	if len(nodes) != 1 {
		t.Errorf("the fleet has %d machines, want 1", len(nodes))
	}
}

// TestRegisterNode_共享目录的机器可以入伙 is the other half.
//
// When every machine keeps its fleet directory on JuiceFS, the files
// are the same wherever the box goes, and a second machine is allowed.
func TestRegisterNode_共享目录的机器可以入伙(t *testing.T) {
	_, backend := newFleetBackend(t, "tok_abc")
	createFleet(t, backend, "team")

	if _, err := backend.RegisterNode(context.Background(), "team", "web-01", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := backend.RegisterNode(context.Background(), "team", "web-02", true); err != nil {
		t.Fatalf("the second machine was refused: %v", err)
	}

	nodes, err := backend.ListNodes(context.Background(), "team")
	if err != nil {
		t.Fatalf("ListNodes failed: %v", err)
	}
	if len(nodes) != 2 {
		t.Errorf("the fleet has %d machines, want 2", len(nodes))
	}
}

// TestRegisterNode_一台不共享就不许第二台 is the rule from the other
// side.
//
// The machine that is already there keeps its boxes on its own disk,
// so a second machine would break the rule whatever it says about
// itself.
func TestRegisterNode_一台不共享就不许第二台(t *testing.T) {
	_, backend := newFleetBackend(t, "tok_abc")
	createFleet(t, backend, "team")

	if _, err := backend.RegisterNode(context.Background(), "team", "web-01", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}

	// The second machine is on JuiceFS, but the first one is not: the
	// fleet still may not have two machines.
	_, err := backend.RegisterNode(context.Background(), "team", "web-02", true)
	if err == nil {
		t.Fatal("the second machine was let in, but the first one keeps its boxes on its own disk")
	}
	fault, _ := api.AsFault(err)
	if fault == nil || fault.Code != api.CodeFleetMachineConflict {
		t.Errorf("error = %v, want a fleet_machine_conflict fault", err)
	}
}

// TestRegisterNode_同一台机器回来不算第二台 is the machine that comes
// back.
//
// A machine that lost its connection and comes back is the machine that
// was there: it is not a second machine, and the rule does not turn it
// away.
func TestRegisterNode_同一台机器回来不算第二台(t *testing.T) {
	_, backend := newFleetBackend(t, "tok_abc")
	createFleet(t, backend, "team")

	first, err := backend.RegisterNode(context.Background(), "team", "web-01", false)
	if err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	again, err := backend.RegisterNode(context.Background(), "team", "web-01", false)
	if err != nil {
		t.Fatalf("the machine could not come back: %v", err)
	}
	if first.ID != again.ID {
		t.Errorf("the machine changed identity: %q then %q", first.ID, again.ID)
	}
}

// TestRegisterNode_机群之间互不相干 is the other principle.
//
// The rule is about one fleet's machines: a machine of another fleet
// says nothing about this one.
func TestRegisterNode_机群之间互不相干(t *testing.T) {
	_, backend := newFleetBackend(t, "tok_abc")
	createFleet(t, backend, "team")
	createFleet(t, backend, "other")

	if _, err := backend.RegisterNode(context.Background(), "team", "web-01", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	// A machine of another fleet may have its own disk: the boxes of
	// this fleet never go there.
	if _, err := backend.RegisterNode(context.Background(), "other", "other-01", false); err != nil {
		t.Fatalf("the machine of the other fleet was refused: %v", err)
	}
}

// TestPlaceBox_箱子不跨机群 is the box's rule.
//
// A box stays in the fleet it was placed in: the machine it runs on is
// a machine of that fleet, and of no other.
func TestPlaceBox_箱子不跨机群(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")

	// The newest fleet is the one a new box goes into, so the other
	// fleet is made first.
	createFleet(t, backend, "other")
	createFleet(t, backend, "team")

	// Two machines of the fleet that holds the box, and one of the
	// other fleet.
	if _, err := backend.RegisterNode(context.Background(), "team", "web-01", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := backend.RegisterNode(context.Background(), "team", "web-02", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := backend.RegisterNode(context.Background(), "other", "other-01", true); err != nil {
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

	placed, node, err := store.PlaceBox(box.ID)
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

// TestPlaceBox_换机器了旧机器要放手 is the handover.
//
// A box that moves to another machine leaves a container behind: the
// machine that carried it has to stop it, or two machines would write
// to one box's files.
func TestPlaceBox_换机器了旧机器要放手(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	createFleet(t, backend, "team")

	if _, err := backend.RegisterNode(context.Background(), "team", "web-01", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := backend.RegisterNode(context.Background(), "team", "web-02", true); err != nil {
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

	placed, node, err := store.PlaceBox(box.ID)
	if err != nil {
		t.Fatalf("PlaceBox failed: %v", err)
	}
	if node.Host != "web-02" {
		t.Fatalf("the box went to %q, want the machine that is there (%q)", node.Host, "web-02")
	}

	// The machine that carried it has to let the box go.
	if placed.Release == "" {
		t.Fatal("the machine that carried the box was not told to let it go")
	}
	if placed.Release == node.ID {
		t.Error("the machine that carries the box now was told to let it go")
	}

	waiting := store.BoxesToRelease(placed.Release)
	if len(waiting) != 1 || waiting[0].ID != box.ID {
		t.Errorf("the machine was told about %v, want the box %s", waiting, box.ID)
	}

	// And the note is gone once the machine has done it.
	if err := store.ClearRelease(box.ID); err != nil {
		t.Fatalf("ClearRelease failed: %v", err)
	}
	if waiting := store.BoxesToRelease(placed.Release); len(waiting) != 0 {
		t.Errorf("the machine was still told about %v", waiting)
	}
}

// TestPlaceBox_箱子没换机器就不用放手 is the other half.
//
// A box that stays where it is leaves nothing behind.
func TestPlaceBox_箱子没换机器就不用放手(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	createFleet(t, backend, "team")

	if _, err := backend.RegisterNode(context.Background(), "team", "web-01", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	placed, _, err := store.PlaceBox(box.ID)
	if err != nil {
		t.Fatalf("PlaceBox failed: %v", err)
	}
	if placed.Release != "" {
		t.Errorf("the box was left to be let go by %q, but it did not move", placed.Release)
	}
}
