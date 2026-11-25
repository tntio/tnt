package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/sign"
)

func newTestBackend(t *testing.T) (*Store, *Backend) {
	t.Helper()
	store := NewStore(filepath.Join(t.TempDir(), "state.db"))
	backend := backendFor(t, store, "main")

	// Every box lives in a fleet and runs on a machine in it, so the test
	// account needs a pool with a machine in it before it can create
	// anything.
	if _, err := backend.CreateFleet(context.Background(), "test", api.FleetSettings{}); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	if _, err := backend.RegisterNode(context.Background(), fleetIDOf(t, backend, "test"), "web-01", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	joinFleet(t, backend, "test")
	return store, backend
}

func TestCreateProject_TheNewProjectHasANameAndAnID(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state.db"))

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
	// The name is a label, not identity.
	if p.Name != "web" {
		t.Errorf("Name = %q, want web", p.Name)
	}
}

func TestCreateProject_TwoKeysAreTwoProjects(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state.db"))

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

	// Different keys mean different projects, even when somebody gives
	// them similar names: the key is the identity.
	if one.ID == two.ID {
		t.Error("two keys should mean two projects")
	}
}

func TestCurrentProject_TheSameKeyIsAlwaysTheSameProject(t *testing.T) {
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
	if first.Name != second.Name {
		t.Errorf("the same project gave two names: %q and %q", first.Name, second.Name)
	}
}

func TestCurrentProject_DifferentKeysAreDifferentProjects(t *testing.T) {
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

// Gherkin scenario: 同一个 project 可以有同名沙箱 (features/boxfleet.feature)
func TestCreateBox_TheSameNameMayBeUsedAgain(t *testing.T) {
	_, b := newTestBackend(t)

	if _, err := b.CreateBox(context.Background(), "web"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	if _, err := b.CreateBox(context.Background(), "web"); err != nil {
		t.Errorf("creating the same box twice should have worked: %v", err)
	}
}

func TestCreateBox_ItIsWrittenToDisk(t *testing.T) {
	store, b := newTestBackend(t)

	if _, err := b.CreateBox(context.Background(), "web"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	// A fresh store over the same file must see the box.
	fresh := NewStore(store.path)
	if _, ok := fresh.BoxByProject(mustProjectID(t, store, "main"), "web"); !ok {
		t.Error("the box was not written to disk")
	}
}

func TestBoxByProject_NotSomeoneElses(t *testing.T) {
	store, b := newTestBackend(t)

	if _, err := b.CreateBox(context.Background(), "web"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	// The other account has a fleet of its own — a box cannot be created
	// without one, and a fleet is an system project's business.
	other := secondSystem(t, store, "tok_other")
	if _, err := other.CreateFleet(context.Background(), "theirs", api.FleetSettings{}); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	if _, err := other.RegisterNode(context.Background(), fleetIDOf(t, other, "theirs"), "web-02", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	joinFleet(t, other, "theirs")
	if _, err := other.CreateBox(context.Background(), "mine"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	fresh := NewStore(store.path)
	if _, ok := fresh.BoxByProject(mustProjectID(t, store, "tok_other"), "web"); ok {
		t.Error("a box belongs to one user; another project must not see it")
	}
	if _, ok := fresh.BoxByProject(mustProjectID(t, store, "tok_other"), "mine"); !ok {
		t.Error("the owner should see its own box")
	}
}

// mustProjectID returns the id of the project with that name.
func mustProjectID(t *testing.T, store *Store, name string) string {
	t.Helper()
	return ensureProject(t, store, name).ID
}

func TestListBoxes_SortedByName(t *testing.T) {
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

// TestListBoxes_NotTheBoxesOfOthersInTheFleet is the isolation.
//
// A project may use a fleet to put its own boxes on the machines there.
// The boxes other projects put there are theirs: they are not listed, and
// they are not to be touched.
func TestListBoxes_NotTheBoxesOfOthersInTheFleet(t *testing.T) {
	store, owner := newTestBackend(t)

	if _, err := owner.CreateFleet(context.Background(), "team", api.FleetSettings{}); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	if _, err := owner.RegisterNode(context.Background(), fleetIDOf(t, owner, "team"), "web-01", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}

	// The member is on the fleet's list, so it may use the fleet — and
	// its box lands there.
	member := secondUser(t, store, "tok_member")
	otherStore := NewStore(store.path)
	memberID := mustProjectID(t, otherStore, "tok_member")
	for i := range otherStore.data.Fleets {
		if otherStore.data.Fleets[i].Name == "team" {
			otherStore.data.Fleets[i].Members = append(otherStore.data.Fleets[i].Members, memberID)
		}
	}
	if err := otherStore.save(); err != nil {
		t.Fatalf("save failed: %v", err)
	}

	if _, err := member.CreateBox(context.Background(), "theirs"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	boxes, err := member.ListBoxes(context.Background())
	if err != nil {
		t.Fatalf("ListBoxes failed: %v", err)
	}
	if len(boxes) != 1 || boxes[0].Name != "theirs" {
		t.Fatalf("got %v, want the box the caller owns", boxes)
	}

	// And the other side of it: the owner's list holds its own boxes
	// only, not the member's.
	boxes, err = owner.ListBoxes(context.Background())
	if err != nil {
		t.Fatalf("ListBoxes failed: %v", err)
	}
	if len(boxes) != 0 {
		t.Fatalf("got %v, want no boxes at all", boxes)
	}
}

// TestCreateBox_AnotherOneWithTheSameName is a name being a label.
//
// A name says which box a person means, and it does not have to be
// unique: two boxes of the same project may carry it, and then the id is
// what tells them apart.
func TestCreateBox_AnotherOneWithTheSameName(t *testing.T) {
	_, b := newTestBackend(t)

	first, err := b.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	second, err := b.CreateBox(context.Background(), "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	if first.ID == second.ID {
		t.Fatalf("the two boxes share the id %q", first.ID)
	}
	if first.Name != "web" || second.Name != "web" {
		t.Errorf("the boxes are named %q and %q, want both %q", first.Name, second.Name, "web")
	}

	boxes, err := b.ListBoxes(context.Background())
	if err != nil {
		t.Fatalf("ListBoxes failed: %v", err)
	}
	if len(boxes) != 2 {
		t.Fatalf("got %d boxes, want 2", len(boxes))
	}
}

// Gherkin scenario: 只列出自己拥有的沙箱 (features/box.feature)
func TestListBoxes_OnlyYourOwn(t *testing.T) {
	store, b := newTestBackend(t)

	if _, err := b.CreateBox(context.Background(), "mine"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	other := secondSystem(t, store, "tok_other")
	if _, err := other.CreateFleet(context.Background(), "theirs", api.FleetSettings{}); err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	if _, err := other.RegisterNode(context.Background(), fleetIDOf(t, other, "theirs"), "web-02", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	joinFleet(t, other, "theirs")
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

func TestListBoxes_AnEmptyListIsNotNil(t *testing.T) {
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

func TestEnsureProject_TheSameNameIsStillOneProject(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state.db"))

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

func TestProjectByID_OnlyTheRegisteredOnes(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state.db"))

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
