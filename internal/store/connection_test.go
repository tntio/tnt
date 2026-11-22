package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// TestOpenConnection_TheClientIsRecorded is the table itself.
//
// A connection is not an event: it is now. The gateway writes it down
// when a client arrives, and the platform reads it to know whether a box
// is in use.
func TestOpenConnection_TheClientIsRecorded(t *testing.T) {
	db := NewStore(filepath.Join(t.TempDir(), "state.db"))
	fixture := aBox(t, db, "web")

	if err := db.OpenConnection(Connection{
		ID:      "con_1",
		Box:     fixture.Box,
		Publish: fixture.Publish,
		Project: fixture.Project,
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
	if c.Box != fixture.Box || c.Client != "127.0.0.1:5555" {
		t.Errorf("the connection is %+v, want the one that was opened", c)
	}
	if c.Since == "" || c.Last == "" {
		t.Errorf("the connection has no times: %+v", c)
	}

	// The same connection again is the same connection.
	if err := db.OpenConnection(Connection{ID: "con_1", Box: fixture.Box, Gateway: "gw_1"}); err != nil {
		t.Fatalf("OpenConnection failed: %v", err)
	}
	if got := len(db.Connections()); got != 1 {
		t.Errorf("the table has %d connections, want 1", got)
	}
}

// TestCloseConnection_TheClientIsForgotten is the other half.
func TestCloseConnection_TheClientIsForgotten(t *testing.T) {
	db := NewStore(filepath.Join(t.TempDir(), "state.db"))
	fixture := aBox(t, db, "web")

	if err := db.OpenConnection(Connection{ID: "con_1", Box: fixture.Box, Gateway: "gw_1"}); err != nil {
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

// TestBoxBusy_SomebodyIsConnectedSoItIsBusy is what the platform asks.
//
// A box somebody is connected to is a box that stays awake.
func TestBoxBusy_SomebodyIsConnectedSoItIsBusy(t *testing.T) {
	db := NewStore(filepath.Join(t.TempDir(), "state.db"))
	fixture := aBox(t, db, "web")

	if err := db.OpenConnection(Connection{ID: "con_1", Box: fixture.Box, Gateway: "gw_1"}); err != nil {
		t.Fatalf("OpenConnection failed: %v", err)
	}

	if !db.BoxBusy(fixture.Box) {
		t.Error("the box is not busy, want busy")
	}
	if db.BoxBusy("box_other") {
		t.Error("the other box is busy, want not busy")
	}
	if got := len(db.BoxConnections(fixture.Box)); got != 1 {
		t.Errorf("the box has %d connections, want 1", got)
	}
}

// TestConnections_OneThatHasNotSpokenForAWhileDoesNotCount is the reconciliation.
//
// A connection is only as true as the gateway's last word about it. A
// gateway that died takes its connections with it, and the platform must
// stop counting them.
func TestConnections_OneThatHasNotSpokenForAWhileDoesNotCount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db := NewStore(path)
	fixture := aBox(t, db, "web")

	if err := db.OpenConnection(Connection{ID: "con_1", Box: fixture.Box, Gateway: "gw_1"}); err != nil {
		t.Fatalf("OpenConnection failed: %v", err)
	}

	// Nobody has heard of it for an hour.
	ageConnection(t, path, "con_1", time.Hour)

	if got := len(db.Connections()); got != 0 {
		t.Errorf("the table has %d connections, want none — the gateway is gone", got)
	}
	if db.BoxBusy(fixture.Box) {
		t.Error("the box is busy, want not busy")
	}
}

// ageConnection makes a connection look as if nobody has heard of it for a
// while.
//
// The row is written from the outside, the way another process would: the
// store keeps its own copy of the connections.
func ageConnection(t *testing.T, path, id string, age time.Duration) {
	t.Helper()

	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	defer db.Close()

	res, err := db.Exec(
		`UPDATE connections SET last_seen = ? WHERE id = ?`,
		time.Now().Add(-age).UTC().Format(time.RFC3339), id,
	)
	if err != nil {
		t.Fatalf("write the connection: %v", err)
	}
	written, err := res.RowsAffected()
	if err != nil {
		t.Fatalf("write the connection: %v", err)
	}
	if written == 0 {
		t.Fatalf("there is no connection %q in the database", id)
	}
}

// TestDropConnections_TheGatewayRestartClearsThem is the gateway's own clean-up.
//
// A gateway that starts up has no connections: the ones its last life
// held died with it.
func TestDropConnections_TheGatewayRestartClearsThem(t *testing.T) {
	db := NewStore(filepath.Join(t.TempDir(), "state.db"))
	fixture := aBox(t, db, "web")

	if err := db.OpenConnection(Connection{ID: "con_1", Box: fixture.Box, Gateway: "gw_1"}); err != nil {
		t.Fatalf("OpenConnection failed: %v", err)
	}
	if err := db.OpenConnection(Connection{ID: "con_2", Box: fixture.Box, Gateway: "gw_2"}); err != nil {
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

// TestTouchConnections_TheGatewaySaysItIsStillThere is the heartbeat.
//
// The gateway says so now and then, and the platform reads those words to
// know which connections are still real.
func TestTouchConnections_TheGatewaySaysItIsStillThere(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db := NewStore(path)
	fixture := aBox(t, db, "web")

	if err := db.OpenConnection(Connection{ID: "con_1", Box: fixture.Box, Gateway: "gw_1"}); err != nil {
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
