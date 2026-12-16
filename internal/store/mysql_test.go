package store

// The database itself.
//
// These tests are about the storage and not about the boxes: that the
// schema is what it says it is, that the data really is in the database,
// and that two processes with the database open do not tread on each other.

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/testdb"
)

// newDatabase is a store with a database of its own.
func newDatabase(t *testing.T) *Store {
	t.Helper()
	return NewStore(testdb.DSN(t))
}

// TestMigrations_TheyRunOnlyOnce is the database's own bookkeeping.
//
// Every migration is applied once and recorded, so that a database that
// is opened again does not apply it twice.
func TestMigrations_TheyRunOnlyOnce(t *testing.T) {
	path := testdb.DSN(t)

	first := NewStore(path)
	if first.db == nil {
		t.Fatal("the database did not open")
	}
	applied := countMigrations(t, first.db)
	if applied == 0 {
		t.Fatal("no migration was applied")
	}

	// The tables the platform needs are there.
	for _, table := range []string{
		"projects", "fleets", "fleet_members", "nodes", "boxes",
		"box_events", "publishes", "certificates", "connections", "request_nonces",
	} {
		if !hasTable(t, first.db, table) {
			t.Errorf("the table %q is not there", table)
		}
	}

	// Opening it again does not apply anything a second time.
	second := NewStore(path)
	if got := countMigrations(t, second.db); got != applied {
		t.Errorf("the database has %d migration(s) recorded, want %d", got, applied)
	}
}

// countMigrations is how many migrations the database says it has.
func countMigrations(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatalf("read the applied migrations: %v", err)
	}
	return n
}

// hasTable says whether the database has that table.
func hasTable(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var n int
	err := db.QueryRow(
		`SELECT COUNT(*) FROM information_schema.tables
		 WHERE table_schema = DATABASE() AND table_name = ?`, name,
	).Scan(&n)
	if err != nil {
		t.Fatalf("look at the schema: %v", err)
	}
	return n > 0
}

// TestStore_TheDataIsInTheDatabase is the point of the switch.
//
// The data is not in the memory of a process: it is in the database, and
// a store that opens it later finds it there.
func TestStore_TheDataIsInTheDatabase(t *testing.T) {
	path := testdb.DSN(t)

	first := NewStore(path)
	backend := backendFor(t, first, "web")
	if _, err := backend.CreateFleet(context.Background(), "team", api.FleetSettings{}); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}

	// The fleet is in the database table itself.
	db := testdb.Open(t, path)
	defer db.Close()
	var fleets int
	if err := db.QueryRow(`SELECT COUNT(*) FROM fleets`).Scan(&fleets); err != nil {
		t.Fatalf("read the fleets: %v", err)
	}
	if fleets != 1 {
		t.Errorf("the database holds %d fleet(s), want 1", fleets)
	}

	// A store that opens the database later finds the fleet.
	second := NewStore(path)
	got := second.AllFleets()
	if len(got) != 1 || got[0].Name != "team" {
		t.Errorf("the database holds %d fleet(s), want the one that was made: %+v", len(got), got)
	}
}

// TestStore_TwoProcessesWriteTheirOwn is the platform and the gateway.
//
// The platform writes the boxes and the gateway writes the connections.
// They are two processes with the same file open, and neither of them
// rolls the other back.
func TestStore_TwoProcessesWriteTheirOwn(t *testing.T) {
	path := testdb.DSN(t)

	platform := NewStore(path)
	gateway := NewStore(path)

	project := ensureProject(t, platform, "web")
	backend := NewBackend(platform, project.ID)
	if _, err := backend.CreateFleet(context.Background(), "team", api.FleetSettings{}); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "machine-1", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	joinFleet(t, backend, "team")
	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	// The gateway writes a connection into the box.
	if err := gateway.OpenConnection(Connection{ID: "con_1", Box: box.ID, Gateway: "gw_1"}); err != nil {
		t.Fatalf("OpenConnection failed: %v", err)
	}

	// The platform writes something else, and the connection is still
	// there: the two write different tables.
	if _, err := backend.CreateBox(context.Background(), "api"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	connections := platform.Connections()
	if len(connections) != 1 || connections[0].ID != "con_1" {
		t.Errorf("the platform sees %d connection(s), want the gateway's: %+v", len(connections), connections)
	}
	boxes := platform.AllBoxes()
	if len(boxes) != 2 {
		t.Errorf("the platform holds %d box(es), want 2", len(boxes))
	}
}

// TestSchema_TheDatabaseKeepsTheRules is what the schema is for.
//
// The code checks these rules too, but the database is the last line:
// a row that breaks one of them cannot be written down at all.
func TestSchema_TheDatabaseKeepsTheRules(t *testing.T) {
	s := newDatabase(t)
	backend := backendFor(t, s, "web")

	if _, err := backend.CreateFleet(context.Background(), "team", api.FleetSettings{}); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	// The same name twice is refused by the code...
	if _, err := backend.CreateFleet(context.Background(), "team", api.FleetSettings{}); err == nil {
		t.Error("the same fleet name was taken twice")
	}

	// ...and the database says so as well.
	if _, err := s.db.Exec(
		`INSERT INTO fleets (id, name, created_at) VALUES ('flt_x', 'team', '2026-01-01T00:00:00Z')`,
	); err == nil {
		t.Error("the database let a second fleet of the same name in")
	}

	// A box's state is one of the four the platform knows.
	if _, err := s.db.Exec(
		`INSERT INTO boxes (id, name, state, project_id, fleet_id)
		 SELECT 'box_x', 'x', 'nonsense', id, (SELECT id FROM fleets LIMIT 1) FROM projects LIMIT 1`,
	); err == nil {
		t.Error("the database let a box of an unknown state in")
	}

	// A box belongs to a project that is there.
	if _, err := s.db.Exec(
		`INSERT INTO boxes (id, name, state, project_id, fleet_id)
		 VALUES ('box_y', 'y', 'running', 'prj_nope', (SELECT id FROM fleets LIMIT 1))`,
	); err == nil {
		t.Error("the database let a box of an unknown project in")
	}
}

// TestStore_TheEventsFollowTheBox is the history of a box.
//
// The events are a table of their own, and the box's row does not carry
// them: the box's row says where it is, the events say how it got there.
func TestStore_TheEventsFollowTheBox(t *testing.T) {
	s := newDatabase(t)
	backend := backendFor(t, s, "web")
	if _, err := backend.CreateFleet(context.Background(), "team", api.FleetSettings{}); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	joinFleet(t, backend, "team")
	box, err := backend.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	var events int
	if err := s.db.QueryRow(
		`SELECT COUNT(*) FROM box_events WHERE box_id = ?`, box.ID,
	).Scan(&events); err != nil {
		t.Fatalf("read the events: %v", err)
	}
	if events == 0 {
		t.Error("the box has no events in the database")
	}

	// The store reads them back.
	read := s.BoxEvents(box.ID, 0)
	if len(read) == 0 {
		t.Error("the box has no events when it is read back")
	}
}

// TestClaimNonce_ANonceIsUsedOnlyOnce is the replay guard.
//
// A signature that can be sent again is not a signature at all.
func TestClaimNonce_ANonceIsUsedOnlyOnce(t *testing.T) {
	s := newDatabase(t)
	project := ensureProject(t, s, "web")

	fresh, err := s.ClaimNonce(project.ID, "nonce-1", time.Now())
	if err != nil {
		t.Fatalf("ClaimNonce failed: %v", err)
	}
	if !fresh {
		t.Error("a nonce nobody used is not fresh")
	}

	again, err := s.ClaimNonce(project.ID, "nonce-1", time.Now())
	if err != nil {
		t.Fatalf("ClaimNonce failed: %v", err)
	}
	if again {
		t.Error("the same nonce was handed out twice")
	}

	// Another project may use the same nonce: it is a different project.
	other := ensureProject(t, s, "other")
	otherFresh, err := s.ClaimNonce(other.ID, "nonce-1", time.Now())
	if err != nil {
		t.Fatalf("ClaimNonce failed: %v", err)
	}
	if !otherFresh {
		t.Error("one project's nonce is another project's nonce")
	}
}
