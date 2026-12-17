package cli

import (
	"strings"
	"testing"
)

func TestBlockResizeCLIHelpAndUsage(t *testing.T) {
	t.Setenv("TNT_CONFIG_DIR", t.TempDir())
	t.Setenv("TNT_BLOCK_REPOSITORY", "")
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")

	code, out, errOut := runServerBlockCLI(t, "block", "--help")
	if code != ExitOK {
		t.Fatalf("block --help exit = %d, stderr=%q", code, errOut)
	}
	if !strings.Contains(out, "tnt block resize") {
		t.Errorf("block help misses resize:\n%s", out)
	}

	code, out, errOut = runServerBlockCLI(t, "block", "resize", "--help")
	if code != ExitOK {
		t.Fatalf("block resize --help exit = %d, stderr=%q", code, errOut)
	}
	for _, want := range []string{"tnt block resize <block> --size <size>", "--size", "Shrinking"} {
		if !strings.Contains(out, want) {
			t.Errorf("block resize help misses %q:\n%s", want, out)
		}
	}

	code, _, errOut = runServerBlockCLI(t, "block", "resize")
	if code != ExitUsage || !strings.Contains(errOut, "expected exactly one block name") {
		t.Fatalf("block resize without args = %d, stderr=%q", code, errOut)
	}

	code, _, errOut = runServerBlockCLI(t, "block", "resize", "data")
	if code != ExitUsage || !strings.Contains(errOut, "--size is required") {
		t.Fatalf("block resize without size = %d, stderr=%q", code, errOut)
	}

	code, _, errOut = runServerBlockCLI(t, "block", "resize", "data", "--size", "huge")
	if code != ExitUsage || !strings.Contains(errOut, "invalid size") {
		t.Fatalf("block resize with invalid size = %d, stderr=%q", code, errOut)
	}

	code, _, errOut = runServerBlockCLI(t, "block", "resize", "data", "--size", "10G", "--fs", "ext4")
	if code != ExitUsage || !strings.Contains(errOut, "belongs to `tnt block create`") {
		t.Fatalf("block resize with --fs = %d, stderr=%q", code, errOut)
	}

	// --size is accepted by resize (the command then fails only because
	// this test environment has no project to connect with).
	code, _, errOut = runServerBlockCLI(t, "block", "resize", "data", "--size", "10G")
	if code == ExitUsage || strings.Contains(errOut, "belongs to") {
		t.Fatalf("block resize rejected --size: exit=%d stderr=%q", code, errOut)
	}
}
