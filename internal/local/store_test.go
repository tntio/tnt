package local

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func newTestBackend(t *testing.T) (*Store, *Backend) {
	t.Helper()
	store := NewStore(filepath.Join(t.TempDir(), "state.json"))
	return store, NewBackend(store, "tok_abc")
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
	if box.State != "ready" {
		t.Errorf("State = %q, want %q", box.State, "ready")
	}
	if !strings.HasPrefix(box.ID, "box_") {
		t.Errorf("ID = %q, want it to start with box_", box.ID)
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
	if _, ok := fresh.BoxByName("tok_abc", "web"); !ok {
		t.Error("the box was not written to disk")
	}
}

func TestBoxByName_别的token看不到(t *testing.T) {
	store, b := newTestBackend(t)

	if _, err := b.CreateBox(context.Background(), "web"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	other := NewBackend(NewStore(store.path), "tok_other")
	if _, err := other.CreateBox(context.Background(), "mine"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	fresh := NewStore(store.path)
	if _, ok := fresh.BoxByName("tok_other", "web"); ok {
		t.Error("a box belongs to one user; another token must not see it")
	}
	if _, ok := fresh.BoxByName("tok_other", "mine"); !ok {
		t.Error("the owner should see its own box")
	}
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
		if boxes[i].State != "ready" {
			t.Errorf("box %q state = %q, want ready", boxes[i].Name, boxes[i].State)
		}
	}
}

func TestListBoxes_只列自己的(t *testing.T) {
	store, b := newTestBackend(t)

	if _, err := b.CreateBox(context.Background(), "mine"); err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}

	other := NewBackend(NewStore(store.path), "tok_other")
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
