package store

import (
	"context"
	"fmt"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
)

// newFleet creates a fleet with the settings the test asks for.
func newFleet(t *testing.T, b *Backend, name string, settings api.FleetSettings) *api.Fleet {
	t.Helper()
	fleet, err := b.CreateFleet(context.Background(), name, settings)
	if err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	joinFleet(t, b, name)
	return fleet
}

// Gherkin scenario: 机器满了新箱子就等着 (features/machines.feature)
// TestCreateBox_ABoxWaitsWhenTheMachineIsFull is the line between "there is room" and
// "this machine is full".
//
// A machine of the default size takes four boxes of the default size, and
// a machine is full when its boxes ask for everything it has. The fifth
// box has nowhere to go: it waits for capacity, and it is not an error —
// the box exists, and the platform puts it on a machine when one has room.
func TestCreateBox_ABoxWaitsWhenTheMachineIsFull(t *testing.T) {
	_, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	addMachine(t, backend, "team")

	for i := 0; i < 4; i++ {
		box, err := backend.CreateBox(context.Background(), fmt.Sprintf("box-%d", i))
		if err != nil {
			t.Fatalf("CreateBox %d failed: %v", i, err)
		}
		if box.State != api.BoxStateRunning {
			t.Fatalf("box %d is %q, want %q — the machine had room", i, box.State, api.BoxStateRunning)
		}
		if box.Node == "" {
			t.Fatalf("box %d has no machine, want the machine with room", i)
		}
	}

	fifth, err := backend.CreateBox(context.Background(), "fifth")
	if err != nil {
		t.Fatalf("the fifth box could not be made: %v — a full machine is not an error", err)
	}
	if fifth.State != api.BoxStateWaitingCapacity {
		t.Errorf("the fifth box is %q, want %q", fifth.State, api.BoxStateWaitingCapacity)
	}
	if fifth.Node != "" {
		t.Errorf("the fifth box is on %q, want no machine at all", fifth.Node)
	}
}

// Gherkin scenario: 机群里没有机器沙箱就等着 (features/machines.feature)
// TestCreateBox_ABoxWaitsWhenTheFleetHasNoMachine is the same rule, one step
// further.
//
// The fleet has no machine at all — nobody has joined it. The box has
// nowhere to go, so it waits for one: that is not an error, the box
// exists all the same, and it is put on a machine as soon as one comes
// up.
func TestCreateBox_ABoxWaitsWhenTheFleetHasNoMachine(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")

	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("the box could not be made: %v — a fleet without a machine is not an error", err)
	}
	if box.State != api.BoxStateWaitingCapacity {
		t.Errorf("the box is %q, want %q — there is no machine to put it on",
			box.State, api.BoxStateWaitingCapacity)
	}
	if box.Node != "" {
		t.Errorf("the box is on %q, want no machine at all", box.Node)
	}
	// The box knows its fleet: it has a home, and the home is where it
	// waits.
	if box.Fleet == "" {
		t.Error("the box has no fleet")
	}

	// A machine joins the fleet: the box goes on it.
	addMachine(t, backend, "team")
	promoted, node, ok, err := store.PromoteWaitingBox(box.ID)
	if err != nil {
		t.Fatalf("PromoteWaitingBox failed: %v", err)
	}
	if !ok {
		t.Fatal("the box was not put on the machine that came up")
	}
	if promoted.Node != node.ID {
		t.Errorf("the box is on %q, want %q", promoted.Node, node.ID)
	}
	if promoted.State != api.BoxStateRunning {
		t.Errorf("the box is %q, want %q", promoted.State, api.BoxStateRunning)
	}
}

// Gherkin scenario: 超卖比让一台机器接更多箱子 (features/machines.feature)
// TestCreateBox_TheOversubscriptionRatioLetsAMachineTakeMore is the operator's line.
//
// A fleet may ask its machines for more than they have: a ratio of 2.0
// means a machine is only full at twice its size. The same machine that
// took four boxes takes eight.
func TestCreateBox_TheOversubscriptionRatioLetsAMachineTakeMore(t *testing.T) {
	_, backend := newFleetBackend(t, "tok_abc")
	newFleet(t, backend, "team", api.FleetSettings{OversubscriptionRatio: 2})
	addMachine(t, backend, "team")

	for i := 0; i < 8; i++ {
		box, err := backend.CreateBox(context.Background(), fmt.Sprintf("box-%d", i))
		if err != nil {
			t.Fatalf("CreateBox %d failed: %v", i, err)
		}
		if box.State != api.BoxStateRunning {
			t.Fatalf("box %d is %q, want %q — the ratio says the machine still has room", i, box.State, api.BoxStateRunning)
		}
	}

	ninth, err := backend.CreateBox(context.Background(), "ninth")
	if err != nil {
		t.Fatalf("the ninth box could not be made: %v", err)
	}
	if ninth.State != api.BoxStateWaitingCapacity {
		t.Errorf("the ninth box is %q, want %q — the machine is over twice its size", ninth.State, api.BoxStateWaitingCapacity)
	}
}

// TestPlaceBox_NoRoomMeansWaiting is the wake-up path with a full fleet.
//
// The box's machine is gone and every other machine is full. The box
// waits for capacity, and the caller is told at once instead of waiting
// for a machine that may never have room.
func TestPlaceBox_NoRoomMeansWaiting(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	addMachine(t, backend, "team")

	// Fill the machine.
	var first Box
	for i := 0; i < 4; i++ {
		box, err := backend.CreateBox(context.Background(), fmt.Sprintf("box-%d", i))
		if err != nil {
			t.Fatalf("CreateBox failed: %v", err)
		}
		if i == 0 {
			first = mustBox(t, store, box.ID)
		}
	}
	if err := store.MarkNodeLost("team", "web-01"); err != nil {
		t.Fatalf("MarkNodeLost failed: %v", err)
	}

	_, _, _, err := store.PlaceBox(first.ID)
	if err == nil {
		t.Fatal("the box was placed on a machine that is full")
	}
	fault, ok := api.AsFault(err)
	if !ok || fault.Code != api.CodeWaitingCapacity {
		t.Fatalf("error = %v, want a waiting_capacity fault", err)
	}
	if got := boxState(t, store, first.ID); got != api.BoxStateWaitingCapacity {
		t.Errorf("the box is %q, want %q", got, api.BoxStateWaitingCapacity)
	}
}

// TestPromoteWaitingBox_ItTakesThePlaceWhenThereIsRoom is the other half.
//
// A box that was waiting goes on a machine as soon as one has room, and
// it is on its way up: the box is running again, not asleep.
func TestPromoteWaitingBox_ItTakesThePlaceWhenThereIsRoom(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	addMachine(t, backend, "team")

	boxes := []*api.Box{}
	for i := 0; i < 5; i++ {
		box, err := backend.CreateBox(context.Background(), fmt.Sprintf("box-%d", i))
		if err != nil {
			t.Fatalf("CreateBox failed: %v", err)
		}
		boxes = append(boxes, box)
	}
	waiting := mustBox(t, store, boxes[4].ID)
	if waiting.State != api.BoxStateWaitingCapacity {
		t.Fatalf("the fifth box is %q, want %q", waiting.State, api.BoxStateWaitingCapacity)
	}

	// A machine makes room: one of the boxes is gone.
	if _, _, err := backend.DeleteBox(context.Background(), boxIDOf(t, backend, "box-0")); err != nil {
		t.Fatalf("DeleteBox failed: %v", err)
	}

	promoted, node, ok, err := store.PromoteWaitingBox(waiting.ID)
	if err != nil {
		t.Fatalf("PromoteWaitingBox failed: %v", err)
	}
	if !ok {
		t.Fatal("the box was not put on the machine that had room")
	}
	if node.Host != "web-01" {
		t.Errorf("the box went to %q, want %q", node.Host, "web-01")
	}
	if promoted.State != api.BoxStateRunning {
		t.Errorf("the box is %q, want %q — it is being started", promoted.State, api.BoxStateRunning)
	}
}

// TestReclaimNodeBoxes_TheBoxesComeBackWhenTheMachineIsGone is the dead-machine half.
//
// The machine is gone, so the boxes it was running are not running. They
// are put to sleep: their files are still there, and the next connection
// puts them on a machine again.
func TestReclaimNodeBoxes_TheBoxesComeBackWhenTheMachineIsGone(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	addMachine(t, backend, "team")

	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	// A box that is asleep already keeps its machine: the machine may
	// come back, and the box's files are there.
	asleep, err := backend.CreateBox(context.Background(), "asleep")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	if err := store.ReportState(asleep.Node, asleep.ID, api.BoxStateSuspend, "the box fell asleep"); err != nil {
		t.Fatalf("ReportState failed: %v", err)
	}

	taken, err := store.ReclaimNodeBoxes(box.Node)
	if err != nil {
		t.Fatalf("ReclaimNodeBoxes failed: %v", err)
	}
	if len(taken) != 1 || taken[0].ID != box.ID {
		t.Fatalf("the reclaim took %v, want only the running box %s", taken, box.ID)
	}

	reclaimed := mustBox(t, store, box.ID)
	if reclaimed.State != api.BoxStateSuspend {
		t.Errorf("the box is %q, want %q", reclaimed.State, api.BoxStateSuspend)
	}
	if reclaimed.Node != "" {
		t.Errorf("the box is still on %q, want no machine", reclaimed.Node)
	}

	kept := mustBox(t, store, asleep.ID)
	if kept.Node != asleep.Node {
		t.Errorf("the box that was asleep lost its machine: %q, want %q", kept.Node, asleep.Node)
	}
}

// TestReclaimBox_TheMachineSaysItHasNoSuchBox is the machine's own word.
//
// The machine reports what it has running. A box the platform believes is
// running and the machine does not have is a box that was lost — the
// machine restarted, or its container went with it.
func TestReclaimBox_TheMachineSaysItHasNoSuchBox(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	addMachine(t, backend, "team")

	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	if err := store.ReclaimBox(box.ID, "the machine does not have the box any more"); err != nil {
		t.Fatalf("ReclaimBox failed: %v", err)
	}

	got := mustBox(t, store, box.ID)
	if got.State != api.BoxStateSuspend || got.Node != "" {
		t.Errorf("the box is %q on %q, want %q on no machine", got.State, got.Node, api.BoxStateSuspend)
	}
	if events := store.BoxEvents(box.ID, 1); len(events) == 0 || events[0].Kind != api.BoxStateSuspend {
		t.Errorf("the history does not say the box was put to sleep: %v", events)
	}
}

// mustBox returns a box from the store, or fails the test.
func mustBox(t *testing.T, store *Store, id string) Box {
	t.Helper()

	store.mu.Lock()
	defer store.mu.Unlock()
	store.reloadLocked()

	for _, box := range store.data.Boxes {
		if box.ID == id {
			return box
		}
	}
	t.Fatalf("the box %s is not there", id)
	return Box{}
}
