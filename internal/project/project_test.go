package project

import (
	"os"
	"path/filepath"
	"testing"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	return &Store{
		ConfigPath: filepath.Join(dir, "config.json"),
		KeyDir:     filepath.Join(dir, "keys"),
	}
}

func Test第一个project成为当前的(t *testing.T) {
	store := newTestStore(t)

	if err := store.Put("web", Entry{ID: "prj_1"}); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	name, err := store.CurrentName()
	if err != nil {
		t.Fatalf("CurrentName failed: %v", err)
	}
	if name != "web" {
		t.Errorf("the current project is %q, want %q", name, "web")
	}
}

func Test再建一个不改当前的(t *testing.T) {
	store := newTestStore(t)

	if err := store.Put("web", Entry{ID: "prj_1"}); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	if err := store.Put("other", Entry{ID: "prj_2"}); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	name, _ := store.CurrentName()
	if name != "web" {
		t.Errorf("the current project is %q, want %q", name, "web")
	}

	// Use is what switches.
	if err := store.Use("other"); err != nil {
		t.Fatalf("Use failed: %v", err)
	}
	name, _ = store.CurrentName()
	if name != "other" {
		t.Errorf("the current project is %q, want %q", name, "other")
	}
}

func Test切换到不存在的project(t *testing.T) {
	store := newTestStore(t)
	if err := store.Use("nope"); err == nil {
		t.Error("switching to a project that is not there should have failed")
	}
}

func Test忘掉一个project(t *testing.T) {
	store := newTestStore(t)

	if err := store.Put("web", Entry{ID: "prj_1"}); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	if err := store.Put("other", Entry{ID: "prj_2"}); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	if err := store.Forget("other"); err != nil {
		t.Fatalf("Forget failed: %v", err)
	}
	if _, err := store.Entry("other"); err == nil {
		t.Error("the project is still there")
	}
	// The current one is left alone.
	name, _ := store.CurrentName()
	if name != "web" {
		t.Errorf("the current project is %q, want %q", name, "web")
	}
}

func Test忘掉最后一个会清掉当前的(t *testing.T) {
	store := newTestStore(t)

	if err := store.Put("web", Entry{ID: "prj_1"}); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	if err := store.Forget("web"); err != nil {
		t.Fatalf("Forget failed: %v", err)
	}
	if _, err := store.Current(); err == nil {
		t.Error("there is still a current project")
	}
}

func Test钥匙文件是私密的(t *testing.T) {
	store := newTestStore(t)

	key := &Key{ID: "prj_1", PublicKey: "pub", PrivateKey: "priv"}
	if err := store.SaveKey("web", key); err != nil {
		t.Fatalf("SaveKey failed: %v", err)
	}

	info, err := os.Stat(store.keyPath("web"))
	if err != nil {
		t.Fatalf("stat the key file: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("the key file is %o, want 600", mode)
	}
}

func Test环境变量里的钥匙(t *testing.T) {
	store := newTestStore(t)

	// A key in the environment is an unattended run: no files, no home
	// directory.
	seed := "0nCCGI6zN38FBOFrzMKAr5XBnNsUDpxfLkfnLRMuNfk"
	t.Setenv("TNT_PROJECT_KEY", seed)
	t.Setenv("TNT_PROJECT_ID", "")

	cred, err := store.Select("")
	if err != nil {
		t.Fatalf("Select failed: %v", err)
	}
	if cred.Key.Seed() == nil {
		t.Fatal("the credential has no key")
	}
	if cred.ID == "" {
		t.Error("the credential has no id")
	}
}
