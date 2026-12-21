package store

import (
	"context"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/sign"
	"gitea.com/tnthub/tnt/internal/testdb"
)

func newProjectKey(t *testing.T) string {
	t.Helper()
	key, err := sign.Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	return key.PublicKeyBase64()
}

func TestCreateProject_Quota(t *testing.T) {
	st := NewStore(testdb.DSN(t))
	st.SetMaxProjects(1)
	ctx := context.Background()

	// The first project is the system project: it does not count toward
	// the quota.
	system, err := st.EnsureProject("system")
	if err != nil {
		t.Fatalf("create the system project: %v", err)
	}
	if !system.System {
		t.Fatal("the first project should be the system project")
	}

	one, err := st.CreateProject(ctx, "one", newProjectKey(t), "")
	if err != nil {
		t.Fatalf("create the first ordinary project: %v", err)
	}
	if one.System {
		t.Fatal("the second project should be an ordinary project")
	}

	_, err = st.CreateProject(ctx, "two", newProjectKey(t), "")
	fault, ok := api.AsFault(err)
	if !ok || fault.Code != api.CodeProjectQuotaExceeded || fault.Status != 403 {
		t.Fatalf("error = %v, want 403 project_quota_exceeded", err)
	}

	// Deleting an ordinary project frees its slot.
	if err := NewBackend(st, one.ID).DeleteProject(ctx); err != nil {
		t.Fatalf("delete the ordinary project: %v", err)
	}
	if _, err := st.CreateProject(ctx, "two", newProjectKey(t), ""); err != nil {
		t.Fatalf("create a project after deleting one: %v", err)
	}
}
