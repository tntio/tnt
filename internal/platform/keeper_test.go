package platform

import (
	"context"
	"gitea.com/tnthub/tnt/internal/testdb"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/store"
)

// startKeeperHub runs a platform whose fleet puts its boxes to sleep after
// a minute.
//
// It is startHub with one difference: the fleet has an idle rule, because
// a fleet without one has boxes that never sleep.
func startKeeperHub(t *testing.T) (*Server, *httptest.Server, string) {
	t.Helper()

	statePath := testdb.DSN(t)
	db := store.NewStore(statePath)
	newTestProject(t, db, "tok_abc")
	backend := testBackend(t, db, "tok_abc")
	fleet, err := backend.CreateFleet(context.Background(), "team", api.FleetSettings{IdleMinutes: 1})
	if err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	if _, err := backend.AddMember(context.Background(), fleet.ID, ""); err != nil {
		t.Fatalf("AddMember failed: %v", err)
	}

	srv := NewLocalServer(statePath)
	srv.SetGatewayAddr("127.0.0.1:8443")
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts, statePath
}

// TestBoxKeeper_ABoxThatWasIdleTooLongFallsAsleep is the keeper's rule.
//
// Nobody is connected to the box, and nothing has happened to it for
// longer than the fleet allows: the platform tells the machine to put it
// to sleep.
func TestBoxKeeper_ABoxThatWasIdleTooLongFallsAsleep(t *testing.T) {
	srv, ts, statePath := startKeeperHub(t)
	stand := &countingSandbox{}
	startMachineWith(t, srv, ts, "tok_abc", "team", "web-01", false, nil, stand)
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	box := createRunningBox(t, srv, statePath)

	// The clock moves on: the box came up two minutes ago, and the fleet
	// allows a minute.
	srv.keeper.now = func() time.Time { return time.Now().Add(2 * time.Minute) }

	// The keeper looks at the boxes.
	srv.keeper.Sweep()

	// The machine was told to put it to sleep.
	deadline := time.Now().Add(3 * time.Second)
	var stopped []string
	for time.Now().Before(deadline) {
		stopped = stand.stoppedBoxes()
		if len(stopped) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(stopped) != 1 || stopped[0] != box {
		t.Errorf("the machine was told to stop %v, want %q", stopped, box)
	}

	// And the machine said what happened, so the platform wrote it down.
	waitBoxState(t, statePath, box, api.BoxStateSuspend)
}

// TestBoxKeeper_ABoxWithACallerStaysAwake is the other half.
//
// A box somebody is connected to is not idle, whatever its history says.
func TestBoxKeeper_ABoxWithACallerStaysAwake(t *testing.T) {
	srv, ts, statePath := startKeeperHub(t)
	stand := &countingSandbox{}
	startMachineWith(t, srv, ts, "tok_abc", "team", "web-01", false, nil, stand)
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	box := createRunningBox(t, srv, statePath)

	// Somebody is in the box.
	if err := store.NewStore(statePath).OpenConnection(store.Connection{
		ID:      "con_1",
		Box:     box,
		Gateway: "gw_test",
	}); err != nil {
		t.Fatalf("OpenConnection failed: %v", err)
	}

	// And the box came up two minutes ago.
	srv.keeper.now = func() time.Time { return time.Now().Add(2 * time.Minute) }

	srv.keeper.Sweep()

	if stopped := stand.stoppedBoxes(); len(stopped) != 0 {
		t.Errorf("the machine was told to stop %v, want nothing — somebody is in the box", stopped)
	}
}

// TestBoxKeeper_ABoxThatWasJustBusyStaysAwake is the clock.
//
// The clock runs from the last thing that happened to the box: a box that
// came up a moment ago has not been idle for a minute.
func TestBoxKeeper_ABoxThatWasJustBusyStaysAwake(t *testing.T) {
	srv, ts, statePath := startKeeperHub(t)
	stand := &countingSandbox{}
	startMachineWith(t, srv, ts, "tok_abc", "team", "web-01", false, nil, stand)
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	createRunningBox(t, srv, statePath)

	// The box came up just now, and nothing has happened to it since.
	srv.keeper.Sweep()

	if stopped := stand.stoppedBoxes(); len(stopped) != 0 {
		t.Errorf("the machine was told to stop %v, want nothing — the box just came up", stopped)
	}
}

// TestBoxKeeper_TheFleetDecides is the fleet's answer.
//
// A fleet that says nothing about idleness has boxes that never sleep.
func TestBoxKeeper_TheFleetDecides(t *testing.T) {
	srv, ts, statePath := startHub(t)
	stand := &countingSandbox{}
	startMachineWith(t, srv, ts, "tok_abc", "team", "web-01", false, nil, stand)
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	createRunningBox(t, srv, statePath)

	srv.keeper.now = func() time.Time { return time.Now().Add(24 * time.Hour) }
	srv.keeper.Sweep()

	if stopped := stand.stoppedBoxes(); len(stopped) != 0 {
		t.Errorf("the machine was told to stop %v, want nothing — this fleet never sleeps", stopped)
	}
}

// TestPublish_AskingForTheBoxIsRecorded is the clock, for a client on its way.
//
// A box somebody just asked for is a box that is about to be used: it must
// not be put to sleep while the client is on its way, and the history says
// so.
func TestPublish_AskingForTheBoxIsRecorded(t *testing.T) {
	srv, ts, statePath := startHub(t)
	stand := &countingSandbox{}
	startMachineWith(t, srv, ts, "tok_abc", "team", "web-01", false, nil, stand)
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	backend := storeBackend(t, statePath, "tok_abc")
	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	// A client asks for a way in. The publish may fail — there is no
	// gateway here — but the client asked, and that is written down.
	postPublish(t, ts, statePath, "tok_abc", "web", 22)

	deadline := time.Now().Add(3 * time.Second)
	var asked *api.Event
	for time.Now().Before(deadline) {
		events := boxRecordOf(t, statePath, box.ID).Events
		for i := range events {
			if events[i].Kind == api.EventAsked {
				asked = &events[i]
			}
		}
		if asked != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if asked == nil {
		t.Fatalf("the box has no %q event: %+v", api.EventAsked, boxRecordOf(t, statePath, box.ID).Events)
	}
	if asked.Message != "a client asked for the box" {
		t.Errorf("the event says %q, want the client asking for the box", asked.Message)
	}
}

// createRunningBox makes a box and waits for the machine to say it is up.
func createRunningBox(t *testing.T, srv *Server, statePath string) string {
	t.Helper()

	code, out := do(t, srv, http.MethodPost, "/api/v1/boxes", "tok_abc", `{"name":"web","from":"rootfs"}`)
	if code != http.StatusCreated {
		t.Fatalf("create box: status = %d, want 201\nbody: %v", code, out)
	}
	box, _ := out["id"].(string)
	if box == "" {
		t.Fatalf("the box has no id: %v", out)
	}

	// The machine says the box came up: that is the event the clock runs
	// from.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, event := range boxRecordOf(t, statePath, box).Events {
			if event.Kind == api.BoxStateRunning && event.Message == "the box came up" {
				return box
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the box %s never came up", box)
	return box
}

// waitBoxState waits until the box is in the state the test wants.
func waitBoxState(t *testing.T, statePath, boxID, want string) {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		last = boxRecordOf(t, statePath, boxID).State
		if last == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the box %s is %q, want %q", boxID, last, want)
}
