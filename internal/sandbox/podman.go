package sandbox

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultBinary is the podman CLI looked up on PATH.
const DefaultBinary = "podman"

// livenessTTL is how long the machine believes what the runtime told it.
//
// A tunnel opens a connection every now and then, and the runtime must
// not be run for each of them.
const livenessTTL = 2 * time.Second

// stopGrace is how long a box is given to stop before it is killed.
//
// A box is a machine, and a machine is asked to stop before it is
// killed: the init gets the signal, its services stop, and the machine
// shuts down. That takes a few seconds — an OpenRC shutdown stops the
// services one by one — so the grace is generous. A box that does not
// stop in time is killed: it is going away, and it is not worth holding
// the machine still for.
const stopGrace = "10"

// Options configures the podman sandbox.
type Options struct {
	// Binary is the podman CLI. Empty means DefaultBinary.
	Binary string

	// RootFS is the template rootfs every box is made from. It must
	// carry an init — see the package comment.
	RootFS string

	// BoxesDir is where the boxes keep their files.
	BoxesDir string

	// CPUs and MemoryMiB are the container's limits. Zero leaves them to
	// podman.
	CPUs      int
	MemoryMiB int

	// Logf writes a line to the log. nil means no logging.
	Logf func(format string, args ...any)
}

// Manager runs boxes in podman containers.
type Manager struct {
	opts   Options
	binary string

	mu    sync.Mutex
	boxes map[string]*box

	// limitsMu guards the limits: the fleet says how big its boxes are
	// when the machine connects, and a box may be made at any time
	// after that.
	limitsMu sync.Mutex
}

// box is what the machine knows about one box.
type box struct {
	mu sync.Mutex

	// name is the container's name.
	name string
	// dir is the box's directory.
	dir string
	// rootfs is the box's own copy of the template.
	rootfs string

	// running says whether the container was up when it was last seen.
	running bool
	// ip is the address the container had when it was last seen.
	ip string
	// seen is when the runtime was last asked.
	seen time.Time
}

// New returns a sandbox that runs boxes in podman containers.
//
// It refuses a template rootfs without an init, a rootfs built for
// another machine, and a runtime that is not rootful: a fleet node runs
// boxes in containers on the machine it serves, and only a rootful podman
// can put them where the machine can reach them.
func New(ctx context.Context, opts Options) (*Manager, error) {
	opts.Binary = strings.TrimSpace(opts.Binary)
	if opts.Binary == "" {
		opts.Binary = DefaultBinary
	}
	opts.RootFS = strings.TrimSpace(opts.RootFS)
	opts.BoxesDir = strings.TrimSpace(opts.BoxesDir)

	if opts.RootFS == "" {
		return nil, fmt.Errorf("the sandbox needs a rootfs to make boxes from")
	}
	if opts.BoxesDir == "" {
		return nil, fmt.Errorf("the sandbox needs a directory to keep the boxes in")
	}
	// The rootfs is checked first: it is the thing the operator
	// prepared, and what is wrong with it is worth saying even on a
	// machine that could not run the boxes anyway.
	if err := checkInit(opts.RootFS); err != nil {
		return nil, err
	}
	if err := checkArch(opts.RootFS); err != nil {
		return nil, err
	}
	if runtime.GOOS != "linux" {
		return nil, fmt.Errorf("a fleet node runs its boxes in podman, and that needs Linux — this is %s", runtime.GOOS)
	}

	binary, err := exec.LookPath(opts.Binary)
	if err != nil {
		return nil, fmt.Errorf("the podman CLI %q is not on PATH: %w", opts.Binary, err)
	}

	m := &Manager{opts: opts, binary: binary, boxes: map[string]*box{}}

	rootless, err := m.rootless(ctx)
	if err != nil {
		return nil, err
	}
	if rootless {
		return nil, fmt.Errorf("the node needs a rootful podman — a rootless runtime keeps its network in a namespace of its own, and the machine cannot reach into it")
	}

	return m, nil
}

// Ensure makes sure the box runs and that its port can be reached.
//
// The address it returns is the box's own address on the runtime's
// bridge. Nothing is published and nothing is forwarded: the machine
// dials the box directly.
func (m *Manager) Ensure(ctx context.Context, name string, port int) (string, error) {
	if err := checkPort(port); err != nil {
		return "", err
	}
	b := m.boxFor(name)

	b.mu.Lock()
	defer b.mu.Unlock()

	// The box's files: the fleet's rootfs, made once and kept.
	if err := materialize(m.opts.RootFS, b.rootfs, m.logf); err != nil {
		return "", fmt.Errorf("make the rootfs for the box %q: %w", name, err)
	}

	if err := m.ensureContainer(ctx, b); err != nil {
		return "", err
	}

	return net.JoinHostPort(b.ip, strconv.Itoa(port)), nil
}

// Refresh forgets what the machine knows about a box, so that the next
// Ensure looks at the runtime again.
//
// It is what happens when the address the machine had stopped working:
// the box was restarted, and it has another address now.
func (m *Manager) Refresh(name string) {
	b := m.boxFor(name)

	b.mu.Lock()
	defer b.mu.Unlock()

	b.running = false
	b.seen = time.Time{}
}

// Remove stops the box and takes its files away.
//
// The container goes first. Its files are the container's rootfs: taking
// them away while it still runs would leave a machine with no
// filesystem, and that is worse than a machine that is still there.
func (m *Manager) Remove(ctx context.Context, name string) error {
	b := m.boxFor(name)

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := m.removeContainer(ctx, b.name); err != nil {
		return err
	}

	// The box's files go with it: a box that is deleted is not a box.
	if err := os.RemoveAll(b.dir); err != nil {
		return fmt.Errorf("take the files of the box %q away: %w", name, err)
	}

	b.running = false
	b.ip = ""
	b.seen = time.Time{}
	return nil
}

// Stop puts the box to sleep.
//
// The container stops and stays: the box's files are where they are, and
// the next Ensure starts the container again.
//
// A box that is not there is already asleep.
func (m *Manager) Stop(ctx context.Context, name string) error {
	b := m.boxFor(name)

	b.mu.Lock()
	defer b.mu.Unlock()

	out, err := m.podman(ctx, "stop", "--time", stopGrace, b.name)
	if err != nil {
		if strings.Contains(string(out), "no such container") {
			return nil
		}
		return fmt.Errorf("stop the box %q: %w: %s", name, err, strings.TrimSpace(string(out)))
	}

	m.logf("stopped the box %s", b.name)
	b.running = false
	b.ip = ""
	b.seen = time.Time{}
	return nil
}

// SetLimits says how much of the machine each box may use.
//
// The fleet says how big its boxes are, and the machine tells the
// runtime. Zero leaves it to the runtime.
func (m *Manager) SetLimits(cpus, memoryMiB int) {
	m.limitsMu.Lock()
	defer m.limitsMu.Unlock()

	m.opts.CPUs = cpus
	m.opts.MemoryMiB = memoryMiB
}

// limits returns how much of the machine each box may use.
func (m *Manager) limits() (int, int) {
	m.limitsMu.Lock()
	defer m.limitsMu.Unlock()

	return m.opts.CPUs, m.opts.MemoryMiB
}

// boxFor returns what the machine knows about a box, making it up if the
// box is new.
func (m *Manager) boxFor(name string) *box {
	m.mu.Lock()
	defer m.mu.Unlock()

	if b, ok := m.boxes[name]; ok {
		return b
	}
	dir := filepath.Join(m.opts.BoxesDir, boxDir(name))
	b := &box{
		name:   containerName(name),
		dir:    dir,
		rootfs: filepath.Join(dir, "rootfs"),
	}
	m.boxes[name] = b
	return b
}

// ensureContainer makes sure the box's container is up, and remembers the
// address it has.
func (m *Manager) ensureContainer(ctx context.Context, b *box) error {
	if b.alive() {
		return nil
	}

	// The runtime is asked what it knows: the container may be up from
	// before the node restarted, and it may have another address now.
	running, ip, found := m.inspect(ctx, b.name)
	if found && running {
		b.remember(ip)
		return nil
	}

	if found {
		// The container is there but stopped: start it again.
		if out, err := m.podman(ctx, "start", b.name); err != nil {
			return fmt.Errorf("start the box %q: %w: %s", b.name, err, strings.TrimSpace(string(out)))
		}
		m.logf("started the box %s again", b.name)
	} else {
		// It is not there: make it.
		cpus, memoryMiB := m.limits()
		if out, err := m.podman(ctx, runArgv(b.name, b.rootfs, cpus, memoryMiB)...); err != nil {
			return fmt.Errorf("start the box %q: %w: %s", b.name, err, strings.TrimSpace(string(out)))
		}
		m.logf("started the box %s", b.name)
	}

	// The address is read after the start: it is not known before.
	running, ip, found = m.inspect(ctx, b.name)
	if !found || !running {
		return fmt.Errorf("the box %q did not come up", b.name)
	}
	b.remember(ip)
	return nil
}

// inspect asks the runtime about the container.
//
// found is false when there is no such container, or when the runtime
// could not be asked at all.
func (m *Manager) inspect(ctx context.Context, name string) (running bool, ip string, found bool) {
	// The two facts are separated by a bar, not by a space: a container
	// that is stopped has no address, and a space would leave one field
	// where two were expected — the container would look like it was
	// never there, and the machine would try to make it again.
	out, err := m.podman(ctx, "inspect", name, "--format", "{{.State.Running}}|{{.NetworkSettings.IPAddress}}")
	if err != nil {
		return false, "", false
	}
	parts := strings.SplitN(strings.TrimSpace(string(out)), "|", 2)
	if len(parts) < 2 {
		return false, "", false
	}
	return parts[0] == "true", parts[1], true
}

// removeContainer takes a container away.
//
// It waits only a moment before it kills the box: a container whose
// first process is an init does not stop for a signal it has no
// handler for, and podman's own patience is ten seconds. A box that is
// being deleted is not worth ten seconds of the machine's time.
//
// A container that is already gone is not an error: the box is gone,
// which is what was asked for.
func (m *Manager) removeContainer(ctx context.Context, name string) error {
	out, err := m.podman(ctx, "rm", "-f", "-t", stopGrace, name)
	if err == nil {
		return nil
	}
	// The container may already be gone — from an earlier attempt, or
	// from a machine that was restarted. That is not a failure.
	if strings.Contains(string(out), "no such container") {
		return nil
	}
	return fmt.Errorf("take the container %s away: %w: %s", name, err, strings.TrimSpace(string(out)))
}

// rootless says whether the runtime is a rootless one.
func (m *Manager) rootless(ctx context.Context) (bool, error) {
	out, err := m.podman(ctx, "info", "--format", "{{.Host.Security.Rootless}}")
	if err != nil {
		return false, fmt.Errorf("ask the podman runtime what it is: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.EqualFold(strings.TrimSpace(string(out)), "true"), nil
}

// podman runs a podman subcommand and returns what it said.
func (m *Manager) podman(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, m.binary, args...)
	return cmd.CombinedOutput()
}

// logf writes one log line, if logging is on.
func (m *Manager) logf(format string, args ...any) {
	if m.opts.Logf != nil {
		m.opts.Logf(format, args...)
	}
}

// alive says whether the container is up, as far as the machine knows.
func (b *box) alive() bool {
	return b.running && time.Since(b.seen) < livenessTTL
}

// remember notes what the runtime said about the container.
func (b *box) remember(ip string) {
	b.running = true
	b.ip = ip
	b.seen = time.Now()
}

// runArgv assembles `podman run -d …` for one box.
//
//   - `--name`: the container's name, derived from the box's.
//   - `--rootfs`: the box's own copy of the fleet's rootfs. The box has
//     no image: the rootfs *is* its filesystem.
//   - `--stop-signal=SIGTERM`: the box is a machine, and a machine is
//     asked to stop before it is killed. The init is the one that gets
//     the signal, and it is the one that can shut the box's services
//     down.
//   - `/sbin/init`: the container's first process — always the rootfs's
//     own init.
//
// `--network bridge` puts the box on the runtime's bridge, where it has
// an address the machine can dial. Nothing is published, nothing is
// forwarded, and a port becomes reachable the moment it is asked for.
//
// The container's PID namespace is never the host's: a rootfs that boots
// an init needs that init to be PID 1. The runtime is whatever podman is
// configured with; the sandbox does not pass --runtime.
func runArgv(name, rootfs string, cpus, memoryMiB int) []string {
	args := []string{"run", "-d", "--name", name}
	if cpus > 0 {
		args = append(args, "--cpus="+strconv.Itoa(cpus))
	}
	if memoryMiB > 0 {
		args = append(args, "--memory="+strconv.Itoa(memoryMiB)+"m")
	}
	args = append(args, "--network", "bridge", "--stop-signal=SIGTERM")
	args = append(args, "--rootfs", rootfs)
	return append(args, initBinary)
}

// hostArch is the architecture this machine runs on.
func hostArch() string {
	return runtime.GOARCH
}
