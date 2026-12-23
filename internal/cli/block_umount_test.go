package cli

import (
	"strings"
	"testing"
)

func TestBlockUmountCLIHelpAndUsage(t *testing.T) {
	t.Setenv("TNT_CONFIG_DIR", t.TempDir())
	t.Setenv("TNT_BLOCK_REPOSITORY", "")
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")

	code, out, errOut := runServerBlockCLI(t, "block", "--help")
	if code != ExitOK {
		t.Fatalf("block --help exit = %d, stderr=%q", code, errOut)
	}
	if !strings.Contains(out, "tnt block umount") {
		t.Errorf("block help misses umount:\n%s", out)
	}

	code, out, errOut = runServerBlockCLI(t, "block", "umount", "--help")
	if code != ExitOK {
		t.Fatalf("block umount --help exit = %d, stderr=%q", code, errOut)
	}
	for _, want := range []string{"tnt block umount <mountpoint>", "--force", "mounted again"} {
		if !strings.Contains(out, want) {
			t.Errorf("block umount help misses %q:\n%s", want, out)
		}
	}

	code, _, errOut = runServerBlockCLI(t, "block", "umount")
	if code != ExitUsage || !strings.Contains(errOut, "expected exactly one mountpoint") {
		t.Fatalf("block umount with no argument = %d, stderr=%q", code, errOut)
	}

	code, _, errOut = runServerBlockCLI(t, "block", "umount", "/mnt/a", "/mnt/b")
	if code != ExitUsage || !strings.Contains(errOut, "expected exactly one mountpoint") {
		t.Fatalf("block umount with two arguments = %d, stderr=%q", code, errOut)
	}

	// --force is umount's own flag now: it must not be refused as another
	// command's. What the command then does depends on the host — outside
	// Linux it says it cannot mount at all, and on a Linux machine with root
	// it cleans up a directory nothing is mounted at.
	dir := t.TempDir()
	for _, args := range [][]string{
		{"block", "umount", dir, "--force"},
		{"block", "unmount", dir, "--force"},
		{"block", "--force", "umount", dir},
	} {
		code, _, errOut = runServerBlockCLI(t, args...)
		if code == ExitUsage {
			t.Fatalf("%v = usage error, stderr=%q", args, errOut)
		}
		for _, unwanted := range []string{"belongs to", "unknown flag"} {
			if strings.Contains(errOut, unwanted) {
				t.Fatalf("%v stderr says %q: %q", args, unwanted, errOut)
			}
		}
	}

	// The flags of other commands are still refused.
	code, _, errOut = runServerBlockCLI(t, "block", "umount", dir, "--size", "1G")
	if code != ExitUsage || !strings.Contains(errOut, "belongs to `tnt block create`") {
		t.Fatalf("block umount with --size = %d, stderr=%q", code, errOut)
	}
	code, _, errOut = runServerBlockCLI(t, "block", "umount", dir, "--read-only")
	if code != ExitUsage || !strings.Contains(errOut, "belongs to `tnt block mount`") {
		t.Fatalf("block umount with --read-only = %d, stderr=%q", code, errOut)
	}
}
