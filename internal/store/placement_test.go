package store

import (
	"context"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
)

// TestNodeLoad_TheLoadIsBoxesOverMachines pins down the load.
//
// A machine is as full as its boxes make it: the bigger of the CPU
// share and the memory share. A machine with nothing on it is empty.
func TestNodeLoad_TheLoadIsBoxesOverMachines(t *testing.T) {
	// Two boxes of 1 CPU and 1 GiB on a machine of 4 CPUs and 4 GiB:
	// the CPUs are half used, the memory is half used.
	if got := nodeLoad(2, 4, 4096, 1, 1024); got != 0.5 {
		t.Errorf("load = %v, want 0.5", got)
	}

	// The CPUs are the bigger share: the machine is fuller than the
	// memory says.
	if got := nodeLoad(2, 4, 8192, 2, 1024); got != 1 {
		t.Errorf("load = %v, want 1", got)
	}

	// The memory is the bigger share.
	if got := nodeLoad(2, 8192, 4096, 1, 1024); got != 0.5 {
		t.Errorf("load = %v, want 0.5", got)
	}

	// An empty machine is empty.
	if got := nodeLoad(0, 4, 4096, 2, 1024); got != 0 {
		t.Errorf("load = %v, want 0", got)
	}

	// A machine that has not said how big it is is measured against the
	// default, and a box whose fleet has not said is sized like the
	// default box. The default box is a quarter of the default machine:
	// the platform guesses that a box is worth 1 CPU and 1 GiB, and a
	// machine is worth 4 CPUs and 8 GiB. A guess that said one box was
	// the whole machine would mean a machine could never hold two.
	if got := nodeLoad(1, 0, 0, 0, 0); got != 0.25 {
		t.Errorf("load = %v, want 0.25 (one default box on one default machine)", got)
	}
}

// Gherkin scenario: 沙箱落在最闲的机器上 (features/machines.feature)
// TestPickNode_TheIdleMachineTakesTheBox is the placement rule.
//
// The box goes to the machine with the most room left, and the machine
// that has not said how big it is is not asked to carry more than the
// default.
func TestPickNode_TheIdleMachineTakesTheBox(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")

	// Two machines: the first one is carrying a box, the second one is
	// empty.
	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "busy-01", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "idle-01", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := backend.CreateBox(context.Background(), "web"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	fleet, ok, err := findFleetQ(context.Background(), store.db, "team")
	if err != nil || !ok {
		t.Fatal("the fleet is not there")
	}
	nodes, err := nodesOfFleetQ(context.Background(), store.db, fleet)
	if err != nil {
		t.Fatalf("nodesOfFleet failed: %v", err)
	}

	if len(nodes) != 2 {
		t.Fatalf("the fleet has %d machines, want 2", len(nodes))
	}
	// The empty machine comes first: the busy one is carrying a box.
	if nodes[0].Host != "idle-01" {
		t.Errorf("the first machine is %q, want the idle one (%q)", nodes[0].Host, "idle-01")
	}
}

// TestPlaceBox_AnotherMachineWhenTheFirstIsGone is the wake-up path.
//
// The machine that carried the box is gone, so the box goes to the
// fleet's least loaded machine.
func TestPlaceBox_AnotherMachineWhenTheFirstIsGone(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")

	// Two machines. The box is put on the first one.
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

	before, _ := store.BoxByID(box.ID)
	first := before.Node

	// The machine that carried the box goes away.
	if err := store.MarkNodeLost("team", "web-01"); err != nil {
		t.Fatalf("MarkNodeLost failed: %v", err)
	}

	// The box is put on a machine that is there.
	placed, node, _, err := store.PlaceBox(box.ID)
	if err != nil {
		t.Fatalf("PlaceBox failed: %v", err)
	}
	if node.Host != "web-02" {
		t.Errorf("the box went to %q, want the machine that is there (%q)", node.Host, "web-02")
	}
	if placed.Node != node.ID {
		t.Errorf("the box says it is on %q, want %q", placed.Node, node.ID)
	}
	if first == node.ID {
		t.Error("the box stayed on the machine that went away")
	}
}

// TestPlaceBox_TheBoxDoesNotFallAsleepWhenItMoves is the move itself.
//
// A box moves because somebody asked for it, and the machine it moved to
// is starting it right now. So it is not asleep: it is running, or the
// machine will say that it is in error. It is never `suspend` because it
// moved.
func TestPlaceBox_TheBoxDoesNotFallAsleepWhenItMoves(t *testing.T) {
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

	// The box is asleep — nobody has used it — and the machine that
	// carried it goes away.
	if err := store.ReportState("", box.ID, api.BoxStateSuspend, "the box fell asleep"); err != nil {
		t.Fatalf("ReportState failed: %v", err)
	}
	if err := store.MarkNodeLost("team", "web-01"); err != nil {
		t.Fatalf("MarkNodeLost failed: %v", err)
	}

	if _, _, _, err := store.PlaceBox(box.ID); err != nil {
		t.Fatalf("PlaceBox failed: %v", err)
	}

	if got := boxState(t, store, box.ID); got != api.BoxStateStarting {
		t.Errorf("the box is %q, want %q — a box that moved is being started", got, api.BoxStateStarting)
	}

	// And the history says where it went.
	events := store.BoxEvents(box.ID, 10)
	if len(events) == 0 {
		t.Fatal("the box has no events")
	}
	if events[0].Kind != api.EventMoved {
		t.Errorf("the newest event is %q, want %q", events[0].Kind, api.EventMoved)
	}
}

// TestPlaceBox_ItStaysWhenTheMachineStays is the other half.
//
// The machine that carried the box is still there: the box stays, because
// its files are on that machine.
func TestPlaceBox_ItStaysWhenTheMachineStays(t *testing.T) {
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

	current, _ := store.BoxByID(box.ID)
	before := current.Node

	_, node, _, err := store.PlaceBox(box.ID)
	if err != nil {
		t.Fatalf("PlaceBox failed: %v", err)
	}
	if node.ID != before {
		t.Errorf("the box moved to %q, want to stay on %q", node.ID, before)
	}
}

// TestReportState_TheStateIsRecorded is the machine telling the platform
// that a box went to sleep.
func TestReportState_TheStateIsRecorded(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	addMachine(t, backend, "team")

	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	if err := store.ReportState(box.Node, box.ID, api.BoxStateSuspend, "the box fell asleep"); err != nil {
		t.Fatalf("ReportState failed: %v", err)
	}

	view, _ := store.BoxByID(box.ID)
	state := view.State

	if state != api.BoxStateSuspend {
		t.Errorf("the box is %q, want %q", state, api.BoxStateSuspend)
	}
}

// TestCreateFleet_TheFleetCarriesTheBoxSettings is the fleet's own attributes.
func TestCreateFleet_TheFleetCarriesTheBoxSettings(t *testing.T) {
	_, backend := newFleetBackend(t, "tok_abc")

	fleet, err := backend.CreateFleet(context.Background(), "team", api.FleetSettings{
		IdleMinutes: 5,
		CPUs:        2,
		MemoryMiB:   1024,
	})
	if err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}

	if fleet.IdleMinutes != 5 {
		t.Errorf("the fleet sleeps after %d minutes, want 5", fleet.IdleMinutes)
	}
	if fleet.CPUs != 2 || fleet.MemoryMiB != 1024 {
		t.Errorf("the fleet's boxes are %d CPUs and %d MiB, want 2 and 1024", fleet.CPUs, fleet.MemoryMiB)
	}
}

// TestPlaceBox_StoppingBoxIsNotPlaced is the stop/wake race at the store.
//
// A box that is stopping is still finishing its final checkpoint and
// releasing its root block writer. Placing it again would race the old
// writer with a new mount, so the store refuses it until it is asleep.
func TestPlaceBox_StoppingBoxIsNotPlaced(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "web-01", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	if err := store.SetBoxState(box.ID, api.BoxStateStopping,
		"the box was put to sleep by hand"); err != nil {
		t.Fatalf("SetBoxState failed: %v", err)
	}

	_, _, _, err = store.PlaceBox(box.ID)
	if err == nil {
		t.Fatal("the stopping box was placed")
	}
	if fault, ok := api.AsFault(err); !ok || fault.Code != api.CodeBoxStopping {
		t.Fatalf("error = %v, want a box_stopping fault", err)
	}
	if got := boxState(t, store, box.ID); got != api.BoxStateStopping {
		t.Errorf("the box is %q, want %q", got, api.BoxStateStopping)
	}
}
