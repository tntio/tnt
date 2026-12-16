package platform

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveStateDSN(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "state-dsn")
	if err := os.WriteFile(file, []byte("root:pw@tcp(127.0.0.1:4000)/tnt\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got, err := ResolveStateDSN("@" + file); err != nil || got != "root:pw@tcp(127.0.0.1:4000)/tnt" {
		t.Fatalf("ResolveStateDSN(@file) = %q, %v", got, err)
	}
	if _, err := ResolveStateDSN("@" + filepath.Join(dir, "missing")); err == nil {
		t.Fatal("ResolveStateDSN(missing) succeeded")
	}

	t.Setenv("TNT_STATE_DSN", "")
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	if got, err := ResolveStateDSN(""); err != nil || got != "root:pw@tcp(127.0.0.1:4000)/tnt" {
		t.Fatalf("ResolveStateDSN from credential = %q, %v", got, err)
	}
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	if got, err := ResolveStateDSN(""); err != nil || got != defaultStateDSN {
		t.Fatalf("ResolveStateDSN default = %q, %v", got, err)
	}
}
