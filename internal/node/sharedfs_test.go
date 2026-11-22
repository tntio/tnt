package node

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDirIsShared_KnowsJuiceFS is the answer the platform asks for.
//
// The mount table is what the kernel wrote, and it is what the machine
// reads to find out where its fleet directory is.
func TestDirIsShared_KnowsJuiceFS(t *testing.T) {
	mounts := []byte(`25 30 0:23 / /proc rw,nosuid,nodev,noexec,relatime shared:5 - proc proc rw
29 25 0:24 / /sys rw,nosuid,nodev,noexec,relatime shared:7 - sysfs sysfs rw
30 25 0:25 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
41 30 0:52 / /mnt/jfs rw,nosuid,nodev,relatime shared:11 - fuse.juicefs juicefs rw,user_id=0,group_id=0
55 41 0:60 / /mnt/jfs/fleet rw,relatime shared:13 - fuse.juicefs juicefs rw
`)

	cases := []struct {
		path string
		want bool
	}{
		{"/mnt/jfs/fleet", true},
		{"/mnt/jfs/fleet/boxes", true},
		{"/mnt/jfs", true},
		{"/var/lib/tnt/fleet", false},
		{"/", false},
		{"/proc/1", false},
	}
	for _, c := range cases {
		if got := dirIsShared(c.path, mounts); got != c.want {
			t.Errorf("%s is on a shared filesystem: %v, want %v", c.path, got, c.want)
		}
	}
}

// TestDirIsShared_TheLongestMountWins is the rule that makes the answer
// right.
//
// A directory on a mounted disk is on that disk, whatever the root
// filesystem is.
func TestDirIsShared_TheLongestMountWins(t *testing.T) {
	mounts := []byte(`30 25 0:25 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
41 30 0:52 / /mnt/jfs rw,relatime shared:11 - fuse.juicefs juicefs rw
`)

	if !dirIsShared("/mnt/jfs/fleet", mounts) {
		t.Error("the directory under the JuiceFS mount was not seen as shared")
	}
	if dirIsShared("/mnt/other", mounts) {
		t.Error("the directory outside the JuiceFS mount was seen as shared")
	}
}

// TestDirIsShared_AMountWithASpaceInIt is a path like any other.
//
// The kernel escapes the spaces in the mount table, and the path has to
// be compared as it really is.
func TestDirIsShared_AMountWithASpaceInIt(t *testing.T) {
	mounts := []byte(`41 30 0:52 / /mnt/my\040jfs rw,relatime shared:11 - fuse.juicefs juicefs rw
`)

	if !dirIsShared("/mnt/my jfs/fleet", mounts) {
		t.Error("the directory under the escaped mount point was not seen as shared")
	}
}

// TestDirIsShared_AnUnreadableTableMeansNoMount is the safe answer.
//
// A machine that cannot read the mount table is taken to keep its
// directory on its own disk: that keeps the fleet to one machine, which
// is the answer that cannot lose a box's files.
func TestDirIsShared_AnUnreadableTableMeansNoMount(t *testing.T) {
	if dirIsShared("/mnt/jfs/fleet", []byte("this is not a mount table\n")) {
		t.Error("a mount table that makes no sense was read as shared")
	}
	if dirIsShared("", []byte("30 25 0:25 / / rw - ext4 /dev/sda1 rw\n")) {
		t.Error("an empty path was read as shared")
	}
}

// TestResolve_FollowsTheLink is the path the kernel knows.
//
// On many systems /mnt is a link to /var/mnt, and the mount table
// names the place as the kernel knows it. A path that does not follow
// the links would not be found on the mount at all — and the machine
// would say its boxes live on its own disk when they do not.
func TestResolve_FollowsTheLink(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatalf("make the directory: %v", err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("make the link: %v", err)
	}

	// The link resolves to the place it points at, the way the kernel
	// knows it.
	want := resolve(real)
	if got := resolve(link); got != want {
		t.Errorf("resolve(%q) = %q, want %q", link, got, want)
	}

	// A path that is not there yet: the links above it are still
	// followed.
	gone := filepath.Join(link, "fleet")
	if got := resolve(gone); got != filepath.Join(want, "fleet") {
		t.Errorf("resolve(%q) = %q, want %q", gone, got, filepath.Join(want, "fleet"))
	}
}

// TestDirIsShared_AMountUnderTheLink is the same thing, end to end.
//
// The mount table names the place the way the kernel knows it; the
// operator writes the path with the links in it. Both have to meet.
func TestDirIsShared_AMountUnderTheLink(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(real, "jfs"), 0o755); err != nil {
		t.Fatalf("make the directory: %v", err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("make the link: %v", err)
	}

	// The mount table names the place the way the kernel knows it.
	mounts := []byte("41 30 0:52 / " + filepath.Join(resolve(real), "jfs") + " rw,relatime shared:11 - fuse.juicefs juicefs rw\n")

	if !dirIsShared(filepath.Join(link, "jfs", "fleet"), mounts) {
		t.Error("the directory under the JuiceFS mount was not seen as shared")
	}
}
