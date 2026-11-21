package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestOpenConnection_客户端来了就记下 is the table itself.
//
// A connection is not an event: it is now. The gateway writes it down
// when a client arrives, and the platform reads it to know whether a box
// is in use.
func TestOpenConnection_客户端来了就记下(t *testing.T) {
	db := NewStore(filepath.Join(t.TempDir(), "state.json"))

	if err := db.OpenConnection(Connection{
		ID:      "con_1",
		Box:     "box_abc",
		BoxName: "web",
		Publish: "pub_1",
		Account: "u_1",
		Client:  "127.0.0.1:5555",
		Gateway: "gw_1",
	}); err != nil {
		t.Fatalf("OpenConnection failed: %v", err)
	}

	connections := db.Connections()
	if len(connections) != 1 {
		t.Fatalf("the table has %d connections, want 1: %+v", len(connections), connections)
	}
	c := connections[0]
	if c.Box != "box_abc" || c.BoxName != "web" || c.Client != "127.0.0.1:5555" {
		t.Errorf("the connection is %+v, want the one that was opened", c)
	}
	if c.Since == "" || c.Last == "" {
		t.Errorf("the connection has no times: %+v", c)
	}

	// The same connection again is the same connection.
	if err := db.OpenConnection(Connection{ID: "con_1", Box: "box_abc", Gateway: "gw_1"}); err != nil {
		t.Fatalf("OpenConnection failed: %v", err)
	}
	if got := len(db.Connections()); got != 1 {
		t.Errorf("the table has %d connections, want 1", got)
	}
}

// TestCloseConnection_客户端走了就忘掉 is the other half.
func TestCloseConnection_客户端走了就忘掉(t *testing.T) {
	db := NewStore(filepath.Join(t.TempDir(), "state.json"))

	if err := db.OpenConnection(Connection{ID: "con_1", Box: "box_abc", Gateway: "gw_1"}); err != nil {
		t.Fatalf("OpenConnection failed: %v", err)
	}
	if err := db.CloseConnection("con_1"); err != nil {
		t.Fatalf("CloseConnection failed: %v", err)
	}
	if got := len(db.Connections()); got != 0 {
		t.Errorf("the table has %d connections, want none", got)
	}

	// Closing a connection that is not there is not a failure.
	if err := db.CloseConnection("con_1"); err != nil {
		t.Errorf("CloseConnection failed: %v", err)
	}
}

// TestBoxBusy_有人连着就是忙 is what the platform asks.
//
// A box somebody is connected to is a box that stays awake.
func TestBoxBusy_有人连着就是忙(t *testing.T) {
	db := NewStore(filepath.Join(t.TempDir(), "state.json"))

	if err := db.OpenConnection(Connection{ID: "con_1", Box: "box_abc", Gateway: "gw_1"}); err != nil {
		t.Fatalf("OpenConnection failed: %v", err)
	}

	if !db.BoxBusy("box_abc") {
		t.Error("the box is not busy, want busy")
	}
	if db.BoxBusy("box_other") {
		t.Error("the other box is busy, want not busy")
	}
	if got := len(db.BoxConnections("box_abc")); got != 1 {
		t.Errorf("the box has %d connections, want 1", got)
	}
}

// TestConnections_太久没说话的不算数 is the reconciliation.
//
// A connection is only as true as the gateway's last word about it. A
// gateway that died takes its connections with it, and the platform must
// stop counting them.
func TestConnections_太久没说话的不算数(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	db := NewStore(path)

	if err := db.OpenConnection(Connection{ID: "con_1", Box: "box_abc", Gateway: "gw_1"}); err != nil {
		t.Fatalf("OpenConnection failed: %v", err)
	}

	// Nobody has heard of it for an hour.
	ageConnection(t, path, "con_1", time.Hour)

	if got := len(db.Connections()); got != 0 {
		t.Errorf("the table has %d connections, want none — the gateway is gone", got)
	}
	if db.BoxBusy("box_abc") {
		t.Error("the box is busy, want not busy")
	}
}

// ageConnection makes a connection look as if nobody has heard of it for a
// while.
//
// The state file is written from the outside, the way another process
// would: the store keeps the file's own copy of the connections.
func ageConnection(t *testing.T, path, id string, age time.Duration) {
	t.Helper()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the state file: %v", err)
	}
	var file state
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("parse the state file: %v", err)
	}

	found := false
	for i := range file.Connections {
		if file.Connections[i].ID == id {
			file.Connections[i].Last = time.Now().Add(-age).UTC().Format(time.RFC3339)
			found = true
		}
	}
	if !found {
		t.Fatalf("there is no connection %q in the state file", id)
	}

	out, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		t.Fatalf("encode the state file: %v", err)
	}
	if err := os.WriteFile(path, append(out, '\n'), 0o600); err != nil {
		t.Fatalf("write the state file: %v", err)
	}
}

// TestDropConnections_网关重启就清空 is the gateway's own clean-up.
//
// A gateway that starts up has no connections: the ones its last life
// held died with it.
func TestDropConnections_网关重启就清空(t *testing.T) {
	db := NewStore(filepath.Join(t.TempDir(), "state.json"))

	if err := db.OpenConnection(Connection{ID: "con_1", Box: "box_abc", Gateway: "gw_1"}); err != nil {
		t.Fatalf("OpenConnection failed: %v", err)
	}
	if err := db.OpenConnection(Connection{ID: "con_2", Box: "box_abc", Gateway: "gw_2"}); err != nil {
		t.Fatalf("OpenConnection failed: %v", err)
	}

	if err := db.DropConnections("gw_1"); err != nil {
		t.Fatalf("DropConnections failed: %v", err)
	}
	connections := db.Connections()
	if len(connections) != 1 || connections[0].Gateway != "gw_2" {
		t.Errorf("the table is %+v, want only the other gateway's connection", connections)
	}

	// A gateway that starts up has none of them.
	if err := db.DropConnections(""); err != nil {
		t.Fatalf("DropConnections failed: %v", err)
	}
	if got := len(db.Connections()); got != 0 {
		t.Errorf("the table has %d connections, want none", got)
	}
}

// TestTouchConnections_网关说它还在 is the heartbeat.
//
// The gateway says so now and then, and the platform reads those words to
// know which connections are still real.
func TestTouchConnections_网关说它还在(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	db := NewStore(path)

	if err := db.OpenConnection(Connection{ID: "con_1", Box: "box_abc", Gateway: "gw_1"}); err != nil {
		t.Fatalf("OpenConnection failed: %v", err)
	}

	// The gateway says so: the connection is fresh again.
	ageConnection(t, path, "con_1", time.Hour)

	if err := db.TouchConnections("gw_1"); err != nil {
		t.Fatalf("TouchConnections failed: %v", err)
	}
	if got := len(db.Connections()); got != 1 {
		t.Errorf("the table has %d connections, want 1 — the gateway says it is there", got)
	}
}
