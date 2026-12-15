package cli

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"gitea.com/tnthub/tnt/internal/project"
)

func runServerBlockCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	env := &Env{
		Output:    "text",
		Store:     project.NewStore(),
		StatePath: filepath.Join(t.TempDir(), "state.db"),
		Stdin:     strings.NewReader(""),
		Stdout:    &out,
		Stderr:    &errOut,
	}
	code := Run(context.Background(), args, env)
	return code, out.String(), errOut.String()
}

func TestBlockImportCLIHelpAndUsage(t *testing.T) {
	t.Setenv("TNT_CONFIG_DIR", t.TempDir())
	t.Setenv("TNT_BLOCK_REPOSITORY", "")
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")

	code, out, errOut := runServerBlockCLI(t, "block", "--help")
	if code != ExitOK {
		t.Fatalf("block --help exit = %d, stderr=%q", code, errOut)
	}
	if !strings.Contains(out, "tnt block import") {
		t.Errorf("block help misses import:\n%s", out)
	}

	code, out, errOut = runServerBlockCLI(t, "block", "import", "--help")
	if code != ExitOK {
		t.Fatalf("block import --help exit = %d, stderr=%q", code, errOut)
	}
	for _, want := range []string{"tnt block import <block> <file>", "--force", "raw image", "tnt block export"} {
		if !strings.Contains(out, want) {
			t.Errorf("block import help misses %q:\n%s", want, out)
		}
	}

	code, _, errOut = runServerBlockCLI(t, "block", "import", "data")
	if code != ExitUsage || !strings.Contains(errOut, "usage: tnt block import") {
		t.Fatalf("block import with one arg = %d, stderr=%q", code, errOut)
	}

	code, _, errOut = runServerBlockCLI(t, "block", "import", "--size", "1G", "data", "archive.tar")
	if code != ExitUsage || !strings.Contains(errOut, "belongs to `tnt block create`") {
		t.Fatalf("block import with --size = %d, stderr=%q", code, errOut)
	}
}
