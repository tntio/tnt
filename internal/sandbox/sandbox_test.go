package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// tempRootfs makes a rootfs with an init in it.
//
// The init is a symlink to a busybox, the way a real one is: the box's
// first process is the rootfs's own /sbin/init, and it is a link into the
// guest.
func tempRootfs(t *testing.T, init bool) string {
	t.Helper()

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sbin"), 0o755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	// A file with the execute bits, so the copy has a mode to keep.
	busybox := filepath.Join(dir, "bin", "busybox")
	if err := os.WriteFile(busybox, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if init {
		if err := os.Symlink("/bin/busybox", filepath.Join(dir, "sbin", "init")); err != nil {
			t.Fatalf("Symlink failed: %v", err)
		}
	}
	return dir
}

// Gherkin scenario: 没有 init 的 rootfs 不能开机群节点 (features/sandbox.feature)
func TestCheckInit_ARootfsWithoutInitIsRefused(t *testing.T) {
	dir := tempRootfs(t, false)

	err := checkInit(dir)
	if err == nil {
		t.Fatal("a rootfs without an init should have been refused")
	}
	if !strings.Contains(err.Error(), "/sbin/init") {
		t.Errorf("the error does not say what is missing: %v", err)
	}
}

func TestCheckInit_ARootfsWithInitIsFine(t *testing.T) {
	dir := tempRootfs(t, true)

	if err := checkInit(dir); err != nil {
		t.Fatalf("checkInit failed: %v", err)
	}
}

// tempSystemdRootfs makes a rootfs whose init is systemd.
//
// Ubuntu and Debian link /sbin/init to /lib/systemd/systemd, the way this
// one does.
func tempSystemdRootfs(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sbin"), 0o755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "lib", "systemd"), 0o755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lib", "systemd", "systemd"), []byte{0x7f, 'E', 'L', 'F'}, 0o755); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if err := os.Symlink("/lib/systemd/systemd", filepath.Join(dir, "sbin", "init")); err != nil {
		t.Fatalf("Symlink failed: %v", err)
	}
	return dir
}

// Gherkin scenario: 停箱子用箱子 init 认的关机信号 (features/sandbox.feature)
//
// systemd treats SIGTERM as "reexec myself", so a systemd box that is
// asked to stop with SIGTERM never powers off: it waits out the grace and
// is killed. SIGRTMIN+4 is systemd's own poweroff.
func TestStopSignal_ASystemdBoxIsToldToPowerOff(t *testing.T) {
	dir := tempSystemdRootfs(t)

	if got := StopSignal(dir); got != systemdPoweroff {
		t.Errorf("the box is stopped with %q, want %q", got, systemdPoweroff)
	}
}

// Gherkin scenario: 停箱子用箱子 init 认的关机信号 (features/sandbox.feature)
//
// The other inits tnt has seen — OpenRC, busybox — shut down on SIGTERM.
func TestStopSignal_AnyOtherInitIsAskedWithSIGTERM(t *testing.T) {
	dir := tempRootfs(t, true) // /sbin/init -> /bin/busybox

	if got := StopSignal(dir); got != "SIGTERM" {
		t.Errorf("the box is stopped with %q, want SIGTERM", got)
	}
}

func TestRootfsArch_KnowsTheLinkInTheImage(t *testing.T) {
	dir := tempRootfs(t, true)

	// The init is a script here, not an ELF binary: there is no
	// architecture to report, and saying so is better than guessing.
	arch, err := rootfsArch(dir)
	if err != nil {
		t.Fatalf("rootfsArch failed: %v", err)
	}
	if arch != "" {
		t.Errorf("arch = %q, want nothing for a script", arch)
	}
}

func TestMaterialize_CopiesOnlyOnce(t *testing.T) {
	template := tempRootfs(t, true)
	boxes := t.TempDir()
	dest := filepath.Join(boxes, "web", "rootfs")

	if err := materialize(template, dest, nil); err != nil {
		t.Fatalf("materialize failed: %v", err)
	}

	// The link is the link: the box's init has to be the same symlink
	// pointing at the same busybox.
	link, err := os.Readlink(filepath.Join(dest, "sbin", "init"))
	if err != nil {
		t.Fatalf("the init is not a symlink: %v", err)
	}
	if link != "/bin/busybox" {
		t.Errorf("the init points at %q, want %q", link, "/bin/busybox")
	}

	// The mode is kept: a busybox without the execute bits cannot boot.
	info, err := os.Stat(filepath.Join(dest, "bin", "busybox"))
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("the mode is %v, want the execute bits kept", info.Mode().Perm())
	}

	// The box's own files are its own: a second materialization leaves
	// them alone.
	marker := filepath.Join(dest, "mine")
	if err := os.WriteFile(marker, []byte("hello"), 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if err := materialize(template, dest, nil); err != nil {
		t.Fatalf("the second materialize failed: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the box's own file is gone: %v", err)
	}
}

func TestMaterialize_TheCopyIsWhole(t *testing.T) {
	template := tempRootfs(t, true)
	if err := os.MkdirAll(filepath.Join(template, "etc", "apk"), 0o755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(template, "etc", "apk", "installed"), []byte("busybox\n"), 0o644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	dest := filepath.Join(t.TempDir(), "rootfs")
	if err := materialize(template, dest, nil); err != nil {
		t.Fatalf("materialize failed: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dest, "etc", "apk", "installed"))
	if err != nil {
		t.Fatalf("the file did not come across: %v", err)
	}
	if string(raw) != "busybox\n" {
		t.Errorf("the file says %q", raw)
	}
}

func TestRunArgv_TheFirstProcessIsTheRootfsInit(t *testing.T) {
	argv := runArgv("box_1234abcd", "tnt-web-1234abcd", "/srv/tnt/boxes/web/rootfs", 2, 512)

	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "--rootfs /srv/tnt/boxes/web/rootfs") {
		t.Errorf("the rootfs is not in the command: %s", joined)
	}
	if !strings.HasSuffix(joined, " "+initBinary) {
		t.Errorf("the command does not end with the init: %s", joined)
	}
	if !strings.Contains(joined, "--network "+NetworkName("box_1234abcd")) {
		t.Errorf("the box is not on a network of its own: %s", joined)
	}
	// A box is a machine: it is asked to stop before it is killed, with
	// the signal its init understands. There is no systemd in this
	// rootfs, so the request is SIGTERM.
	if !strings.Contains(joined, "--stop-signal=SIGTERM") {
		t.Errorf("the box is not asked to stop: %s", joined)
	}
	if !strings.Contains(joined, "--cpus=2") || !strings.Contains(joined, "--memory=512m") {
		t.Errorf("the limits are not in the command: %s", joined)
	}
	// A box that stops leaves nothing behind: the runtime takes the
	// container away when it exits.
	if !strings.Contains(joined, "--rm") {
		t.Errorf("the container would stay behind: %s", joined)
	}
}

// Gherkin scenario: 停箱子用箱子 init 认的关机信号 (features/sandbox.feature)
func TestRunArgv_TheStopSignalIsTheInitsToUnderstand(t *testing.T) {
	dir := tempSystemdRootfs(t)
	argv := runArgv("box_1234abcd", "tnt-web-1234abcd", dir, 2, 512)

	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "--stop-signal="+systemdPoweroff) {
		t.Errorf("the systemd box is not told to power off: %s", joined)
	}
}

// TestRunArgvKeep_TheContainerIsKeptToBeRead is the one run that keeps
// the container.
//
// A container that is run with --rm is taken away when it exits, and with
// it the reason it exited. The run that finds out why a box did not come
// up keeps the container, so what it said can still be read.
func TestRunArgvKeep_TheContainerIsKeptToBeRead(t *testing.T) {
	argv := runArgvKeep("box_1234abcd", "tnt-web-1234abcd", "/srv/tnt/boxes/web/rootfs", 2, 512)

	joined := strings.Join(argv, " ")
	if strings.Contains(joined, "--rm") {
		t.Errorf("the container would be taken away before it could be read: %s", joined)
	}
	if !strings.HasSuffix(joined, " "+initBinary) {
		t.Errorf("the command does not end with the init: %s", joined)
	}
}

// TestNameTaken_TheNameIsTaken is the runtime refusing a name.
//
// It happens when a container is on its way out: the runtime has not
// finished taking it away, and the name it holds is not free yet.
func TestNameTaken_TheNameIsTaken(t *testing.T) {
	cases := []struct {
		out  string
		want bool
	}{
		{"Error: creating container storage: the container name \"web\" is already in use", true},
		{"Error: container web is being removed", true},
		{"Error: exec container process `/sbin/init`: Permission denied", false},
		{"", false},
	}
	for _, c := range cases {
		if got := nameTaken([]byte(c.out)); got != c.want {
			t.Errorf("nameTaken(%q) = %v, want %v", c.out, got, c.want)
		}
	}
}

func TestContainerName_TwoBoxesAreNotOneContainer(t *testing.T) {
	first := containerName("web")
	second := containerName("web-2")

	if first == second {
		t.Errorf("two boxes share the container name %q", first)
	}
	if !strings.HasPrefix(first, containerPrefix) {
		t.Errorf("the name %q does not start with %q", first, containerPrefix)
	}
	// The name has to survive podman: no spaces, no slashes.
	if strings.ContainsAny(first, " /\\") {
		t.Errorf("the name %q is not usable", first)
	}
}

func TestStub_TheStandInAnswers(t *testing.T) {
	stub := NewStub()
	defer stub.Close()

	address, err := stub.Ensure(context.Background(), "web", 8080)
	if err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}
	if !strings.HasPrefix(address, "127.0.0.1:") {
		t.Errorf("the address %q is not on the loopback", address)
	}

	// The same box and port give the same address: the stand-in is
	// standing in for a box, and a box does not move.
	again, err := stub.Ensure(context.Background(), "web", 8080)
	if err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}
	if again != address {
		t.Errorf("the address moved: %q then %q", address, again)
	}

	// A removed box is gone.
	if err := stub.Remove(context.Background(), "web"); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}
}

func TestHostArch_TheArchOfThisMachine(t *testing.T) {
	if hostArch() != runtime.GOARCH {
		t.Errorf("hostArch = %q, want %q", hostArch(), runtime.GOARCH)
	}
}

// TestStub_EveryBoxHasItsOwnNetwork is the stand-in's networks.
//
// The stand-in has no network to speak of — the box and the machine are
// both on the loopback — but every box has a network of its own, the
// way it has one on a real machine. And a box that is deleted takes its
// network with it.
func TestStub_EveryBoxHasItsOwnNetwork(t *testing.T) {
	stub := NewStub()
	defer stub.Close()

	first, err := stub.Network(context.Background(), "web")
	if err != nil {
		t.Fatalf("Network failed: %v", err)
	}
	second, err := stub.Network(context.Background(), "api")
	if err != nil {
		t.Fatalf("Network failed: %v", err)
	}

	if first.Name != NetworkName("web") {
		t.Errorf("the box is on the network %q, want its own %q", first.Name, NetworkName("web"))
	}
	if first.Name == second.Name {
		t.Errorf("the two boxes are on the same network %q", first.Name)
	}

	// The machine's answer: the networks it has.
	networks, err := stub.Networks(context.Background())
	if err != nil {
		t.Fatalf("Networks failed: %v", err)
	}
	if len(networks) != 2 {
		t.Errorf("the machine has %v, want a network for each box", networks)
	}

	// A box that is deleted takes its network with it.
	if err := stub.Remove(context.Background(), "web"); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}
	networks, err = stub.Networks(context.Background())
	if err != nil {
		t.Fatalf("Networks failed: %v", err)
	}
	if len(networks) != 1 || networks[0] != NetworkName("api") {
		t.Errorf("the machine has %v, want only the network of the box that is left", networks)
	}
}
