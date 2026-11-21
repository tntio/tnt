package credential

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStore_SaveAndLoad(t *testing.T) {
	dir := t.TempDir()
	s := &Store{Path: filepath.Join(dir, "sub", "credentials.json")}

	if _, err := s.Load(); err != ErrNotFound {
		t.Errorf("Load before Save = %v, want ErrNotFound", err)
	}

	want := &Credential{Token: "tok_abc", Endpoint: "https://tnthub.com/api/v1"}
	if err := s.Save(want); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	got, err := s.Load()
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if got.Token != want.Token {
		t.Errorf("Token = %q, want %q", got.Token, want.Token)
	}
	if got.Endpoint != want.Endpoint {
		t.Errorf("Endpoint = %q, want %q", got.Endpoint, want.Endpoint)
	}
}

func TestStore_Save是0600(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "credentials.json")
	s := &Store{Path: path}

	if err := s.Save(&Credential{Token: "tok_abc"}); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat failed: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("permissions = %o, want 600", perm)
	}
}

func TestStore_Save拒绝空token(t *testing.T) {
	dir := t.TempDir()
	s := &Store{Path: filepath.Join(dir, "credentials.json")}

	if err := s.Save(&Credential{}); err == nil {
		t.Error("saving an empty token should have failed")
	}
	if err := s.Save(nil); err == nil {
		t.Error("saving nil should have failed")
	}
}

func TestStore_Clear(t *testing.T) {
	dir := t.TempDir()
	s := &Store{Path: filepath.Join(dir, "credentials.json")}

	if err := s.Save(&Credential{Token: "tok_abc"}); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	if err := s.Clear(); err != nil {
		t.Fatalf("Clear failed: %v", err)
	}
	if _, err := s.Load(); err != ErrNotFound {
		t.Errorf("Load after Clear = %v, want ErrNotFound", err)
	}

	// Clearing twice is not an error.
	if err := s.Clear(); err != nil {
		t.Errorf("second Clear failed: %v", err)
	}
}

func TestDefaultPath_认TNT_CONFIG_DIR(t *testing.T) {
	t.Setenv("TNT_CONFIG_DIR", "/tmp/tnt-test-config")
	got := DefaultPath()
	want := filepath.Join("/tmp/tnt-test-config", "credentials.json")
	if got != want {
		t.Errorf("DefaultPath = %q, want %q", got, want)
	}
}

func TestDefaultPath_认XDG_CONFIG_HOME(t *testing.T) {
	t.Setenv("TNT_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "/tmp/tnt-xdg")
	got := DefaultPath()
	want := filepath.Join("/tmp/tnt-xdg", "tnt", "credentials.json")
	if got != want {
		t.Errorf("DefaultPath = %q, want %q", got, want)
	}
}
