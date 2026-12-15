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

func TestServerBlockCLIHelpFlagsAndUsage(t *testing.T) {
	t.Setenv("TNT_CONFIG_DIR", t.TempDir())
	t.Setenv("TNT_BLOCK_REPOSITORY", "")
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")

	code, out, errOut := runServerBlockCLI(t, "server", "block", "--help")
	if code != ExitOK {
		t.Fatalf("server block --help exit = %d, stderr=%q", code, errOut)
	}
	for _, want := range []string{"fence", "audit", "recover", "--epoch"} {
		if !strings.Contains(out, want) {
			t.Errorf("server block help misses %q:\n%s", want, out)
		}
	}

	code, _, errOut = runServerBlockCLI(t, "server", "block")
	if code != ExitUsage || !strings.Contains(errOut, "expected a subcommand") {
		t.Fatalf("server block with no subcommand = %d, stderr=%q", code, errOut)
	}

	code, _, errOut = runServerBlockCLI(t, "server", "block", "fence")
	if code != ExitUsage || !strings.Contains(errOut, "--block-repository or TNT_BLOCK_REPOSITORY is required") {
		t.Fatalf("server block fence without repository = %d, stderr=%q", code, errOut)
	}

	code, _, errOut = runServerBlockCLI(t, "server", "block", "recover", "--epoch")
	if code != ExitUsage || !strings.Contains(errOut, "requires a value") {
		t.Fatalf("server block recover --epoch with no value = %d, stderr=%q", code, errOut)
	}

	t.Setenv("AWS_ACCESS_KEY_ID", "access")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	repo := "http://127.0.0.1:7070/blocks"

	code, _, errOut = runServerBlockCLI(t, "server", "block", "recover", "--block-repository", repo)
	if code != ExitUsage || !strings.Contains(errOut, "--epoch is required") {
		t.Fatalf("server block recover without epoch = %d, stderr=%q", code, errOut)
	}

	code, _, errOut = runServerBlockCLI(t, "server", "block", "recover", "--epoch", "ep_test", "extra", "--block-repository", repo)
	if code != ExitUsage || !strings.Contains(errOut, "unexpected arguments") {
		t.Fatalf("server block recover with extra arg = %d, stderr=%q", code, errOut)
	}

	code, _, errOut = runServerBlockCLI(t, "server", "block", "fence", "--epoch", "ep_test", "--block-repository", repo)
	if code != ExitUsage || !strings.Contains(errOut, "belongs to `tnt server block recover`") {
		t.Fatalf("server block fence with --epoch = %d, stderr=%q", code, errOut)
	}

	code, _, errOut = runServerBlockCLI(t, "server", "block", "nope", "--block-repository", repo)
	if code != ExitUsage || !strings.Contains(errOut, "unknown subcommand") {
		t.Fatalf("server block unknown subcommand = %d, stderr=%q", code, errOut)
	}
}
