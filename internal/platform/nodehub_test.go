package platform

import (
	"context"
	"database/sql"
	"fmt"
	"gitea.com/tnthub/tnt/internal/testdb"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/node"
	"gitea.com/tnthub/tnt/internal/sandbox"
	"gitea.com/tnthub/tnt/internal/sign"
	"gitea.com/tnthub/tnt/internal/store"
)

// startHub returns a platform and its state path, with one system project
// and one fleet.
func startHub(t *testing.T) (*Server, *httptest.Server, string) {
	t.Helper()

	statePath := testdb.DSN(t)
	db := store.NewStore(statePath)
	newTestProject(t, db, "tok_abc")
	backend := testBackend(t, db, "tok_abc")
	fleet, err := backend.CreateFleet(context.Background(), "team", api.FleetSettings{})
	if err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	// The account may put its own boxes on the machines of the fleet: it
	// is on the member list.
	if _, err := backend.AddMember(context.Background(), fleet.ID, ""); err != nil {
		t.Fatalf("AddMember failed: %v", err)
	}

	srv := NewLocalServer(statePath)
	srv.SetGatewayAddr("127.0.0.1:8443")
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts, statePath
}

// startMachine connects a node to the platform.
//
// shared says the machine keeps its fleet directory on a shared
// filesystem: a fleet may have more than one machine only when that is
// true of all of them.
//
// The machine runs the stand-in sandbox: the journey is about the
// protocol, and the podman sandbox needs a Linux machine.
func startMachine(t *testing.T, srv *Server, ts *httptest.Server, token, fleet, host string, shared bool, logf func(string, ...any)) (context.CancelFunc, *node.Client) {
	t.Helper()
	return startMachineWith(t, srv, ts, token, fleet, host, shared, logf, sandbox.NewStub())
}

// startMachineWith connects a node that runs the given sandbox.
func startMachineWith(t *testing.T, srv *Server, ts *httptest.Server, token, fleet, host string, shared bool, logf func(string, ...any), boxes sandbox.Sandbox) (context.CancelFunc, *node.Client) {
	t.Helper()

	url, err := node.ControlURL(ts.URL)
	if err != nil {
		t.Fatalf("the control URL: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	project := loadTestProject(t, srv.store.DSN(), token)
	client := &node.Client{
		URL:       url,
		Project:   project.id,
		Key:       &project.key,
		Publisher: node.NewPublisher(nil),
		Sandbox:   boxes,
		Fleet:     fleet,
		Host:      host,
		SharedFS:  shared,
		Logf:      logf,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		client.Run(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		client.Close()
		// The machine is waited for: it writes to the database, and
		// a test that ends while it is still writing leaves the
		// temporary directory dirty.
		<-done
		// And the platform is waited for too: it writes the machine's
		// state when the connection goes, and that write has to be
		// done before the temporary directory goes.
		waitOffline(t, srv, host)
	})
	return cancel, client
}

// waitOffline waits for the machine to be gone.
//
// The platform writes the machine's state when its connection goes, and
// it does that before it forgets the machine: so a machine that is not
// online any more has been written down already.
func waitOffline(t *testing.T, srv *Server, host string) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !srv.hub.HostOnline(host) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the machine %q is still online", host)
}

// waitNodeState waits for the machine's state to become want.
func waitNodeState(t *testing.T, statePath, fleet, host, want string) {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		last = nodeStateOf(t, statePath, fleet, host)
		if last == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the machine %q is %q, want %q", host, last, want)
}

// nodeStateOf reads one machine's state out of the database.
//
// The platform owns the database, and a test reads it the way an
// system project would.
func nodeStateOf(t *testing.T, statePath, fleet, host string) string {
	t.Helper()

	db := testdb.Open(t, statePath)
	defer db.Close()

	var state string
	err := db.QueryRow(
		`SELECT n.state FROM nodes n
		 JOIN fleets f ON f.id = n.fleet_id
		 WHERE f.name = ? AND n.host = ?`, fleet, host,
	).Scan(&state)
	if err != nil {
		return ""
	}
	return state
}

func TestNodeHub_ConnectedIsOnlineDisconnectedIsOffline(t *testing.T) {
	srv, ts, statePath := startHub(t)

	cancel, _ := startMachine(t, srv, ts, "tok_abc", "team", "web-01", false, nil)
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	// Cancelling is what a machine going away looks like: the connection
	// drops, and the platform marks the node lost.
	cancel()
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateLost)
}

func TestNodeHub_TheWelcomeFrameSaysWho(t *testing.T) {
	srv, ts, statePath := startHub(t)

	var (
		mu    sync.Mutex
		lines []string
	)
	startMachine(t, srv, ts, "tok_abc", "team", "web-01", false, func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	})

	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		said := len(lines) > 0
		mu.Unlock()
		if said {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(lines) == 0 {
		t.Fatal("the machine did not say it connected")
	}
	// The machine says more than one thing when it connects — the
	// fleet's rule among them — so the node id is looked for in all of
	// it.
	said := false
	for _, line := range lines {
		if strings.Contains(line, "node=nod_") {
			said = true
		}
	}
	if !said {
		t.Errorf("the machine did not learn its node id: %q", lines)
	}
}

// TestNodeHub_TheMachineSaysTheBoxWillNotBoot is the machine telling the platform that a
// box could not be started.
//
// The platform keeps the state and the reason: the box is in error, and
// its events say why.
func TestNodeHub_TheMachineSaysTheBoxWillNotBoot(t *testing.T) {
	srv, ts, statePath := startHub(t)
	_, client := startMachine(t, srv, ts, "tok_abc", "team", "web-01", false, nil)
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	backend := testBackend(t, store.NewStore(statePath), "tok_abc")
	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	reason := "the box cannot boot: this init gives up"
	client.ReportState(box.ID, api.BoxStateError, reason)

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
	// The file keeps the events in the order they happened, so the
	// newest is the last one.
	newest := got.Events[len(got.Events)-1]
	if newest.Kind != api.BoxStateError || newest.Message != reason {
		t.Errorf("the newest event is %+v, want the error and the reason", newest)
	}
}

// boxRecord is what the test reads about one box.
type boxRecord struct {
	State  string      `json:"state"`
	Events []api.Event `json:"events"`
}

// boxRecordOf reads one box out of the database.
// boxRecordOf reads one sandbox out of the database: its state and what
// happened to it.
func boxRecordOf(t *testing.T, statePath, boxID string) boxRecord {
	t.Helper()

	db := testdb.Open(t, statePath)
	defer db.Close()

	record := boxRecord{}
	err := db.QueryRow(`SELECT state FROM boxes WHERE id = ?`, boxID).Scan(&record.State)
	if err == sql.ErrNoRows {
		return record
	}
	if err != nil {
		t.Fatalf("read the sandbox: %v", err)
	}

	rows, err := db.Query(
		`SELECT created_at, kind, message FROM box_events WHERE box_id = ? ORDER BY created_at`, boxID)
	if err != nil {
		t.Fatalf("read the events: %v", err)
	}
	defer rows.Close()

	for rows.Next() {
		var e api.Event
		if err := rows.Scan(&e.At, &e.Kind, &e.Message); err != nil {
			t.Fatalf("read the events: %v", err)
		}
		record.Events = append(record.Events, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events: %v", err)
	}
	return record
}

func TestNodeHub_AnOrdinaryAccountCannotConnect(t *testing.T) {
	_, ts, statePath := startHub(t)

	// A second account: valid token, not an system project.
	newTestProject(t, store.NewStore(statePath), "tok_other")

	req, err := http.NewRequest(http.MethodGet, ts.URL+node.ControlPath, nil)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	p := loadTestProject(t, statePath, "tok_other")
	sig, err := sign.Sign(p.key, p.id, http.MethodGet, node.ControlPath, nil)
	if err != nil {
		t.Fatalf("sign the handshake: %v", err)
	}
	req.Header.Set("Authorization", sig.Header())

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("the request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
}

func TestNodeHub_NoTokenCannotConnect(t *testing.T) {
	_, ts, _ := startHub(t)

	// The handshake is an HTTP request, so the refusal is an HTTP answer:
	// no token is 401, and there is no upgrade.
	resp, err := http.Get(ts.URL + node.ControlPath)
	if err != nil {
		t.Fatalf("the request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", resp.StatusCode)
	}
}

// TestNodeHub_DuplicatePublishAnswersDoNotBlock is the publish reply race.
//
// A public publish can be assigned by a wake and registered again when
// the box comes up, so the machine sends more than one published frame
// for the same id. The first answer wakes every caller waiting for it,
// and a later duplicate must be ignored instead of blocking the machine's
// read loop.
func TestNodeHub_DuplicatePublishAnswersDoNotBlock(t *testing.T) {
	h := &NodeHub{waiting: map[string][]chan error{}}

	first := h.waitForPublish("pub_1")
	second := h.waitForPublish("pub_1")
	h.answerPublish("pub_1", nil)
	for i, ch := range []chan error{first, second} {
		select {
		case err := <-ch:
			if err != nil {
				t.Fatalf("waiter %d got %v, want nil", i, err)
			}
		default:
			t.Fatalf("waiter %d was not answered", i)
		}
	}

	done := make(chan struct{})
	go func() {
		h.answerPublish("pub_1", nil)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a duplicate publish answer blocked the read loop")
	}
}

// TestNodeHub_AWaiterThatGivesUpIsRemoved checks that a timed-out caller
// does not keep waiting for a later answer and does not take another
// caller's waiter with it.
func TestNodeHub_AWaiterThatGivesUpIsRemoved(t *testing.T) {
	h := &NodeHub{waiting: map[string][]chan error{}}
	gone := h.waitForPublish("pub_1")
	still := h.waitForPublish("pub_1")
	h.stopWaitingForPublish("pub_1", gone)
	h.answerPublish("pub_1", nil)

	select {
	case <-still:
	default:
		t.Fatal("the remaining waiter was not answered")
	}
	select {
	case <-gone:
		t.Fatal("the waiter that gave up was answered")
	default:
	}
	h.mu.Lock()
	left := len(h.waiting)
	h.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d publish waiters left, want 0", left)
	}
}
