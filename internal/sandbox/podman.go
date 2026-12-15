package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// dialTimeout is how long the machine waits for the box to answer.
//
// The connection is made from inside the box, and the box is a machine:
// it may be busy, and the person waiting is a person.
const dialTimeout = 5 * time.Second

// stopGrace is how long a box is given to stop before it is killed.
//
// A box is a machine, and a machine is asked to stop before it is
// killed: the init gets the signal it understands, its services stop,
// and the machine shuts down. That takes a few seconds — an OpenRC
// shutdown stops the services one by one — so the grace is generous. A
// box that does not stop in time is killed: it is going away, and it is
// not worth holding the machine still for.
const stopGrace = "10"

// settleWait is how long a container is given to stay up before the
// machine calls it a failure.
//
// A container that is going to fall over falls over in a moment: the
// init is refused, or it is not there at all. One that is still running
// after that is up, however slow it was.
const settleWait = 2 * time.Second

// settleStep is how often the container is looked at while it settles.
const settleStep = 100 * time.Millisecond

// Options configures the podman sandbox.
type Options struct {
	// Binary is the podman CLI. Empty means DefaultBinary.
	Binary string

	// RootFS is the template rootfs every box is made from. It must
	// carry an init — see the package comment.
	RootFS string

	// Shell is the shell a command runs in inside a box. Empty means
	// DefaultShell.
	Shell string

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

	// runner runs a podman subcommand and returns what it said.
	//
	// It is the podman CLI itself. The tests put a stand-in in its
	// place, so the shapes the sandbox asks the runtime for can be
	// checked without a container runtime.
	runner func(ctx context.Context, args ...string) ([]byte, error)

	// execRunner runs a command in a container.
	//
	// It is the podman CLI as well, but it streams: the command's own
	// input and output are the session's. The tests put a stand-in in
	// its place, so the shape of the call can be checked without a
	// container runtime.
	execRunner func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error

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

	// id is the box's id, the way the platform names it.
	id string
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
	// pid is the container's process, as the runtime last said.
	pid int
	// netns is the network namespace that process was in.
	//
	// It goes with the process: it is what tells one process from
	// another, and a process that is gone has no namespace.
	netns string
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

	if opts.BoxesDir == "" {
		return nil, fmt.Errorf("the sandbox needs a directory to keep the boxes in")
	}
	// A rootfs template is optional: a box's root usually comes from its
	// root block, mounted at the box's boxes/<id>/rootfs path. When a
	// template directory is present, validate it here so a broken
	// template is reported before the machine tries to run a box.
	if opts.RootFS != "" {
		if _, err := os.Stat(opts.RootFS); err == nil {
			if err := checkInit(opts.RootFS); err != nil {
				return nil, err
			}
			if err := checkArch(opts.RootFS); err != nil {
				return nil, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("look at the rootfs %s: %w", opts.RootFS, err)
		}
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

// Ensure makes sure the box runs.
//
// The address it returns is the box's own address on the box's own
// network. Nothing is published and nothing is forwarded: the box is
// reached on that address, and what is inside the box is Dial's business.
func (m *Manager) Ensure(ctx context.Context, name string, port int) (string, error) {
	if err := checkPort(port); err != nil {
		return "", err
	}
	b := m.boxFor(name)

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := m.startLocked(ctx, b, name); err != nil {
		return "", err
	}

	return net.JoinHostPort(b.ip, strconv.Itoa(port)), nil
}

// Start makes sure the box runs, without asking where it is.
//
// It is what the platform asks for when a box is made: a new box is a
// machine that has to be booted, not one that is waiting for somebody to
// come.
func (m *Manager) Start(ctx context.Context, name string) error {
	b := m.boxFor(name)

	b.mu.Lock()
	defer b.mu.Unlock()

	return m.startLocked(ctx, b, name)
}

// StartRootfs runs a box over the root filesystem mounted for it — the
// block writer's mountpoint at boxes/<box>/rootfs.
func (m *Manager) StartRootfs(ctx context.Context, name, rootfs string) error {
	b := m.boxFor(name)

	b.mu.Lock()
	defer b.mu.Unlock()

	b.rootfs = rootfs
	return m.ensureContainer(ctx, b)
}

// startLocked makes the box's files and its container.
//
// The caller holds the box's lock.
func (m *Manager) startLocked(ctx context.Context, b *box, name string) error {
	// The box's files: the fleet's rootfs, made once and kept.
	if err := materialize(m.opts.RootFS, b.rootfs, m.logf); err != nil {
		return fmt.Errorf("make the rootfs for the box %q: %w", name, err)
	}

	return m.ensureContainer(ctx, b)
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
	// The container was restarted: it is another process now, and the one
	// the machine remembered is not this one's.
	b.pid, b.netns = 0, ""
}

// Remove stops the box and takes its files away.
//
// The container goes first. Its files are the container's rootfs: taking
// them away while it still runs would leave a machine with no
// filesystem, and that is worse than a machine that is still there.
//
// The box's network goes with it: a box that is deleted is not a box,
// and the machine keeps nothing of it.
func (m *Manager) Remove(ctx context.Context, name string) error {
	b := m.boxFor(name)

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := m.removeContainer(ctx, b.name); err != nil {
		return err
	}

	if err := m.removeNetwork(ctx, b.id); err != nil {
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
// The container stops and goes away: the box's files are where they are,
// and the next Ensure makes a new container over them — a fresh boot of
// the box's own rootfs.
//
// A box that is not there is already asleep.
func (m *Manager) Stop(ctx context.Context, name string) error {
	b := m.boxFor(name)

	b.mu.Lock()
	defer b.mu.Unlock()

	out, err := m.podman(ctx, "stop", "--time", stopGrace, b.name)
	switch {
	case err == nil:
		m.logf("stopped the box %s", b.name)
	case noSuchContainer(out):
		// The container is already gone — it was run with --rm, and
		// it went away by itself. The box is asleep.
	default:
		// A box is run with --rm, and its conmon takes the container
		// away while podman is still waiting to read the exit code:
		// podman then says "conmon exited prematurely, exit code could
		// not be retrieved" and exits 125 for a box that did stop.
		// The exit code is the runtime's bookkeeping. Whether the box
		// is still up is the machine's question, and the container is
		// what answers it.
		if down, known := m.boxIsDown(ctx, b); !known || !down {
			return fmt.Errorf("stop the box %q: %w: %s", name, err, strings.TrimSpace(string(out)))
		}
		m.logf("stopped the box %s — the runtime lost its exit code: %s",
			b.name, strings.TrimSpace(string(out)))
	}

	// A sleeping box leaves nothing behind on the machine. The runtime
	// has usually taken the container away already; this is the net
	// under it, for a container that was made without --rm.
	if err := m.removeContainer(ctx, b.name); err != nil {
		return err
	}

	// The box's network goes as well. The box is asleep, not gone: its
	// files are where they are, and the next boot makes a new network
	// of the same name for it. What a sleeping box holds is nothing —
	// a machine full of sleeping boxes holds no networks either.
	if err := m.removeNetwork(ctx, b.id); err != nil {
		return err
	}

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

// boxLabel is the label every container of a box carries.
//
// The container's name is derived from the box's and carries a hash of
// it, so the name cannot be read back. The label can: it is the box's id
// itself, and that is what the platform knows the box by.
const boxLabel = "tnt.box"

// networkLabel is the label every network of a box carries.
//
// It is the same key the containers use: a network belongs to a box the
// same way a container does, and the label is the box's id itself.
const networkLabel = boxLabel

// ensureNetwork makes sure the box's network is there.
//
// Every box has a network of its own. The machine makes one per box and
// puts the box on it: two boxes are then never neighbours, and one of
// them cannot reach the other — not even by taking the other's address.
//
// The network lives with the box: it is made when the box is booted and
// taken away when the box is put to sleep or deleted. A machine with a
// hundred sleeping boxes holds no networks at all.
func (m *Manager) ensureNetwork(ctx context.Context, b *box) error {
	name := NetworkName(b.id)

	out, err := m.podman(ctx, "network", "create",
		"--label", networkLabel+"="+b.id, name)
	if err != nil && !networkExists(out) {
		return fmt.Errorf("make the network %q for the box %q: %w: %s",
			name, b.id, err, strings.TrimSpace(string(out)))
	}

	// The network was already there: the box was here before, and it
	// wakes up on the same network, with the same address of its own.
	m.logf("the box %s has the network %s", b.id, name)
	return nil
}

// networkExists says whether the runtime refused because the network is
// already there.
//
// The network is made once and kept while the box lives, so the second
// time the box comes up the network is already waiting for it.
func networkExists(out []byte) bool {
	return strings.Contains(string(out), "already exists")
}

// removeNetwork takes a box's network away.
//
// A network that is not there is not an error: the box is gone, which
// is what was asked for. The containers on it go with it — the only
// container that was on it is the box's own, and it is taken away first.
func (m *Manager) removeNetwork(ctx context.Context, id string) error {
	name := NetworkName(id)

	out, err := m.podman(ctx, "network", "rm", "-f", name)
	if err == nil {
		m.logf("took the network %s away", name)
		return nil
	}

	// The network may already be gone — from an earlier attempt, or
	// from a machine that was restarted. That is not a failure.
	if strings.Contains(string(out), "not found") ||
		strings.Contains(string(out), "no such network") {
		return nil
	}
	return fmt.Errorf("take the network %s away: %w: %s", name, err, strings.TrimSpace(string(out)))
}

// Networks returns the networks the machine has for its boxes.
//
// The runtime is asked what it has, the way Running asks it: the
// machine's own picture is not the truth. Only the networks this
// machine made are reported — the label is what says so.
func (m *Manager) Networks(ctx context.Context) ([]string, error) {
	out, err := m.podman(ctx, "network", "ls", "--filter", "label="+networkLabel,
		"--format", "{{.Name}}")
	if err != nil {
		return nil, fmt.Errorf("ask the podman runtime what networks it has: %w: %s", err, strings.TrimSpace(string(out)))
	}

	networks := []string{}
	for _, line := range strings.Split(string(out), "\n") {
		name := strings.TrimSpace(line)
		if name == "" {
			continue
		}
		networks = append(networks, name)
	}
	return networks, nil
}

// Running asks the runtime which boxes are running.
//
// The runtime is the truth: a container that is up is a box that is
// running, whether or not this process started it. That is what makes a
// machine that restarted and came back without its containers say so —
// and a machine that kept its containers through a restart keep them.
//
// The runtime is asked for JSON, and not for a template: the ways of
// naming one label in a template differ between the versions of the
// runtime — one has the labels as a map of names and another has them as
// a list of "name=value" strings — and only the JSON says the same thing
// in both.
func (m *Manager) Running(ctx context.Context) ([]string, error) {
	out, err := m.podman(ctx, "ps",
		"--filter", "label="+boxLabel,
		"--format", "json")
	if err != nil {
		return nil, fmt.Errorf("ask the podman runtime what is running: %w: %s", err, strings.TrimSpace(string(out)))
	}

	boxes, err := runningBoxes(out)
	if err != nil {
		return nil, fmt.Errorf("read what the podman runtime says is running: %w", err)
	}
	return boxes, nil
}

// runningBoxes reads the ids of the boxes out of what the runtime says is
// running.
//
// The box's id is in the container's label: the runtime is asked for the
// containers that carry it, and the label is what says which box each of
// them is.
func runningBoxes(out []byte) ([]string, error) {
	var containers []struct {
		Labels map[string]string `json:"Labels"`
	}
	if err := json.Unmarshal(out, &containers); err != nil {
		return nil, err
	}

	boxes := []string{}
	seen := map[string]bool{}
	for _, container := range containers {
		id := strings.TrimSpace(container.Labels[boxLabel])
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		boxes = append(boxes, id)
	}
	return boxes, nil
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
		id:     name,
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
	running, ip, found := m.inspect(ctx, b)
	if found && running {
		b.remember(ip)
		return nil
	}

	// A container that is there but not running is one the runtime is
	// taking away: it was run with --rm, and --rm removes the container
	// when it exits. It is taken away now, so the name is free and the
	// box can be made again.
	//
	// A container that is not there at all is left alone: the runtime
	// could not be asked, and a box that might be running must not be
	// killed on a guess.
	if found {
		if err := m.removeContainer(ctx, b.name); err != nil {
			return err
		}
	}

	// A new container is a new process: the one the machine remembered is
	// not this one's.
	b.pid, b.netns = 0, ""

	// The box's network is made before the container is run: the
	// container is put on it, and it has to be there first.
	if err := m.ensureNetwork(ctx, b); err != nil {
		return err
	}

	address, err := m.start(ctx, b)
	if err != nil {
		return err
	}

	b.remember(address)
	m.logf("started the box %s", b.name)
	return nil
}

// start runs the box's container and returns the address it has.
//
// The box is run the way every box is run: with --rm, so nothing is left
// behind when the container exits. A box that is woken up is a new
// container over the same files — a fresh boot of the box's own rootfs,
// which is what waking a machine means.
//
// A container that does not stay up is run once more without --rm. The
// first one was taken away, and with it the reason it exited; the second
// one keeps what it said, so the reason is not lost.
func (m *Manager) start(ctx context.Context, b *box) (string, error) {
	// The box is run the way every box is run: with --rm, so nothing is
	// left behind when the container exits.
	address, err := m.run(ctx, b, true)
	if err == nil {
		return address, nil
	}

	// It did not come up. The runtime took the container away, and with
	// it the reason it exited — so the box is run once more, and this
	// time the container is kept. What it says is the reason.
	address, reason := m.run(ctx, b, false)
	if address == "" {
		return "", reason
	}

	// It came up this time: the first attempt failed for a reason that
	// is gone. That container was not made the way boxes are made, so it
	// is taken away and the box is made again.
	if err := m.removeContainer(ctx, b.name); err != nil {
		m.logf("could not take the container %s away: %v", b.name, err)
	}
	return m.run(ctx, b, true)
}

// run runs the box's container once.
//
// remove says whether the runtime takes the container away when it
// exits. A container that is kept can be read after it has fallen over,
// which is how the reason a box did not come up is found. The address
// is read after the start: it is not known before.
//
// A container that does not stay up is a failure. When the container was
// kept, the reason is in it — the exit code and what the box wrote
// before it fell over — and the container is taken away afterwards.
func (m *Manager) run(ctx context.Context, b *box, remove bool) (string, error) {
	cpus, memoryMiB := m.limits()
	argv := runArgv(b.id, b.name, b.rootfs, cpus, memoryMiB)
	if !remove {
		argv = runArgvKeep(b.id, b.name, b.rootfs, cpus, memoryMiB)
	}

	out, err := m.podman(ctx, argv...)
	if err != nil {
		// The name is taken. It may be a container that is up: the
		// box was started by somebody else, and it is the box we
		// want. Or it may be one that is not: the runtime is taking
		// it away, and the name will be free.
		if nameTaken(out) {
			running, ip, found := m.inspect(ctx, b)
			if found && running && ip != "" {
				// Somebody else started the box, and it is up.
				return ip, nil
			}
			if err := m.removeContainer(ctx, b.name); err != nil {
				return "", err
			}
			out, err = m.podman(ctx, argv...)
		}
		if err != nil {
			return "", fmt.Errorf("start the box %q: %w: %s", b.name, err, strings.TrimSpace(string(out)))
		}
	}

	running, ip, found := m.inspect(ctx, b)
	if found && running {
		return ip, nil
	}

	if remove {
		// The container is gone: the runtime took it away, and with
		// it the reason it exited.
		return "", fmt.Errorf("the box %q did not come up", b.name)
	}

	// The container is kept, so it can be read. It may need a moment to
	// fall over: a container that is going to fall over falls over in a
	// moment, and one that is still up after that is up.
	running, ip, found = m.settle(ctx, b)
	if found && running {
		return ip, nil
	}

	reason := m.containerSays(ctx, b.name)
	if err := m.removeContainer(ctx, b.name); err != nil {
		m.logf("could not take the container %s away: %v", b.name, err)
	}
	return "", fmt.Errorf("the box %q did not come up: %s", b.name, reason)
}

// settle waits a moment to see whether a container stays up.
//
// It is the answer to "did the box come up": a container that is going to
// fall over falls over in a moment, and one that is still running after
// that is up.
func (m *Manager) settle(ctx context.Context, b *box) (running bool, ip string, found bool) {
	deadline := time.Now().Add(settleWait)
	for {
		running, ip, found = m.inspect(ctx, b)
		if !found || !running || !time.Now().Before(deadline) {
			return running, ip, found
		}
		time.Sleep(settleStep)
	}
}

// containerSays reads what a container said before it went.
//
// It is the container's own output and its exit code: the two things
// that say why a box did not come up.
func (m *Manager) containerSays(ctx context.Context, name string) string {
	code := ""
	if out, err := m.podman(ctx, "inspect", name, "--format", "{{.State.ExitCode}}"); err == nil {
		code = strings.TrimSpace(string(out))
	}

	said := ""
	if out, err := m.podman(ctx, "logs", "--tail", "20", name); err == nil {
		said = strings.TrimSpace(string(out))
	}

	switch {
	case code != "" && said != "":
		return fmt.Sprintf("it exited with code %s and said: %s", code, said)
	case said != "":
		return fmt.Sprintf("it said: %s", said)
	case code != "":
		return fmt.Sprintf("it exited with code %s", code)
	}
	return "the runtime said nothing about it"
}

// nameTaken says whether the runtime refused a name because a container
// of that name is still there.
//
// It happens when a container is on its way out: the runtime has not
// finished taking it away, and the name it holds is not free yet.
func nameTaken(out []byte) bool {
	lower := strings.ToLower(string(out))
	return strings.Contains(lower, "already in use") ||
		strings.Contains(lower, "is being removed")
}

// noSuchContainer says whether the runtime answered that it does not
// have the container.
//
// The runtime says it in more than one way: `stop` has no such
// container, `inspect` has no such object, and both mean the same thing.
func noSuchContainer(out []byte) bool {
	said := strings.ToLower(string(out))
	return strings.Contains(said, "no such container") ||
		strings.Contains(said, "no such object")
}

// boxIsDown says whether the box's container is no longer running.
//
// It is what tells a stop that worked from one that failed, whatever the
// runtime said about the exit code: a container that is not there, or is
// there and not running, is a box that is asleep.
//
// known is false when the runtime could not be asked at all. The machine
// then has nothing better than the error it was given, and saying a box
// is asleep on a guess is worse than saying the stop failed.
func (m *Manager) boxIsDown(ctx context.Context, b *box) (down, known bool) {
	out, err := m.podman(ctx, "inspect", b.name, "--format", "{{.State.Running}}")
	switch {
	case err == nil:
		// The answer is the first fact asked for: a template may ask
		// for more than one, and they are separated by a bar.
		running := strings.TrimSpace(strings.SplitN(string(out), "|", 2)[0])
		return running != "true", true
	case noSuchContainer(out):
		// The runtime does not have the container at all: it is down.
		return true, true
	default:
		return false, false
	}
}

// inspect asks the runtime about the container.
//
// found is false when there is no such container, or when the runtime
// could not be asked at all.
func (m *Manager) inspect(ctx context.Context, b *box) (running bool, ip string, found bool) {
	// The two facts are separated by a bar, not by a space: a container
	// that is stopped has no address, and a space would leave one field
	// where two were expected — the container would look like it was
	// never there, and the machine would try to make it again.
	//
	// The address is asked for on the box's own network: a container
	// that is on a network of its own has no address at the top level,
	// and the runtime keeps it in the network's own entry.
	out, err := m.podman(ctx, "inspect", b.name, "--format",
		"{{.State.Running}}|"+inspectAddress(NetworkName(b.id)))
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
// which is what was asked for. Neither is a container the runtime is
// taking away by itself — that is what --rm does.
func (m *Manager) removeContainer(ctx context.Context, name string) error {
	out, err := m.podman(ctx, "rm", "-f", "-t", stopGrace, name)
	if err == nil {
		return nil
	}
	// The container may already be gone — from an earlier attempt, or
	// from a machine that was restarted, or because the runtime took it
	// away when it exited. That is not a failure.
	if noSuchContainer(out) || strings.Contains(string(out), "is being removed") {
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
// Dial opens a connection to a port of the box, from inside the box.
//
// The address is the one the client asked for, and it is resolved and
// connected from inside the box: the client's "127.0.0.1" is the box's
// 127.0.0.1, not the machine's.
//
// The connection is made in the box's own network namespace, which is
// where its loopback is. The machine's way in — the address Ensure
// returns — reaches the box's network, and not the box's loopback: a
// service that listens on 127.0.0.1 inside the box is invisible from out
// there. That is why the connection is made from in there.
//
// It is Coder's shape and Kubernetes' shape: the far side is the one that
// dials.
func (m *Manager) Dial(ctx context.Context, name string, host string, port int) (net.Conn, error) {
	if err := checkPort(port); err != nil {
		return nil, err
	}
	if strings.TrimSpace(host) == "" {
		host = "127.0.0.1"
	}

	b := m.boxFor(name)

	b.mu.Lock()
	if err := m.startLocked(ctx, b, name); err != nil {
		b.mu.Unlock()
		return nil, err
	}
	b.mu.Unlock()

	// A name is the box's to resolve: the machine's own resolver is not
	// reachable from inside the box, and the box's own names are the
	// box's business.
	if !isAddress(host) {
		resolved, err := m.resolve(ctx, b, host)
		if err != nil {
			return nil, err
		}
		host = resolved
	}

	path, err := m.namespace(ctx, b)
	if err != nil {
		return nil, err
	}

	return dialInNamespace(path, net.JoinHostPort(host, strconv.Itoa(port)), dialTimeout)
}

// namespace is the path of the box's network namespace.
//
// The container's process is the way in: the namespace it is in is the
// box's own, and the box's loopback is in it.
func (m *Manager) namespace(ctx context.Context, b *box) (string, error) {
	pid, err := m.pid(ctx, b)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("/proc/%d/ns/net", pid), nil
}

// pid is the container's process, as the runtime last said.
//
// The runtime is not asked for it every time: a tunnel opens a connection
// every now and then, and the runtime must not be run for each of them.
// The namespace the process was in is remembered with it, so a process
// that is gone — or one that the machine has taken for another — is
// noticed and the runtime is asked again.
func (m *Manager) pid(ctx context.Context, b *box) (int, error) {
	b.mu.Lock()
	pid, netns := b.pid, b.netns
	b.mu.Unlock()

	if pid > 0 {
		if current, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", pid)); err == nil && current == netns {
			return pid, nil
		}
	}

	out, err := m.podman(ctx, "inspect", b.name, "--format", "{{.State.Pid}}")
	if err != nil {
		return 0, fmt.Errorf("the box %q does not say what its process is: %w: %s", b.name, err, strings.TrimSpace(string(out)))
	}
	pid, err = strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pid <= 0 {
		return 0, fmt.Errorf("the box %q says its process is %q", b.name, strings.TrimSpace(string(out)))
	}

	// The namespace goes with it: it is what tells one process from
	// another, and a process that is gone has no namespace.
	netns, _ = os.Readlink(fmt.Sprintf("/proc/%d/ns/net", pid))

	b.mu.Lock()
	b.pid, b.netns = pid, netns
	b.mu.Unlock()

	return pid, nil
}

// resolve asks the box what a name means.
//
// The box's own resolver answers: the machine's resolver is not reachable
// from inside the box, and a name the box knows is the box's business.
func (m *Manager) resolve(ctx context.Context, b *box, host string) (string, error) {
	out, err := m.capture(ctx, b, "getent", "hosts", host)
	if err == nil {
		for _, line := range strings.Split(out, "\n") {
			fields := strings.Fields(line)
			if len(fields) > 0 && isAddress(fields[0]) {
				return fields[0], nil
			}
		}
	}

	return "", fmt.Errorf("the box %q does not know %q", b.name, host)
}

// isAddress says whether a word is an address, and not a name.
//
// It is what tells "127.0.0.1" from "localhost": the first is an address
// and is used as it is; the second is a name, and the box is the one that
// says what it means.
func isAddress(host string) bool {
	return net.ParseIP(host) != nil
}

func (m *Manager) podman(ctx context.Context, args ...string) ([]byte, error) {
	if m.runner != nil {
		return m.runner(ctx, args...)
	}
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

// runArgv assembles `podman run -d --rm …` for one box.
//
//   - `--name`: the container's name, derived from the box's.
//   - `--rm`: the runtime takes the container away when it exits. A box
//     that sleeps — or dies — leaves nothing behind on the machine, and
//     a box that is woken up is a new container over the same files: a
//     fresh boot of the box's own rootfs, which is what waking a
//     machine means.
//   - `--rootfs`: the box's own copy of the fleet's rootfs. The box has
//     no image: the rootfs *is* its filesystem.
//   - `--stop-signal`: the box is a machine, and a machine is asked to
//     stop before it is killed. The init is the one that gets the signal,
//     so the signal is the one that init understands (see StopSignal):
//     systemd's poweroff for a systemd box, SIGTERM for any other.
//   - `/sbin/init`: the container's first process — always the rootfs's
//     own init.
//
// `--network <the box's own network>` puts the box on a network of its
// own, where it has an address the machine can dial. Nothing is
// published, nothing is forwarded, and a port becomes reachable the
// moment it is asked for. And no other box is on that network: the
// boxes on this machine cannot reach each other.
//
// The container's PID namespace is never the host's: a rootfs that boots
// an init needs that init to be PID 1. The runtime is whatever podman is
// configured with; the sandbox does not pass --runtime.
func runArgv(id, name, rootfs string, cpus, memoryMiB int) []string {
	return runArgvWith(id, name, rootfs, cpus, memoryMiB, true)
}

// runArgvKeep assembles `podman run -d …` for one box, without --rm.
//
// It is for the one run that has to say why a box did not come up: a
// container that is kept can be read after it has fallen over.
func runArgvKeep(id, name, rootfs string, cpus, memoryMiB int) []string {
	return runArgvWith(id, name, rootfs, cpus, memoryMiB, false)
}

// runArgvWith assembles `podman run -d …` for one box.
//
// remove says whether the container is taken away when it exits.
func runArgvWith(id, name, rootfs string, cpus, memoryMiB int, remove bool) []string {
	args := []string{"run", "-d", "--name", name}
	if remove {
		args = append(args, "--rm")
	}
	if cpus > 0 {
		args = append(args, "--cpus="+strconv.Itoa(cpus))
	}
	if memoryMiB > 0 {
		args = append(args, "--memory="+strconv.Itoa(memoryMiB)+"m")
	}
	// The box's id is on the container: the machine asks the runtime
	// what it has running, and the answer has to name the boxes the
	// way the platform knows them.
	args = append(args, "--label", boxLabel+"="+id)
	args = append(args, "--network", NetworkName(id), "--stop-signal="+StopSignal(rootfs))
	args = append(args, "--rootfs", rootfs)
	return append(args, initBinary)
}

// hostArch is the architecture this machine runs on.
func hostArch() string {
	return runtime.GOARCH
}
