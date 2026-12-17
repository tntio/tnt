package store

import (
	"context"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
)

// ensureProject makes a project for a test.
func ensureProject(t *testing.T, st *Store, name string) Project {
	t.Helper()
	p, err := st.EnsureProject(name)
	if err != nil {
		t.Fatalf("create the project %s: %v", name, err)
	}
	return p
}

// backendFor returns a backend for a project, making it if it is not
// there yet.
func backendFor(t *testing.T, st *Store, name string) *Backend {
	t.Helper()
	return NewBackend(st, ensureProject(t, st, name).ID)
}

// fleetIDOf is the id of the fleet with that name.
//
// The API takes a fleet by its id; the tests talk about fleets by name,
// so they look the id up before they use it.
func fleetIDOf(t *testing.T, b *Backend, name string) string {
	t.Helper()
	var id string
	if err := b.store.db.QueryRow(`SELECT id FROM fleets WHERE name = ?`, name).Scan(&id); err != nil {
		t.Fatalf("there is no fleet named %q: %v", name, err)
	}
	return id
}

// joinFleet puts the calling project on a fleet's member list.
//
// That is the right to put its own boxes on the fleet's machines. Creating
// the fleet is not what grants it: the member list is.
func joinFleet(t *testing.T, b *Backend, name string) {
	t.Helper()
	if _, err := b.AddMember(context.Background(), fleetIDOf(t, b, name), ""); err != nil {
		t.Fatalf("AddMember failed: %v", err)
	}
}

// usableFleet makes a fleet the account may put boxes on.
//
// It is the fleet and the right to use it: the account goes on the member
// list, because that is what every test that places a box needs. A test
// that is about the rule itself — what a membership gives and what
// creating a fleet does not — makes the two steps apart.
func usableFleet(t *testing.T, b *Backend, name string) *api.Fleet {
	t.Helper()
	fleet := createFleet(t, b, name)
	joinFleet(t, b, name)
	return fleet
}

// boxIDOf is the id of the box with that name.
//
// The API takes a box by its id; the tests talk about boxes by name, so
// they look the id up before they use it.
func boxIDOf(t *testing.T, b *Backend, name string) string {
	t.Helper()
	var id string
	err := b.store.db.QueryRow(
		`SELECT id FROM boxes WHERE name = ? AND project_id = ? ORDER BY id LIMIT 1`,
		name, b.project).Scan(&id)
	if err != nil {
		t.Fatalf("there is no box named %q: %v", name, err)
	}
	return id
}

// aBox is a box with a way into it.
//
// The database knows which boxes there are: a connection into a box that
// is not there cannot be written down. So the tests make one — a project,
// a fleet, a machine, the box and a publish.
type aBoxFixture struct {
	// Box is the sandbox's id.
	Box string
	// Project is the id of the project that owns it.
	Project string
	// Publish is the id of a way into it.
	Publish string
}

// aBox makes that box and says what it is.
func aBox(t *testing.T, st *Store, name string) aBoxFixture {
	t.Helper()

	project := ensureProject(t, st, "u_1")
	backend := NewBackend(st, project.ID)
	if _, err := backend.CreateFleet(context.Background(), "team", api.FleetSettings{}); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "team"), "machine-1", true); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	joinFleet(t, backend, "team")
	box, err := backend.CreateBox(context.Background(), name)
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	publish, err := backend.CreatePublish(context.Background(), box.ID, 8080)
	if err != nil {
		t.Fatalf("CreatePublish failed: %v", err)
	}
	return aBoxFixture{Box: box.ID, Project: project.ID, Publish: publish.ID}
}

// makeSystem appoints a project as an system project.
//
// This is the edit an operator makes by hand in the database — the same
// thing the platform will grow into a database column.
func makeSystem(t *testing.T, st *Store, projectID string) {
	t.Helper()
	res, err := st.db.Exec("UPDATE projects SET `system` = 1 WHERE id = ?", projectID)
	if err != nil {
		t.Fatalf("appoint the system project: %v", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		t.Fatalf("the database has no project %q", projectID)
	}
}

// setFleetPublic sets the public flag directly in the database, as an
// operator editing the row would.
func setFleetPublic(t *testing.T, st *Store, name string, public bool) {
	t.Helper()
	if _, err := st.db.Exec(`UPDATE fleets SET public = ? WHERE name = ?`, boolInt(public), name); err != nil {
		t.Fatalf("set fleet %s public: %v", name, err)
	}
}

// addFleetMember adds a project to a fleet directly in the database.
func addFleetMember(t *testing.T, st *Store, fleetName, projectID string) {
	t.Helper()
	var fleetID string
	if err := st.db.QueryRow(`SELECT id FROM fleets WHERE name = ?`, fleetName).Scan(&fleetID); err != nil {
		t.Fatalf("find fleet %s: %v", fleetName, err)
	}
	if _, err := st.db.Exec(
		`INSERT IGNORE INTO fleet_members (fleet_id, project_id) VALUES (?, ?)`,
		fleetID, projectID); err != nil {
		t.Fatalf("add member %s to fleet %s: %v", projectID, fleetName, err)
	}
}

// fleetMemberCount returns how many projects are on a fleet's roster.
func fleetMemberCount(t *testing.T, st *Store, fleetName string) int {
	t.Helper()
	var n int
	err := st.db.QueryRow(
		`SELECT COUNT(*) FROM fleet_members fm
		   JOIN fleets f ON f.id = fm.fleet_id WHERE f.name = ?`, fleetName).Scan(&n)
	if err != nil {
		t.Fatalf("count members of fleet %s: %v", fleetName, err)
	}
	return n
}
