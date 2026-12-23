package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"gitea.com/tnthub/tnt/internal/testdb"
	"io"
	"net"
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

// storeBackend returns a backend on the database.
func storeBackend(t *testing.T, statePath, project string) *store.Backend {
	t.Helper()
	return store.NewBackend(store.NewStore(statePath), loadTestProject(t, statePath, project).id)
}

// postPublish asks the platform for a way into a box, the way a client
// does.
//
// It answers with the status and the body: the platform's own words are
// what the test reads.
func postPublish(t *testing.T, ts *httptest.Server, statePath, project, box string, port int) (int, string) {
	t.Helper()

	body, err := json.Marshal(map[string]int{"port": port})
	if err != nil {
		t.Fatalf("encode the request: %v", err)
	}

	// The box is named by its id: the platform's API takes ids.
	p := loadTestProject(t, statePath, project)
	carried, found := store.NewStore(statePath).BoxByProject(p.id, box)
	if !found {
		t.Fatalf("there is no box named %q", box)
	}
	path := "/api/v1/boxes/" + carried.ID + "/publishes"
	req, err := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	sig, err := sign.Sign(p.key, p.id, http.MethodPost, path, body)
	if err != nil {
		t.Fatalf("sign the request: %v", err)
	}
	req.Header.Set("Authorization", sig.Header())
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("the request failed: %v", err)
	}
	defer resp.Body.Close()

	raw := make([]byte, 4096)
	n, _ := resp.Body.Read(raw)
	return resp.StatusCode, string(raw[:n])
}

// TestPublish_TheBoxMovesWhenTheMachineIsGone is the wake-up path.
//
// The machine that carried the box is gone. A client asks for a way into
// the box, and the platform puts the box on the machine that is there.
//
// The publish itself cannot succeed here — there is no gateway for the
// machine to publish to — and that is fine: what the test watches is
// where the box went.
func TestPublish_TheBoxMovesWhenTheMachineIsGone(t *testing.T) {
	srv, ts, statePath := startHub(t)

	// Two machines in the fleet.
	gone, _ := startMachine(t, srv, ts, "tok_abc", "team", "gone-01", true, nil)
	startMachine(t, srv, ts, "tok_abc", "team", "here-01", true, nil)
	waitNodeState(t, statePath, "team", "gone-01", store.NodeStateReady)
	waitNodeState(t, statePath, "team", "here-01", store.NodeStateReady)

	backend := storeBackend(t, statePath, "tok_abc")
	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	// The machine that carried the box goes away.
	gone()
	waitNodeState(t, statePath, "team", "gone-01", store.NodeStateLost)

	// The client asks for a way in.
	_, body := postPublish(t, ts, statePath, "tok_abc", "web", 80)
	if strings.Contains(body, "did not connect") {
		t.Fatalf("the platform did not find the machine that is there: %s", body)
	}

	// The box is on the machine that is there.
	placed, ok := srv.store.BoxByID(box.ID)
	if !ok {
		t.Fatal("the box is not there")
	}
	machine, ok := srv.store.NodeByID(placed.Node)
	if !ok {
		t.Fatal("the box has no machine")
	}
	if machine.Host != "here-01" {
		t.Errorf("the box is on %q, want the machine that is there (%q)", machine.Host, "here-01")
	}
}

// Gherkin scenario: 机群里没有机器沙箱就等着 (features/machines.feature)
// TestPublish_NoMachineMeansWaitingAtOnce is the other half.
//
// The machine that carries the box is away. The platform does not make
// the client sit on a connection waiting for it: the box waits for
// capacity, the answer comes at once, and the box goes on a machine when
// there is one.
func TestPublish_NoMachineMeansWaitingAtOnce(t *testing.T) {
	srv, ts, statePath := startHub(t)

	// One machine, connected.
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

	// The client asks for a way in while the machine is away. The answer
	// is immediate: nobody waits with the platform.
	started := time.Now()
	code, body := postPublish(t, ts, statePath, "tok_abc", "web", 80)
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("the platform made the client wait %s", elapsed)
	}
	if code == http.StatusCreated {
		t.Fatalf("the publish was handed out while the box had no machine: %s", body)
	}
	if !strings.Contains(body, api.CodeWaitingCapacity) {
		t.Fatalf("the answer does not say the box is waiting for capacity: %s", body)
	}

	waiting, ok := srv.store.BoxByID(box.ID)
	if !ok {
		t.Fatal("the box is gone")
	}
	if waiting.State != api.BoxStateWaitingCapacity || waiting.Node != "" {
		t.Errorf("the box is %q on %q, want %q on no machine",
			waiting.State, waiting.Node, api.BoxStateWaitingCapacity)
	}

	// The machine comes back: the reconciler puts the box on it, and the
	// box is on its way up again.
	startMachine(t, srv, ts, "tok_abc", "team", "web-01", true, nil)
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	srv.reconciler.Sweep()

	placed, ok := srv.store.BoxByID(box.ID)
	if !ok {
		t.Fatal("the box is gone")
	}
	if placed.State != api.BoxStateStarting || placed.Node == "" {
		t.Errorf("the box is %q on %q, want %q on the machine that came back",
			placed.State, placed.Node, api.BoxStateStarting)
	}
}

// TestWelcome_TheFleetTellsTheMachineHowBigABoxIs is the fleet's answer.
//
// The machine is told how big the fleet's boxes are, so it can tell the
// runtime.
func TestWelcome_TheFleetTellsTheMachineHowBigABoxIs(t *testing.T) {
	statePath := testdb.DSN(t)
	db := store.NewStore(statePath)
	newTestProject(t, db, "tok_abc")
	backend := storeBackend(t, statePath, "tok_abc")
	fleet, err := backend.CreateFleet(context.Background(), "team", api.FleetSettings{
		IdleMinutes: 5,
		CPUs:        2,
		MemoryMiB:   1024,
	})
	if err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	if _, err := backend.AddMember(context.Background(), fleet.ID, ""); err != nil {
		t.Fatalf("AddMember failed: %v", err)
	}

	srv := NewLocalServer(statePath)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	url, err := node.ControlURL(ts.URL)
	if err != nil {
		t.Fatalf("the control URL: %v", err)
	}

	// The stand-in sandbox records what it was told.
	stand := &recordingSandbox{}

	project := loadTestProject(t, srv.store.DSN(), "tok_abc")
	client := &node.Client{
		URL:       url,
		Project:   project.id,
		Key:       &project.key,
		Publisher: node.NewPublisher(nil),
		Sandbox:   stand,
		Fleet:     "team",
		Host:      "web-01",
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		client.Run(ctx)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cpus, memory := stand.limits(); cpus == 2 && memory == 1024 {
			cancel()
			client.Close()
			<-done
			// The platform writes the machine's state when the
			// connection goes: the write has to be done before the
			// temporary directory goes.
			waitOffline(t, srv, "web-01")
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	client.Close()
	<-done
	waitOffline(t, srv, "web-01")

	cpus, memory := stand.limits()
	t.Fatalf("the machine was told %d CPUs and %d MiB, want 2 and 1024", cpus, memory)
}

// recordingSandbox is a stand-in that remembers what it was told.
type recordingSandbox struct {
	mu     sync.Mutex
	cpus   int
	memory int
}

func (s *recordingSandbox) limits() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cpus, s.memory
}

func (s *recordingSandbox) Ensure(context.Context, string, int) (string, error) {
	return "127.0.0.1:1", nil
}

// Dial opens a connection to a port of the box, from inside the box.
//
// The stand-in has nothing to connect to.
func (s *recordingSandbox) Dial(context.Context, string, string, int) (net.Conn, error) {
	return nil, fmt.Errorf("the box has no port")
}

func (s *recordingSandbox) Start(context.Context, string) error { return nil }

func (s *recordingSandbox) Refresh(string) {}

func (s *recordingSandbox) Remove(context.Context, string) error { return nil }

func (s *recordingSandbox) Stop(context.Context, string) error { return nil }

// Running says what the machine has running. This stand-in has no
// container, and the tests that use it do not put boxes on a machine.
func (s *recordingSandbox) Running(context.Context) ([]string, error) { return nil, nil }

// Networks says what networks the machine has. This stand-in has no
// network of its own.
func (s *recordingSandbox) Networks(context.Context) ([]string, error) { return nil, nil }

func (s *recordingSandbox) SetLimits(cpus, memoryMiB int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cpus = cpus
	s.memory = memoryMiB
}

// Exec pretends to run a command in a box.
//
// This stand-in has no container, and the tests that use it do not run
// anything in one.
func (s *recordingSandbox) Exec(context.Context, string, sandbox.ExecSpec, io.Reader, io.Writer, io.Writer) (int, error) {
	return 0, nil
}

// Program says where a program is in the box.
//
// This stand-in has no programs, and the tests that use it do not run
// any.
func (s *recordingSandbox) Program(context.Context, string, string) (string, error) {
	return "", sandbox.ErrNoProgram
}

// AgentSocket makes a socket the box can reach.
//
// This stand-in has no box to put a socket in.
func (s *recordingSandbox) AgentSocket(context.Context, string) (net.Listener, string, error) {
	return nil, "", fmt.Errorf("the stand-in has no socket to give")
}

// Socket makes a unix socket in the box.
//
// This stand-in has no box to put a socket in.
func (s *recordingSandbox) Socket(context.Context, string, string) (net.Listener, error) {
	return nil, fmt.Errorf("the stand-in has no socket to give")
}

// Network says what the machine and the box look like to each other.
//
// This stand-in has no network of its own: both are on the loopback.
func (s *recordingSandbox) Network(context.Context, string) (*sandbox.Network, error) {
	return &sandbox.Network{Box: "127.0.0.1", Host: "127.0.0.1"}, nil
}

// TestWake_AStoppingBoxIsNotWoken is the stop/wake race.
//
// A box that is stopping is finishing its final checkpoint and releasing
// its root block writer. A public connection that arrives now must not
// place or start it; the platform refuses the wake with box_stopping so
// the gateway can reset the connection.
func TestWake_AStoppingBoxIsNotWoken(t *testing.T) {
	srv, ts, statePath := startHub(t)
	backend := storeBackend(t, statePath, "tok_abc")
	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	publish, err := backend.CreatePublicPublish(context.Background(), box.ID, 80, "web")
	if err != nil {
		t.Fatalf("CreatePublicPublish failed: %v", err)
	}
	if err := srv.store.SetBoxState(box.ID, api.BoxStateStopping,
		"the box was put to sleep by hand"); err != nil {
		t.Fatalf("SetBoxState failed: %v", err)
	}

	key, ok := srv.store.InternalKey(internalWakeKey)
	if !ok || key == "" {
		t.Fatal("the platform did not make a wake key")
	}
	body := fmt.Sprintf(`{"publish":%q}`, publish.ID)
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/internal/wake", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build the wake request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(internalKeyHeader, key)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("the wake request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("wake status = %d, want %d: %s", resp.StatusCode, http.StatusConflict, raw)
	}
	var out struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode the wake answer: %v", err)
	}
	if out.Error.Code != api.CodeBoxStopping {
		t.Fatalf("wake error code = %q, want %q", out.Error.Code, api.CodeBoxStopping)
	}

	// The box is still stopping and nothing asked for it.
	current, found := srv.store.BoxByID(box.ID)
	if !found || current.State != api.BoxStateStopping {
		t.Fatalf("the box is %q, want %q", current.State, api.BoxStateStopping)
	}
	for _, event := range srv.store.BoxEvents(box.ID, 10) {
		if event.Kind == api.EventAsked {
			t.Fatalf("a stopping box recorded an ask event: %+v", event)
		}
	}

	// The store refuses the placement too: the handler check and the
	// placement must not leave a window open between them.
	_, _, _, err = srv.store.PlaceBox(box.ID)
	if fault, ok := api.AsFault(err); !ok || fault.Code != api.CodeBoxStopping {
		t.Fatalf("PlaceBox error = %v, want a box_stopping fault", err)
	}
}
