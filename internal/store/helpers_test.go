package store

import (
	"context"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/sign"
)

// ensureProject makes a project for a test.
//
// The platform creates projects through the API; the tests need one
// without an HTTP round trip. The name is what the test calls it, and
// the same name always means the same project.
func ensureProject(t *testing.T, st *Store, name string) Project {
	t.Helper()

	st.mu.Lock()
	st.reloadLocked()
	for _, p := range st.data.Projects {
		if p.Name == name {
			st.mu.Unlock()
			return p
		}
	}
	st.mu.Unlock()

	key, err := sign.Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	p, err := st.CreateProject(context.Background(), name, key.PublicKeyBase64(), "")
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

	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	for _, fleet := range b.store.data.Fleets {
		if fleet.Name == name {
			return fleet.ID
		}
	}
	t.Fatalf("there is no fleet named %q", name)
	return ""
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

	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	for _, box := range b.store.data.Boxes {
		if box.Name == name && box.Project == b.project {
			return box.ID
		}
	}
	t.Fatalf("there is no box named %q", name)
	return ""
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

	st.mu.Lock()
	defer st.mu.Unlock()
	st.reloadLocked()

	found := false
	for i := range st.data.Projects {
		if st.data.Projects[i].ID == projectID {
			st.data.Projects[i].System = true
			found = true
		}
	}
	if !found {
		t.Fatalf("the database has no project %q", projectID)
	}
	if err := st.save(); err != nil {
		t.Fatalf("save failed: %v", err)
	}
}
