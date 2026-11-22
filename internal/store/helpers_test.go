package store

import (
	"context"
	"testing"

	"tnthub.com/tnt/internal/sign"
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

// makeAdmin appoints a project as an administrator.
//
// This is the edit an operator makes by hand in the state file — the same
// thing the platform will grow into a database column.
func makeAdmin(t *testing.T, st *Store, projectID string) {
	t.Helper()

	st.mu.Lock()
	defer st.mu.Unlock()
	st.reloadLocked()

	found := false
	for i := range st.data.Projects {
		if st.data.Projects[i].ID == projectID {
			st.data.Projects[i].Admin = true
			found = true
		}
	}
	if !found {
		t.Fatalf("the state file has no project %q", projectID)
	}
	if err := st.save(); err != nil {
		t.Fatalf("save failed: %v", err)
	}
}
