package blockwriter

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testMountInfo = `21 27 0:20 / /sys rw,nosuid,nodev,noexec,relatime shared:7 - sysfs sysfs rw
22 27 0:5 / /dev rw,nosuid shared:2 - devtmpfs devtmpfs rw,size=4096k
30 21 259:0 / /mnt/data rw,noatime - ext4 /dev/nbd0 rw
31 30 0:44 / /mnt/data/inner rw - tmpfs tmpfs rw
32 21 8:1 / /mnt/other\040dir rw - ext4 /dev/sda1 rw
33 21 259:1 / /mnt/data2 rw - xfs /dev/nbd1 rw
`

func TestParseMountInfo(t *testing.T) {
	entries := parseMountInfo([]byte(testMountInfo))
	if len(entries) != 6 {
		t.Fatalf("parsed %d mounts, want 6: %+v", len(entries), entries)
	}
	byPoint := map[string]mountEntry{}
	for _, e := range entries {
		byPoint[e.mountpoint] = e
	}
	data, ok := byPoint["/mnt/data"]
	if !ok {
		t.Fatalf("no mount at /mnt/data: %+v", entries)
	}
	if data.source != "/dev/nbd0" || data.fstype != "ext4" {
		t.Errorf("/mnt/data = %+v, want ext4 on /dev/nbd0", data)
	}
	if _, ok := byPoint["/mnt/other dir"]; !ok {
		t.Errorf("the escaped space was not decoded: %+v", entries)
	}
	if e := byPoint["/sys"]; e.fstype != "sysfs" {
		t.Errorf("/sys fstype = %q, want sysfs", e.fstype)
	}
}

func TestParseMountInfoSkipsJunk(t *testing.T) {
	entries := parseMountInfo([]byte("\nnot a mount line\n1 2 3:4 / /mnt rw - \n"))
	if len(entries) != 0 {
		t.Fatalf("parsed %d mounts from junk, want 0: %+v", len(entries), entries)
	}
}

func TestMountsUnderIsDeepestFirst(t *testing.T) {
	entries := parseMountInfo([]byte(testMountInfo))

	got := mountsUnder(entries, "/mnt/data")
	if len(got) != 2 {
		t.Fatalf("mounts under /mnt/data = %+v, want 2", got)
	}
	if got[0].mountpoint != "/mnt/data/inner" || got[1].mountpoint != "/mnt/data" {
		t.Errorf("order = %q, %q; want the child before its parent", got[0].mountpoint, got[1].mountpoint)
	}

	if got := mountsUnder(entries, "/mnt"); len(got) != 4 {
		t.Fatalf("mounts under /mnt = %d, want 4: %+v", len(got), got)
	}
	// /mnt/data2 is a sibling of /mnt/data, not a child of it.
	if got := mountsUnder(entries, "/mnt/data"); len(got) != 2 {
		t.Errorf("mounts under /mnt/data = %d, want 2", len(got))
	}
	if got := mountsUnder(entries, "/nowhere"); len(got) != 0 {
		t.Errorf("mounts under /nowhere = %+v, want none", got)
	}
}

func TestIsLayerTempFile(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	for path, want := range map[string]bool{
		filepath.Join(tmp, "tnt-block-123456"):   true,
		filepath.Join(tmp, "tnt-block-abc.0"):    true,
		filepath.Join(tmp, "other-file"):         false,
		filepath.Join(tmp, "sub", "tnt-block-1"): false,
		"/somewhere/else/tnt-block-1":            false,
		"":                                       false,
	} {
		if got := isLayerTempFile(path); got != want {
			t.Errorf("isLayerTempFile(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestIsLayerDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	dir := filepath.Join(tmp, "tnt-block-abc123")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("make the layer dir: %v", err)
	}
	file := filepath.Join(tmp, "tnt-block-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatalf("make a file: %v", err)
	}
	nested := filepath.Join(tmp, "sub", "tnt-block-nested")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatalf("make a nested dir: %v", err)
	}

	for path, want := range map[string]bool{
		dir:                         true,
		file:                        false, // a file, not a directory
		nested:                      false, // not directly in the temporary directory
		filepath.Join(tmp, "other"): false,
		"":                          false,
	} {
		if got := isLayerDir(path); got != want {
			t.Errorf("isLayerDir(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestMountStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	st := mountState{
		Mountpoint: "/mnt/data",
		BlockID:    "blk_1",
		BlockName:  "data",
		FS:         "ext4",
		Size:       "10G",
		Writer:     "client_ab12",
		PID:        4242,
		Device:     "/dev/nbd3",
		Layers:     []string{"/tmp/tnt-block-1"},
		Socket:     "/run/tnt/block-mounts/x.sock",
		Log:        "/run/tnt/block-mounts/x.sock.log",
		StartedAt:  "2026-12-23T10:00:00Z",
	}
	if err := writeMountState(path, st); err != nil {
		t.Fatalf("writeMountState: %v", err)
	}
	got, err := readMountState(path)
	if err != nil {
		t.Fatalf("readMountState: %v", err)
	}
	if got.Mountpoint != st.Mountpoint || got.BlockID != st.BlockID || got.Writer != st.Writer ||
		got.PID != st.PID || got.Device != st.Device || len(got.Layers) != 1 || got.ReadOnly {
		t.Fatalf("state round trip = %+v, want %+v", got, st)
	}

	// Writing again replaces the file and leaves no temporary file behind.
	st.Device = "/dev/nbd4"
	if err := writeMountState(path, st); err != nil {
		t.Fatalf("writeMountState again: %v", err)
	}
	got, err = readMountState(path)
	if err != nil {
		t.Fatalf("readMountState again: %v", err)
	}
	if got.Device != "/dev/nbd4" {
		t.Errorf("device = %q, want /dev/nbd4", got.Device)
	}
	names, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read the state directory: %v", err)
	}
	if len(names) != 1 || names[0].Name() != "state.json" {
		t.Errorf("state directory holds %v, want only state.json", names)
	}

	if _, err := readMountState(filepath.Join(dir, "missing.json")); !os.IsNotExist(err) {
		t.Errorf("readMountState of a missing file = %v, want a not-exist error", err)
	}
}

func TestRegistryPathsShareOneName(t *testing.T) {
	sock := socketPathFor("/mnt/data")
	if !strings.HasPrefix(sock, mountRegistryDir+"/") || !strings.HasSuffix(sock, ".sock") {
		t.Fatalf("socket path = %q", sock)
	}
	if got := MountLogPath("/mnt/data"); got != sock+".log" {
		t.Errorf("log path = %q, want %q", got, sock+".log")
	}
	if got := statePathFor("/mnt/data"); got != sock+".json" {
		t.Errorf("state path = %q, want %q", got, sock+".json")
	}
	if socketPathFor("/mnt/data/") != sock {
		t.Errorf("a trailing slash changed the socket path")
	}
}

func TestForceReportTiers(t *testing.T) {
	rep := &ForceReport{Mountpoint: "/mnt/data"}
	rep.Nice("socket", false, "kept")
	if !rep.Clean() {
		t.Errorf("a step that only tidies up must not make the mount unclean: %+v", rep)
	}
	if len(rep.Steps) != 1 || rep.Steps[0].Tier != ForceTierNice {
		t.Fatalf("steps = %+v, want one nice step", rep.Steps)
	}

	rep.Must("daemon", true, "stopped")
	if !rep.Clean() {
		t.Errorf("a must step that got done must not make the mount unclean: %+v", rep)
	}
	rep.Must("mount", false, "/mnt/data is still mounted")
	if rep.Clean() {
		t.Errorf("a must step that did not get done must make the mount unclean: %+v", rep)
	}
	if len(rep.Left) != 1 || !strings.Contains(rep.Left[0], "still mounted") {
		t.Errorf("left = %v, want the mount that stayed", rep.Left)
	}
}
