package store

import (
	"context"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
)

// Gherkin scenario: 新建的沙箱会记下它起来了 (features/node.feature)
// TestCreateBox_TheNewBoxIsRunning is the box that was just made.
//
// A box is a machine that has to be booted: it is not asleep, and the
// platform tells a machine to boot it right away.
func TestCreateBox_TheNewBoxIsRunning(t *testing.T) {
	_, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	addMachine(t, backend, "team")

	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	if box.State != api.BoxStateRunning {
		t.Errorf("the box is %q, want %q", box.State, api.BoxStateRunning)
	}
}

// TestReportState_TheMachineDecidesTheState is the machine telling the
// platform where its box is.
func TestReportState_TheMachineDecidesTheState(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	addMachine(t, backend, "team")

	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	// The box came up.
	if err := store.ReportState(box.Node, box.ID, api.BoxStateRunning, "the box came up"); err != nil {
		t.Fatalf("ReportState failed: %v", err)
	}
	if got := boxState(t, store, box.ID); got != api.BoxStateRunning {
		t.Errorf("the box is %q, want %q", got, api.BoxStateRunning)
	}

	// And it fell asleep again.
	if err := store.ReportState(box.Node, box.ID, api.BoxStateSuspend, "the box fell asleep"); err != nil {
		t.Fatalf("ReportState failed: %v", err)
	}
	if got := boxState(t, store, box.ID); got != api.BoxStateSuspend {
		t.Errorf("the box is %q, want %q", got, api.BoxStateSuspend)
	}
}

// TestReportState_SaysWhyTheBoxDidNotComeUp is the error state.
//
// The box is asleep like any other, but the reason is kept: a person
// looking at the box has to be able to see why it is not running.
func TestReportState_SaysWhyTheBoxDidNotComeUp(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	addMachine(t, backend, "team")

	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	reason := "the box cannot boot: this init gives up"
	if err := store.ReportState(box.Node, box.ID, api.BoxStateError, reason); err != nil {
		t.Fatalf("ReportState failed: %v", err)
	}

	if got := boxState(t, store, box.ID); got != api.BoxStateError {
		t.Errorf("the box is %q, want %q", got, api.BoxStateError)
	}

	events := store.BoxEvents(box.ID, 10)
	if len(events) == 0 {
		t.Fatal("the box has no events")
	}
	last := events[0]
	if last.Kind != api.BoxStateError {
		t.Errorf("the newest event is %q, want %q", last.Kind, api.BoxStateError)
	}
	if last.Message != reason {
		t.Errorf("the event says %q, want %q", last.Message, reason)
	}
}

// TestReportState_AnUnknownStateIsNotTaken is the platform not writing down what
// it does not understand.
func TestReportState_AnUnknownStateIsNotTaken(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	addMachine(t, backend, "team")

	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	if err := store.ReportState(box.Node, box.ID, "banana", ""); err == nil {
		t.Fatal("the platform took a state that is not a state of a box")
	}
	if got := boxState(t, store, box.ID); got != api.BoxStateRunning {
		t.Errorf("the box is %q, want %q", got, api.BoxStateRunning)
	}
}

// TestReportState_NotSomeoneElsesBox is the box that has moved.
//
// The machine that carried the box says it is running, but the box runs
// on another machine now: what it says is about the past.
func TestReportState_NotSomeoneElsesBox(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	addMachine(t, backend, "team")

	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	if err := store.ReportState("nod_somewhere_else", box.ID, api.BoxStateSuspend, "the box fell asleep"); err != nil {
		t.Fatalf("ReportState failed: %v", err)
	}

	if got := boxState(t, store, box.ID); got != api.BoxStateRunning {
		t.Errorf("the box is %q, want %q — a machine that does not carry the box does not get to say", got, api.BoxStateRunning)
	}
}

// TestBoxEvents_NewestFirst is the history a person reads.
//
// What just happened is what a person is asking about, so the newest
// event comes first.
func TestBoxEvents_NewestFirst(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	addMachine(t, backend, "team")

	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	if err := store.ReportState(box.Node, box.ID, api.BoxStateRunning, "the box came up"); err != nil {
		t.Fatalf("ReportState failed: %v", err)
	}
	if err := store.ReportState(box.Node, box.ID, api.BoxStateSuspend, "the box fell asleep"); err != nil {
		t.Fatalf("ReportState failed: %v", err)
	}

	events := store.BoxEvents(box.ID, 10)
	if len(events) != 3 {
		t.Fatalf("the box has %d events, want 3", len(events))
	}
	want := []string{api.BoxStateSuspend, api.BoxStateRunning, api.EventCreated}
	for i, kind := range want {
		if events[i].Kind != kind {
			t.Errorf("event %d is %q, want %q", i, events[i].Kind, kind)
		}
	}
	if events[0].At == "" {
		t.Error("the event has no time")
	}
}

// TestBoxEvents_OnlyTheNewestAreKept is the table not growing without
// end.
func TestBoxEvents_OnlyTheNewestAreKept(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	addMachine(t, backend, "team")

	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	// The box goes up and down a few times more than the box keeps.
	for i := 0; i < maxBoxEvents+5; i++ {
		state := api.BoxStateRunning
		if i%2 == 0 {
			state = api.BoxStateSuspend
		}
		if err := store.ReportState(box.Node, box.ID, state, ""); err != nil {
			t.Fatalf("ReportState failed: %v", err)
		}
	}

	if got := len(store.BoxEvents(box.ID, 0)); got != maxBoxEvents {
		t.Errorf("the box keeps %d events, want %d", got, maxBoxEvents)
	}
}

// TestRecordEvent_ALineThePlatformWrote is the platform saying that a client
// could not be served at all.
//
// The machine did not come, so the box was never even tried: it stays
// asleep. The attempt is written down anyway, because a client that got
// nothing should find out why.
func TestRecordEvent_ALineThePlatformWrote(t *testing.T) {
	store, backend := newFleetBackend(t, "tok_abc")
	usableFleet(t, backend, "team")
	addMachine(t, backend, "team")

	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	message := "the box could not be woken: the machine carrying this box did not connect in time"
	if err := store.RecordEvent(box.ID, api.BoxStateError, message); err != nil {
		t.Fatalf("RecordEvent failed: %v", err)
	}

	// The state is the machine's to say: the box was made running and
	// nothing has said otherwise.
	if got := boxState(t, store, box.ID); got != api.BoxStateRunning {
		t.Errorf("the box is %q, want %q", got, api.BoxStateRunning)
	}

	events := store.BoxEvents(box.ID, 10)
	if len(events) != 2 {
		t.Fatalf("the box has %d events, want 2", len(events))
	}
	if events[0].Message != message {
		t.Errorf("the newest event says %q, want %q", events[0].Message, message)
	}

	// The same thing again is not news.
	if err := store.RecordEvent(box.ID, api.BoxStateError, message); err != nil {
		t.Fatalf("RecordEvent failed: %v", err)
	}
	if got := len(store.BoxEvents(box.ID, 10)); got != 2 {
		t.Errorf("the box has %d events, want 2 — the same words are not news", got)
	}
}

// boxState reads one box's state out of the store.
func boxState(t *testing.T, store *Store, boxID string) string {
	t.Helper()

	store.mu.Lock()
	defer store.mu.Unlock()
	store.reloadLocked()

	for _, box := range store.data.Boxes {
		if box.ID == boxID {
			return box.State
		}
	}
	return ""
}
