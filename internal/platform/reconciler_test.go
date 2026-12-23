package platform

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/node"
	"gitea.com/tnthub/tnt/internal/store"
)

// send writes one frame on a hand-driven machine.
// closeMachine closes a hand-driven machine and waits for the platform to
// notice, so the database is not written while the test's temporary
// directory is being removed.
func closeMachine(t *testing.T, m *rawMachine, statePath, fleet, host string) {
	t.Helper()
	m.conn.Close()
	waitNodeState(t, statePath, fleet, host, store.NodeStateLost)
}

func (m *rawMachine) send(t *testing.T, msg node.Message) {
	t.Helper()

	raw, err := node.Encode(msg)
	if err != nil {
		t.Fatalf("encode the frame: %v", err)
	}
	if err := m.conn.WriteMessage(websocket.TextMessage, raw); err != nil {
		t.Fatalf("send the frame: %v", err)
	}
}

// waitBoxStateIn waits for a box to be in a state, through the store.
func waitBoxStateIn(t *testing.T, st *store.Store, boxID, want string) store.Box {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	var last store.Box
	for time.Now().Before(deadline) {
		box, ok := st.BoxByID(boxID)
		if ok {
			last = box
			if box.State == want {
				return box
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the box is %q, want %q", last.State, want)
	return store.Box{}
}

// TestNodeHub_TheMachinesOwnListIsTheTruth is the point of the running frame.
//
// The platform believes a box is running on a machine. The machine says
// what it has, and the box is not on the list — it restarted, and the
// container went with it. The platform takes its own picture back: the
// box is asleep, and it has no machine.
func TestNodeHub_TheMachinesOwnListIsTheTruth(t *testing.T) {
	srv, ts, statePath := startHub(t)

	m := connectRaw(t, ts, statePath, "tok_abc", "team", "web-01", true)
	defer closeMachine(t, m, statePath, "team", "web-01")

	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	backend := storeBackend(t, statePath, "tok_abc")
	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	if box.State != api.BoxStateStarting || box.Node == "" {
		t.Fatalf("the box is %q on %q, want starting on the machine", box.State, box.Node)
	}
	// The platform told the machine to start it; the machine has not
	// answered yet. A report that does not mention it is not yet the
	// truth about it.
	m.send(t, node.Message{Type: node.TypeState, BoxID: box.ID, State: api.BoxStateRunning, Message: "the box came up"})

	// The machine says it has nothing running.
	m.send(t, node.Message{Type: node.TypeRunning, Boxes: []string{}})

	got := waitBoxStateIn(t, srv.store, box.ID, api.BoxStateSuspend)
	if got.Node != "" {
		t.Errorf("the box is still on %q, want no machine", got.Node)
	}
	events := srv.store.BoxEvents(box.ID, 1)
	if len(events) == 0 || events[0].Kind != api.BoxStateSuspend {
		t.Errorf("the history does not say the box was taken back: %v", events)
	}
}

// TestNodeHub_TheMachineIsToldToLetGoOfExtraBoxes is the other direction.
//
// The machine says it is running a box the platform does not have on it.
// The box moved, or the machine lost track of it: two machines must not
// write to one box's files, so the machine is told to let it go.
func TestNodeHub_TheMachineIsToldToLetGoOfExtraBoxes(t *testing.T) {
	_, ts, statePath := startHub(t)

	m := connectRaw(t, ts, statePath, "tok_abc", "team", "web-01", true)
	defer closeMachine(t, m, statePath, "team", "web-01")

	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	m.send(t, node.Message{Type: node.TypeRunning, Boxes: []string{"box_ghost"}})

	msg := m.next(t)
	if msg.Type != node.TypeSleep {
		t.Fatalf("the machine was told %q, want a sleep", msg.Type)
	}
	if msg.BoxID != "box_ghost" {
		t.Errorf("the machine was told to let %q go, want box_ghost", msg.BoxID)
	}
}

// TestReconciler_ABoxIsTakenBackAfterNinetySeconds is the grace.
//
// A machine that is restarting comes back, and its boxes should not have
// moved. When the machine has been gone long enough, the boxes it was
// running are put to sleep: they are not running, and their files are
// still there.
func TestReconciler_ABoxIsTakenBackAfterNinetySeconds(t *testing.T) {
	srv, ts, statePath := startHub(t)

	cancel, _ := startMachine(t, srv, ts, "tok_abc", "team", "web-01", true, nil)
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	backend := storeBackend(t, statePath, "tok_abc")
	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	// The machine goes away.
	cancel()
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateLost)

	// Within the grace, the box stays where it is: the machine may be
	// coming back.
	srv.reconciler.now = func() time.Time { return time.Now().Add(60 * time.Second) }
	srv.reconciler.Sweep()
	if got, _ := srv.store.BoxByID(box.ID); got.State != api.BoxStateStarting {
		t.Fatalf("the box is %q during the grace, want %q", got.State, api.BoxStateStarting)
	}

	// Past the grace, the machine is not coming back.
	srv.reconciler.now = func() time.Time { return time.Now().Add(100 * time.Second) }
	srv.reconciler.Sweep()

	got, ok := srv.store.BoxByID(box.ID)
	if !ok {
		t.Fatal("the box is gone")
	}
	if got.State != api.BoxStateSuspend {
		t.Errorf("the box is %q, want %q", got.State, api.BoxStateSuspend)
	}
	if got.Node != "" {
		t.Errorf("the box is still on %q, want no machine", got.Node)
	}
}

// TestReconciler_ABoxTakesThePlaceWhenThereIsRoom is the other half.
//
// A box waits for capacity instead of making the client wait. The
// reconciler puts it on a machine as soon as one has room, and the
// machine is told to boot it.
func TestReconciler_ABoxTakesThePlaceWhenThereIsRoom(t *testing.T) {
	srv, ts, statePath := startHub(t)

	startMachine(t, srv, ts, "tok_abc", "team", "web-01", true, nil)
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	backend := storeBackend(t, statePath, "tok_abc")
	boxes := []*api.Box{}
	for i := 0; i < 5; i++ {
		box, err := backend.CreateBox(context.Background(), fmt.Sprintf("box-%d", i))
		if err != nil {
			t.Fatalf("CreateBox failed: %v", err)
		}
		boxes = append(boxes, box)
	}
	waiting, _ := srv.store.BoxByID(boxes[4].ID)
	if waiting.State != api.BoxStateWaitingCapacity {
		t.Fatalf("the fifth box is %q, want %q", waiting.State, api.BoxStateWaitingCapacity)
	}

	// A box is deleted: the machine has room.
	if _, _, err := backend.DeleteBox(context.Background(), boxes[0].ID); err != nil {
		t.Fatalf("DeleteBox failed: %v", err)
	}

	srv.reconciler.Sweep()

	placed, _ := srv.store.BoxByID(waiting.ID)
	if placed.State != api.BoxStateStarting {
		t.Errorf("the box is %q, want %q — it is being started on the machine", placed.State, api.BoxStateStarting)
	}
	if placed.Node == "" {
		t.Error("the box has no machine, want the machine that had room")
	}
}
