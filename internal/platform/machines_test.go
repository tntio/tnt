package platform

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"gitea.com/tnthub/tnt/internal/node"
	"gitea.com/tnthub/tnt/internal/sign"
	"gitea.com/tnthub/tnt/internal/store"
)

// TestNode_AMachineThatBreaksTheRulesIsRefused is the fleet's rule, from the machine's
// side.
//
// The fleet may not have two machines unless both keep their fleet
// directory on JuiceFS. The platform says no, and says why: the
// machine stops instead of dialing again and being told no again.
func TestNode_AMachineThatBreaksTheRulesIsRefused(t *testing.T) {
	srv, ts, statePath := startHub(t)

	// The first machine keeps its boxes on its own disk.
	startMachine(t, srv, ts, "tok_abc", "team", "web-01", false, nil)
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	// The second one is on JuiceFS, but the first one is not.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	url, err := node.ControlURL(ts.URL)
	if err != nil {
		t.Fatalf("the control URL: %v", err)
	}
	project := loadTestProject(t, srv.store.Path(), "tok_abc")
	client := &node.Client{
		URL:       url,
		Project:   project.id,
		Key:       &project.key,
		Publisher: node.NewPublisher(nil),
		Fleet:     "team",
		Host:      "web-02",
		SharedFS:  true,
	}
	err = client.Run(ctx)
	if err == nil {
		t.Fatal("the machine was let in, but the fleet already has a machine of its own")
	}
	if !errors.Is(err, node.ErrRefused) {
		t.Fatalf("the machine was not refused: %v", err)
	}
	if !strings.Contains(err.Error(), "JuiceFS") {
		t.Errorf("the refusal does not say what is wrong: %v", err)
	}
}

// TestBoxMoves_TheOldMachineIsToldToLetGo is the handover.
//
// The box moved to another machine while this one was away. Its
// container is still running on the box's files, so it has to let the
// box go.
func TestBoxMoves_TheOldMachineIsToldToLetGo(t *testing.T) {
	srv, ts, statePath := startHub(t)

	// The machine that carries the box speaks the channel by hand, so
	// the test can see the frames the platform sends.
	first := connectRaw(t, ts, statePath, "tok_abc", "team", "web-01", true)
	defer first.conn.Close()

	// The machine that will take the box over.
	startMachine(t, srv, ts, "tok_abc", "team", "web-02", true, nil)
	waitNodeState(t, statePath, "team", "web-02", store.NodeStateReady)

	backend := storeBackend(t, statePath, "tok_abc")
	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	placed, ok := srv.store.BoxByID(box.ID)
	if !ok {
		t.Fatal("the box is not there")
	}
	if placed.Node == "" {
		t.Fatal("the box has no machine")
	}

	// The machine that carried the box goes away.
	first.conn.Close()
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateLost)

	// A client asks for a way in: the box goes to the machine that is
	// there.
	postPublish(t, ts, statePath, "tok_abc", "web", 80)

	moved, ok := srv.store.BoxByID(box.ID)
	if !ok {
		t.Fatal("the box is not there")
	}
	if moved.Node == placed.Node {
		t.Fatal("the box did not move to the machine that is there")
	}

	// The machine comes back and says it still runs the box. The box
	// is not its own any more, so it is told to stop it.
	back := connectRaw(t, ts, statePath, "tok_abc", "team", "web-01", true)
	defer back.conn.Close()

	running, err := node.Encode(node.Message{Type: node.TypeRunning, Boxes: []string{box.ID}})
	if err != nil {
		t.Fatalf("encode the running frame: %v", err)
	}
	if err := back.conn.WriteMessage(websocket.TextMessage, running); err != nil {
		t.Fatalf("report the running boxes: %v", err)
	}

	msg := back.next(t)
	if msg.Type != node.TypeSleep {
		t.Fatalf("the machine was told %q, want a sleep", msg.Type)
	}
	if msg.BoxID != box.ID {
		t.Errorf("the machine was told to let %q go, want the box %s", msg.BoxID, box.ID)
	}
}

// rawMachine is a machine that speaks the control channel by hand.
//
// The test needs to see the frames the platform sends, and the node
// client does not hand them over.
type rawMachine struct {
	conn *websocket.Conn
}

// connectRaw dials the control channel and says hello.
func connectRaw(t *testing.T, ts *httptest.Server, statePath, project, fleet, host string, shared bool) *rawMachine {
	t.Helper()

	url, err := node.ControlURL(ts.URL)
	if err != nil {
		t.Fatalf("the control URL: %v", err)
	}

	// The handshake is signed like any other request.
	p := loadTestProject(t, statePath, project)
	sig, err := sign.Sign(p.key, p.id, http.MethodGet, node.ControlPath, nil)
	if err != nil {
		t.Fatalf("sign the handshake: %v", err)
	}
	header := map[string][]string{"Authorization": {sig.Header()}}
	conn, _, err := websocket.DefaultDialer.Dial(url, header)
	if err != nil {
		t.Fatalf("dial the control channel: %v", err)
	}

	hello, err := node.Encode(node.Message{
		Type:     node.TypeHello,
		Fleet:    fleet,
		Host:     host,
		SharedFS: shared,
	})
	if err != nil {
		t.Fatalf("encode hello: %v", err)
	}
	if err := conn.WriteMessage(websocket.TextMessage, hello); err != nil {
		t.Fatalf("say hello: %v", err)
	}

	m := &rawMachine{conn: conn}
	msg := m.next(t)
	if msg.Type != node.TypeWelcome {
		t.Fatalf("the platform said %q, want a welcome", msg.Type)
	}
	return m
}

// next reads the next frame the platform sends.
func (m *rawMachine) next(t *testing.T) node.Message {
	t.Helper()

	m.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, raw, err := m.conn.ReadMessage()
	if err != nil {
		t.Fatalf("read a frame: %v", err)
	}
	msg, err := node.Decode(raw)
	if err != nil {
		t.Fatalf("decode the frame: %v", err)
	}
	return msg
}
