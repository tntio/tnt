package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/sign"
)

func newTestBackend(t *testing.T) (*Store, *Backend) {
	t.Helper()
	store := NewStore(filepath.Join(t.TempDir(), "state.json"))
	backend := backendFor(t, store, "main")

	// Every box lives in a fleet and runs on a machine in it, so the test
	// account needs a pool with a machine in it before it can create
	// anything.
	if _, err := backend.CreateFleet(context.Background(), "test", api.FleetSettings{}); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	if _, err := backend.RegisterNode(context.Background(), "test", "web-01", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	return store, backend
}

func TestCreateProject_新项目有名字和id(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state.json"))

	key, err := sign.Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	p, err := store.CreateProject(context.Background(), "web", key.PublicKeyBase64(), "")
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}
	if p.Name != "web" {
		t.Errorf("Name = %q, want %q", p.Name, "web")
	}
	// The id is derived from the key, so it is prj_ and nothing else.
	if !strings.HasPrefix(p.ID, "prj_") {
		t.Errorf("ID = %q, want it to start with prj_", p.ID)
	}
	if p.ID != sign.IDFor(key.Public) {
		t.Errorf("ID = %q, want %q", p.ID, sign.IDFor(key.Public))
	}
	// The login is the person running the process.
	if p.Login != CurrentUserName() {
		t.Errorf("Login = %q, want %q", p.Login, CurrentUserName())
	}
}

func TestCreateProject_两把钥匙是两个项目(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state.json"))

	first, err := sign.Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	second, err := sign.Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	one, err := store.CreateProject(context.Background(), "one", first.PublicKeyBase64(), "")
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}
	two, err := store.CreateProject(context.Background(), "two", second.PublicKeyBase64(), "")
	if err != nil {
		t.Fatalf("CreateProject failed: %v", err)
	}

	// Different keys mean different projects even though they share the
	// login name — that is what keeps their boxes apart.
	if one.ID == two.ID {
		t.Error("two keys should mean two projects")
	}
}

func TestCurrentProject_同一把钥匙永远是同一个项目(t *testing.T) {
	store, b := newTestBackend(t)

	first, err := b.CurrentProject(context.Background())
	if err != nil {
		t.Fatalf("CurrentProject failed: %v", err)
	}

	// A second backend over the same file — as a separate process would.
	other := NewBackend(NewStore(store.path), first.ID)
	second, err := other.CurrentProject(context.Background())
	if err != nil {
		t.Fatalf("CurrentProject failed: %v", err)
	}

	if first.ID != second.ID {
		t.Errorf("the same project gave two ids: %q and %q", first.ID, second.ID)
	}
	if first.Login != second.Login {
		t.Errorf("the same project gave two logins: %q and %q", first.Login, second.Login)
	}
}

func TestCurrentProject_不同的钥匙是不同的项目(t *testing.T) {
	store, b := newTestBackend(t)

	first, err := b.CurrentProject(context.Background())
	if err != nil {
		t.Fatalf("CurrentProject failed: %v", err)
	}
	other := backendFor(t, NewStore(store.path), "other")
	second, err := other.CurrentProject(context.Background())
	if err != nil {
		t.Fatalf("CurrentProject failed: %v", err)
	}

	if first.ID == second.ID {
		t.Error("different keys should mean different projects")
	}
}

func TestCreateBox(t *testing.T) {
	_, b := newTestBackend(t)

	box, err := b.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	if box.Name != "web" {
		t.Errorf("Name = %q, want %q", box.Name, "web")
	}
	if box.State != api.BoxStateRunning {
		t.Errorf("State = %q, want %q", box.State, api.BoxStateRunning)
	}
	if !strings.HasPrefix(box.ID, "box_") {
		t.Errorf("ID = %q, want it to start with box_", box.ID)
	}
	if box.Fleet != "test" {
		t.Errorf("Fleet = %q, want %q", box.Fleet, "test")
	}
}

func TestCreateBox_同名不能重复(t *testing.T) {
	_, b := newTestBackend(t)

	if _, err := b.CreateBox(context.Background(), "web"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	if _, err := b.CreateBox(context.Background(), "web"); err == nil {
		t.Error("creating the same box twice should have failed")
	}
}

func TestCreateBox_落盘(t *testing.T) {
	store, b := newTestBackend(t)

	if _, err := b.CreateBox(context.Background(), "web"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	// A fresh store over the same file must see the box.
	fresh := NewStore(store.path)
	if _, ok := fresh.BoxByOwner(mustProjectID(t, store, "main"), "web"); !ok {
		t.Error("the box was not written to disk")
	}
}

func TestBoxByOwner_别的账号看不到(t *testing.T) {
	store, b := newTestBackend(t)

	if _, err := b.CreateBox(context.Background(), "web"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	// The other account has a fleet of its own — a box cannot be created
	// without one, and a fleet is an administrator's business.
	other := secondAdmin(t, store, "tok_other")
	if _, err := other.CreateFleet(context.Background(), "theirs", api.FleetSettings{}); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	if _, err := other.RegisterNode(context.Background(), "theirs", "web-02", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := other.CreateBox(context.Background(), "mine"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	fresh := NewStore(store.path)
	if _, ok := fresh.BoxByOwner(mustProjectID(t, store, "tok_other"), "web"); ok {
		t.Error("a box belongs to one user; another account must not see it")
	}
	if _, ok := fresh.BoxByOwner(mustProjectID(t, store, "tok_other"), "mine"); !ok {
		t.Error("the owner should see its own box")
	}
}

// mustProjectID returns the id of the project with that name.
func mustProjectID(t *testing.T, store *Store, name string) string {
	t.Helper()
	return ensureProject(t, store, name).ID
}

func TestListBoxes_按名字排序(t *testing.T) {
	_, b := newTestBackend(t)

	for _, name := range []string{"web", "api", "db"} {
		if _, err := b.CreateBox(context.Background(), name); err != nil {
			t.Fatalf("CreateBox failed: %v", err)
		}
	}

	boxes, err := b.ListBoxes(context.Background())
	if err != nil {
		t.Fatalf("ListBoxes failed: %v", err)
	}
	if len(boxes) != 3 {
		t.Fatalf("got %d boxes, want 3", len(boxes))
	}

	want := []string{"api", "db", "web"}
	for i, name := range want {
		if boxes[i].Name != name {
			t.Errorf("box %d = %q, want %q", i, boxes[i].Name, name)
		}
		if boxes[i].State != api.BoxStateRunning {
			t.Errorf("box %q state = %q, want running", boxes[i].Name, boxes[i].State)
		}
	}
}

func TestListBoxes_只列自己的(t *testing.T) {
	store, b := newTestBackend(t)

	if _, err := b.CreateBox(context.Background(), "mine"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	other := secondAdmin(t, store, "tok_other")
	if _, err := other.CreateFleet(context.Background(), "theirs", api.FleetSettings{}); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	if _, err := other.RegisterNode(context.Background(), "theirs", "web-02", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := other.CreateBox(context.Background(), "theirs"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	boxes, err := b.ListBoxes(context.Background())
	if err != nil {
		t.Fatalf("ListBoxes failed: %v", err)
	}
	if len(boxes) != 1 {
		t.Fatalf("got %d boxes, want 1", len(boxes))
	}
	if boxes[0].Name != "mine" {
		t.Errorf("box = %q, want %q", boxes[0].Name, "mine")
	}
}

func TestListBoxes_空列表不是nil(t *testing.T) {
	_, b := newTestBackend(t)

	boxes, err := b.ListBoxes(context.Background())
	if err != nil {
		t.Fatalf("ListBoxes failed: %v", err)
	}
	if boxes == nil {
		t.Fatal("the list must not be nil — the JSON output would be null")
	}
	if len(boxes) != 0 {
		t.Errorf("got %d boxes, want 0", len(boxes))
	}
}

func TestEnsureProject_同一个名字还是一个项目(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state.json"))

	first := ensureProject(t, store, "main")
	if first.ID == "" {
		t.Error("the project has no id")
	}

	// The same name names the same project, every time.
	second := ensureProject(t, store, "main")
	if second.ID != first.ID {
		t.Errorf("the same name gave two ids: %q and %q", first.ID, second.ID)
	}

	// A different name is a different project.
	other := ensureProject(t, store, "other")
	if other.ID == first.ID {
		t.Error("two names should not share a project")
	}
}

func TestProjectByID_只认注册过的(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state.json"))

	p := ensureProject(t, store, "main")

	if _, ok := store.ProjectByID(p.ID); !ok {
		t.Error("the project was registered, it should be known")
	}
	if _, ok := store.ProjectByID("prj_never_registered"); ok {
		t.Error("a project the platform never saw must not be known")
	}
	if _, ok := store.ProjectByID(""); ok {
		t.Error("an empty id must not be known")
	}
}
