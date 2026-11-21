package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"tnthub.com/tnt/internal/api"
)

func newTestBackend(t *testing.T) (*Store, *Backend) {
	t.Helper()
	store := NewStore(filepath.Join(t.TempDir(), "state.json"))
	backend := NewBackend(store, "tok_abc")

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

func TestCreateToken_生成新用户(t *testing.T) {
	_, b := newTestBackend(t)

	tok, err := b.CreateToken(context.Background())
	if err != nil {
		t.Fatalf("CreateToken failed: %v", err)
	}
	if !strings.HasPrefix(tok.Token, "tnt_") {
		t.Errorf("Token = %q, want it to start with tnt_", tok.Token)
	}
	// The login is the account running the process — what whoami prints.
	if tok.User.Login != currentUserName() {
		t.Errorf("Login = %q, want %q", tok.User.Login, currentUserName())
	}
	if !strings.HasSuffix(tok.User.Email, "@tnthub.local") {
		t.Errorf("Email = %q, want it to end with @tnthub.local", tok.User.Email)
	}
}

func TestCreateToken_两次调用是不同的账号(t *testing.T) {
	_, b := newTestBackend(t)

	first, err := b.CreateToken(context.Background())
	if err != nil {
		t.Fatalf("CreateToken failed: %v", err)
	}
	second, err := b.CreateToken(context.Background())
	if err != nil {
		t.Fatalf("CreateToken failed: %v", err)
	}

	if first.Token == second.Token {
		t.Error("two tokens should not be the same")
	}
	// Different tokens mean different accounts even though they share the
	// login name — that is what keeps their boxes apart.
	if first.User.ID == second.User.ID {
		t.Error("two tokens should mean two accounts")
	}
}

func TestWhoami_同一个token永远是同一个用户(t *testing.T) {
	store, b := newTestBackend(t)

	first, err := b.Whoami(context.Background())
	if err != nil {
		t.Fatalf("Whoami failed: %v", err)
	}

	// A second backend over the same file — as a separate process would.
	other := NewBackend(NewStore(store.path), "tok_abc")
	second, err := other.Whoami(context.Background())
	if err != nil {
		t.Fatalf("Whoami failed: %v", err)
	}

	if first.ID != second.ID {
		t.Errorf("the same token gave two users: %q and %q", first.ID, second.ID)
	}
	if first.Login != second.Login {
		t.Errorf("the same token gave two logins: %q and %q", first.Login, second.Login)
	}
}

func TestWhoami_不同token是不同用户(t *testing.T) {
	store, b := newTestBackend(t)

	first, err := b.Whoami(context.Background())
	if err != nil {
		t.Fatalf("Whoami failed: %v", err)
	}
	other := NewBackend(NewStore(store.path), "tok_other")
	second, err := other.Whoami(context.Background())
	if err != nil {
		t.Fatalf("Whoami failed: %v", err)
	}

	if first.ID == second.ID {
		t.Error("different tokens should mean different users")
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
	if box.State != api.BoxStateSuspend {
		t.Errorf("State = %q, want %q", box.State, api.BoxStateSuspend)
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
	if _, ok := fresh.BoxByOwner(mustUserID(t, store, "tok_abc"), "web"); !ok {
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
	if _, ok := fresh.BoxByOwner(mustUserID(t, store, "tok_other"), "web"); ok {
		t.Error("a box belongs to one user; another account must not see it")
	}
	if _, ok := fresh.BoxByOwner(mustUserID(t, store, "tok_other"), "mine"); !ok {
		t.Error("the owner should see its own box")
	}
}

// mustUserID returns the account id behind a token.
func mustUserID(t *testing.T, store *Store, token string) string {
	t.Helper()
	user, err := store.EnsureUserForToken(token)
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	return user.ID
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
		if boxes[i].State != api.BoxStateSuspend {
			t.Errorf("box %q state = %q, want suspend", boxes[i].Name, boxes[i].State)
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

func TestEnsureUserForToken(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state.json"))

	first, err := store.EnsureUserForToken("tok_abc")
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	if first.ID == "" {
		t.Error("the user has no id")
	}
	if first.Token != "tok_abc" {
		t.Errorf("Token = %q, want %q", first.Token, "tok_abc")
	}

	// The same token names the same account, every time.
	second, err := store.EnsureUserForToken("tok_abc")
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	if second.ID != first.ID {
		t.Errorf("the same token gave two ids: %q and %q", first.ID, second.ID)
	}

	// A different token is a different account.
	other, err := store.EnsureUserForToken("tok_other")
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	if other.ID == first.ID {
		t.Error("two tokens should not share an account")
	}
}

func TestUserByToken_只认签发过的(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "state.json"))

	if _, err := store.EnsureUserForToken("tok_abc"); err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}

	if _, ok := store.UserByToken("tok_abc"); !ok {
		t.Error("the token was issued, it should be known")
	}
	if _, ok := store.UserByToken("never_issued"); ok {
		t.Error("a token the platform never issued must not be known")
	}
	if _, ok := store.UserByToken(""); ok {
		t.Error("an empty token must not be known")
	}
}
