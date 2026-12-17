package platform

import (
	"net/http"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/store"
)

// TestListBoxEvents_NewestFirst is the box's history as a person reads it.
//
// What just happened is what a person is asking about, so the newest
// event comes first.
func TestListBoxEvents_NewestFirst(t *testing.T) {
	s, db := newTestServer(t)
	token := newProject(t, s)
	newFleet(t, s, token, "team")

	code, out := do(t, s, http.MethodPost, "/api/v1/boxes", token, `{"name":"web","from":"rootfs"}`)
	if code != http.StatusCreated {
		t.Fatalf("create box: status = %d, want 201\nbody: %v", code, out)
	}
	box, _ := out["id"].(string)

	// The machine says the box came up, and then that it fell asleep.
	node := nodeOfBox(t, db, box)
	if err := db.ReportState(node, box, api.BoxStateRunning, "the box came up"); err != nil {
		t.Fatalf("ReportState failed: %v", err)
	}
	if err := db.ReportState(node, box, api.BoxStateSuspend, "the box fell asleep"); err != nil {
		t.Fatalf("ReportState failed: %v", err)
	}

	code, out = do(t, s, http.MethodGet, "/api/v1/boxes/"+box+"/events", token, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200\nbody: %v", code, out)
	}

	events, _ := out["events"].([]any)
	if len(events) != 4 {
		t.Fatalf("the box has %d events, want 4: %v", len(events), out)
	}
	// The machine was not there when the box was made, so the platform
	// wrote a line of its own about it.
	want := []string{api.BoxStateSuspend, api.BoxStateRunning, api.BoxStateError, api.EventCreated}
	for i, kind := range want {
		event, _ := events[i].(map[string]any)
		if event["kind"] != kind {
			t.Errorf("event %d is %v, want %q", i, event["kind"], kind)
		}
		if event["at"] == "" {
			t.Errorf("event %d has no time: %v", i, event)
		}
	}
}

// TestListBoxEvents_NotSomeoneElsesBox is the events being the owner's.
func TestListBoxEvents_NotSomeoneElsesBox(t *testing.T) {
	s, _ := newTestServer(t)
	token := newProject(t, s)
	newFleet(t, s, token, "team")

	code, out := do(t, s, http.MethodPost, "/api/v1/boxes", token, `{"name":"web","from":"rootfs"}`)
	if code != http.StatusCreated {
		t.Fatalf("create box: status = %d, want 201", code)
	}
	box, _ := out["id"].(string)

	// Another account asks about it.
	other := newProject(t, s)
	code, _ = do(t, s, http.MethodGet, "/api/v1/boxes/"+box+"/events", other, "")
	if code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", code)
	}
}

// TestListBoxEvents_TakesTheCountAskedFor is the limit.
func TestListBoxEvents_TakesTheCountAskedFor(t *testing.T) {
	s, db := newTestServer(t)
	token := newProject(t, s)
	newFleet(t, s, token, "team")

	code, out := do(t, s, http.MethodPost, "/api/v1/boxes", token, `{"name":"web","from":"rootfs"}`)
	if code != http.StatusCreated {
		t.Fatalf("create box: status = %d, want 201", code)
	}
	box, _ := out["id"].(string)

	node := nodeOfBox(t, db, box)
	if err := db.ReportState(node, box, api.BoxStateRunning, "the box came up"); err != nil {
		t.Fatalf("ReportState failed: %v", err)
	}

	code, out = do(t, s, http.MethodGet, "/api/v1/boxes/"+box+"/events?limit=1", token, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200\nbody: %v", code, out)
	}
	events, _ := out["events"].([]any)
	if len(events) != 1 {
		t.Fatalf("the platform answered with %d events, want 1: %v", len(events), out)
	}
	event, _ := events[0].(map[string]any)
	if event["kind"] != api.BoxStateRunning {
		t.Errorf("the event is %v, want the newest one", event["kind"])
	}
}

// TestListBoxEvents_DoesNotGuess is a limit that is not a number.
func TestListBoxEvents_DoesNotGuess(t *testing.T) {
	s, _ := newTestServer(t)
	token := newProject(t, s)
	newFleet(t, s, token, "team")

	code, out := do(t, s, http.MethodPost, "/api/v1/boxes", token, `{"name":"web","from":"rootfs"}`)
	if code != http.StatusCreated {
		t.Fatalf("create box: status = %d, want 201", code)
	}
	box, _ := out["id"].(string)

	code, _ = do(t, s, http.MethodGet, "/api/v1/boxes/"+box+"/events?limit=lots", token, "")
	if code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", code)
	}
}

// nodeOfBox returns the machine that carries a box.
func nodeOfBox(t *testing.T, db *store.Store, boxID string) string {
	t.Helper()

	boxes := db.AllBoxes()
	for _, box := range boxes {
		if box.ID == boxID {
			return box.Node
		}
	}
	return ""
}
