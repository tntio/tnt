package cli

import (
	"strings"
	"testing"
)

func TestBoxCreateFromCLIUsageAndHelp(t *testing.T) {
	t.Setenv("TNT_CONFIG_DIR", t.TempDir())
	t.Setenv("TNT_BLOCK_REPOSITORY", "")
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")

	code, out, errOut := runServerBlockCLI(t, "box", "create", "--help")
	if code != ExitOK {
		t.Fatalf("box create --help exit = %d, stderr=%q", code, errOut)
	}
	for _, want := range []string{"--block <block>", "--from <block>", "a public one", "--from defaults to rootfs"} {
		if !strings.Contains(out, want) {
			t.Errorf("box create help misses %q:\n%s", want, out)
		}
	}

	code, _, errOut = runServerBlockCLI(t, "box", "create", "web", "--block", "one", "--from", "two")
	if code != ExitUsage || !strings.Contains(errOut, "cannot be used together") {
		t.Fatalf("box create with both flags = %d, stderr=%q", code, errOut)
	}

	code, _, errOut = runServerBlockCLI(t, "box", "create", "web", "--from", "")
	if code != ExitUsage || !strings.Contains(errOut, "--from needs a block name") {
		t.Fatalf("box create with empty --from = %d, stderr=%q", code, errOut)
	}

	// --from is accepted by box create (it fails later only because this
	// test environment has no project to connect with).
	code, _, errOut = runServerBlockCLI(t, "box", "create", "web", "--from", "data")
	if code == ExitUsage || strings.Contains(errOut, "belongs to") {
		t.Fatalf("box create rejected --from: exit=%d stderr=%q", code, errOut)
	}
}

func TestBoxCreateFromCLIStillAllowedForBlockFork(t *testing.T) {
	t.Setenv("TNT_CONFIG_DIR", t.TempDir())

	code, _, errOut := runServerBlockCLI(t, "block", "fork", "child", "--from", "data")
	if code == ExitUsage || strings.Contains(errOut, "belongs to") {
		t.Fatalf("block fork rejected --from: exit=%d stderr=%q", code, errOut)
	}
}
