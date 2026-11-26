package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// TestPodman_SaysWhyTheBoxDidNotComeUp is the reason a box did not come up.
//
// The container is run with --rm, so the runtime takes it away when it
// exits — and with it the reason. The machine runs the box once more
// without --rm, so what the box said is still there to be read, and that
// is what the operator is told.
func TestPodman_SaysWhyTheBoxDidNotComeUp(t *testing.T) {
	fake := &fakePodman{dies: true}
	manager := newFakeManager(t, fake)

	_, err := manager.Ensure(context.Background(), "web", 22)
	if err == nil {
		t.Fatal("the box came up, but the runtime never made it")
	}
	if !strings.Contains(err.Error(), "did not come up") {
		t.Errorf("the error does not say the box did not come up: %v", err)
	}
	if !strings.Contains(err.Error(), "the box cannot boot") {
		t.Errorf("the error does not say what the box said: %v", err)
	}
	if !strings.Contains(err.Error(), "code 1") {
		t.Errorf("the error does not say what the box exited with: %v", err)
	}

	// The first run is the way boxes are run: with --rm, so nothing is
	// left behind on the machine.
	if len(fake.starts) < 1 {
		t.Fatalf("the box was never run: %v", fake.calls)
	}
	if !hasFlag(fake.starts[0], "--rm") {
		t.Errorf("the box was not run with --rm: %s", strings.Join(fake.starts[0], " "))
	}

	// The second run keeps the container: that is where the reason is.
	if len(fake.starts) < 2 {
		t.Fatalf("the box was not run again to find out why: %v", fake.calls)
	}
	if hasFlag(fake.starts[1], "--rm") {
		t.Errorf("the run that looks for the reason took the container away: %s", strings.Join(fake.starts[1], " "))
	}

	// And the container of that second run is taken away afterwards: the
	// machine keeps nothing.
	if fake.there() {
		t.Error("the container was left behind")
	}
}

// TestPodman_NoContainerIsLeftBehind is the ordinary box.
//
// The container is run with --rm, so the runtime takes it away when it
// exits, and a box that sleeps leaves nothing behind on the machine.
func TestPodman_NoContainerIsLeftBehind(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	address, err := manager.Ensure(context.Background(), "web", 22)
	if err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}
	if address == "" {
		t.Fatal("the box has no address")
	}
	if len(fake.starts) != 1 {
		t.Fatalf("the box was run %d times, want 1", len(fake.starts))
	}
	if !hasFlag(fake.starts[0], "--rm") {
		t.Errorf("the box was not run with --rm: %s", strings.Join(fake.starts[0], " "))
	}
	if !fake.there() {
		t.Error("the box is not running")
	}

	// A box that goes to sleep leaves nothing behind.
	if err := manager.Stop(context.Background(), "web"); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if fake.there() {
		t.Error("the container was left behind")
	}
}

// TestPodman_AStopThatWorkedIsNotAnError is the runtime that lost the
// exit code.
//
// A box is run with --rm, and its conmon takes the container away as the
// box's init exits. Podman can lose that race: it says "conmon exited
// prematurely, exit code could not be retrieved" and exits 125 for a box
// that did stop. The box is what says whether it is asleep, so the
// machine asks the container instead of believing the exit code.
func TestPodman_AStopThatWorkedIsNotAnError(t *testing.T) {
	for _, leftover := range []bool{false, true} {
		name := "the container is gone"
		if leftover {
			name = "the container was left behind"
		}
		t.Run(name, func(t *testing.T) {
			fake := &fakePodman{lossyStop: true, stoppedLeftover: leftover}
			manager := newFakeManager(t, fake)

			if _, err := manager.Ensure(context.Background(), "web", 22); err != nil {
				t.Fatalf("Ensure failed: %v", err)
			}

			if err := manager.Stop(context.Background(), "web"); err != nil {
				t.Fatalf("Stop failed for a box that is down: %v", err)
			}

			// The machine keeps nothing of a sleeping box: no container,
			// no network.
			if fake.there() {
				t.Error("the container was left behind")
			}
			if removed := fake.removedNetworks(); len(removed) != 1 || removed[0] != NetworkName("web") {
				t.Errorf("the machine took %v away, want the box's own network", removed)
			}

			// The box is asleep, not gone: it wakes up again.
			if _, err := manager.Ensure(context.Background(), "web", 22); err != nil {
				t.Fatalf("the box did not wake up: %v", err)
			}
		})
	}
}

// TestPodman_AStopThatFailedIsAnError is the box that is still up.
//
// The runtime could not stop it, and it is running: the box is not
// asleep, and the machine says so instead of pretending it worked.
func TestPodman_AStopThatFailedIsAnError(t *testing.T) {
	fake := &fakePodman{stopFails: true}
	manager := newFakeManager(t, fake)

	if _, err := manager.Ensure(context.Background(), "web", 22); err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}

	err := manager.Stop(context.Background(), "web")
	if err == nil {
		t.Fatal("the box is still up, but the stop was not an error")
	}
	if !strings.Contains(err.Error(), "stop the box") {
		t.Errorf("the error does not say what failed: %v", err)
	}
	if !fake.there() {
		t.Error("the box is gone, but the stop said it failed")
	}
	if removed := fake.removedNetworks(); len(removed) != 0 {
		t.Errorf("the machine took the network of a box that is still up away: %v", removed)
	}
}

// TestPodman_EveryBoxGetsANetworkOfItsOwn is the isolation.
//
// The machine carries many boxes, and two boxes on one network would be
// neighbours: one of them could reach the other. So the machine makes a
// network per box and puts the box on it.
func TestPodman_EveryBoxGetsANetworkOfItsOwn(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	if _, err := manager.Ensure(context.Background(), "web", 22); err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}
	if _, err := manager.Ensure(context.Background(), "api", 22); err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}

	// A network was made for each box, and each one is the box's own.
	created := fake.createdNetworks()
	if len(created) != 2 {
		t.Fatalf("the machine made %d networks, want 2: %v", len(created), created)
	}
	if created[0] != NetworkName("web") || created[1] != NetworkName("api") {
		t.Errorf("the networks are %v, want one for each box", created)
	}

	// And each box is put on its own network.
	for i, box := range []string{"web", "api"} {
		if len(fake.starts) <= i {
			t.Fatalf("the box %q was never run: %v", box, fake.calls)
		}
		want := "--network " + NetworkName(box)
		if !strings.Contains(strings.Join(fake.starts[i], " "), want) {
			t.Errorf("the box %q is not on its own network: %s", box, strings.Join(fake.starts[i], " "))
		}
	}
}

// TestPodman_TheNameIsTakenByABoxThatIsUp is the box somebody else
// started.
//
// The machine looks at the runtime before it makes a box, and the box is
// not there. Then it tries to make it, and the runtime says the name is
// taken: somebody else started the box in between.
//
// The box that is up is the box the machine wanted. It does not make
// another one, and it does not take the running one away.
func TestPodman_TheNameIsTakenByABoxThatIsUp(t *testing.T) {
	fake := &fakePodman{taken: true}
	manager := newFakeManager(t, fake)

	if err := manager.Start(context.Background(), "web"); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// The box is the one that is up, and it has an address.
	address, err := manager.Ensure(context.Background(), "web", 22)
	if err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}
	if address == "" {
		t.Errorf("the box has no address")
	}

	// The machine tried once, and the running container is still there.
	if len(fake.starts) != 1 {
		t.Errorf("the machine ran the container %d times, want 1", len(fake.starts))
	}
	for name, up := range fake.containers {
		if !up {
			t.Errorf("the container %s was taken away", name)
		}
	}
}

// TestPodman_TheBoxIsDialedFromInside is the forwarded port.
//
// The box has a network of its own, and what is on its loopback is not on
// the machine's. So the machine asks the runtime where the box's process
// is, and goes into that process's network namespace to connect from
// there.
//
// It is Coder's shape and Kubernetes' shape: the far side is the one that
// dials.
func TestPodman_TheBoxIsDialedFromInside(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	// The connection cannot be made here: there is no container and no
	// namespace. What is checked is that the machine went looking for the
	// box's process — that is how it gets into the box's network.
	if _, err := manager.Dial(context.Background(), "web", "127.0.0.1", 8080); err == nil {
		t.Fatal("the connection was made, want it to fail: there is no box here")
	}

	if !fake.askedForTheProcess() {
		t.Errorf("the machine did not ask the runtime for the box's process: %v", fake.calls)
	}
}

// TestPodman_ANameIsTheBoxsToResolve is the name.
//
// The machine's own resolver is not reachable from inside the box, and the
// box's own names are the box's business. So the box is asked what a name
// means, and the machine uses the answer.
func TestPodman_ANameIsTheBoxsToResolve(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	asked := ""
	manager.execRunner = func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
		asked = strings.Join(argv, " ")
		fmt.Fprintln(stdout, "10.89.1.7    myapp")
		return nil
	}

	// The connection still cannot be made — there is no namespace here —
	// but the name was the box's to say.
	if _, err := manager.Dial(context.Background(), "web", "myapp", 8080); err == nil {
		t.Fatal("the connection was made, want it to fail: there is no box here")
	}

	if !strings.Contains(asked, "getent hosts myapp") {
		t.Errorf("the machine asked the box %q, want it to ask what the name means", asked)
	}
}

// TestPodman_TheNetworkGoesWithTheBox is the machine keeping nothing.
//
// A box that is deleted is not a box, and the network it was on goes
// with it: the machine does not fill up with the networks of boxes that
// are gone.
func TestPodman_TheNetworkGoesWithTheBox(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	if _, err := manager.Ensure(context.Background(), "web", 22); err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}

	if err := manager.Remove(context.Background(), "web"); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}

	removed := fake.removedNetworks()
	if len(removed) != 1 || removed[0] != NetworkName("web") {
		t.Errorf("the machine took %v away, want the box's own network", removed)
	}

	networks, err := manager.Networks(context.Background())
	if err != nil {
		t.Fatalf("Networks failed: %v", err)
	}
	if len(networks) != 0 {
		t.Errorf("the machine still has %v", networks)
	}
}

// TestPodman_ASleepingBoxLeavesNoNetwork is the box that is asleep.
//
// The box is asleep, not gone: its files are where they are, and the
// next boot makes a new network of the same name for it. What a
// sleeping box holds is nothing — a machine full of sleeping boxes
// holds no networks at all.
func TestPodman_ASleepingBoxLeavesNoNetwork(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	if _, err := manager.Ensure(context.Background(), "web", 22); err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}
	if err := manager.Stop(context.Background(), "web"); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}

	if removed := fake.removedNetworks(); len(removed) != 1 || removed[0] != NetworkName("web") {
		t.Errorf("the machine took %v away, want the network of the sleeping box", removed)
	}

	networks, err := manager.Networks(context.Background())
	if err != nil {
		t.Fatalf("Networks failed: %v", err)
	}
	if len(networks) != 0 {
		t.Errorf("the machine still has %v", networks)
	}
}

// newFakeManager returns a sandbox that asks a stand-in runtime.
func newFakeManager(t *testing.T, fake *fakePodman) *Manager {
	t.Helper()

	if fake.networks == nil {
		fake.networks = map[string]fakeNetwork{}
	}
	return &Manager{
		opts: Options{
			RootFS:   tempRootfs(t, true),
			BoxesDir: t.TempDir(),
		},
		binary: "podman",
		boxes:  map[string]*box{},
		runner: fake.run,
	}
}

// fakePodman is a runtime that is not a runtime.
//
// It answers what the sandbox asks and remembers what it was asked, so
// the shapes of the calls can be checked without a container runtime.
type fakePodman struct {
	mu sync.Mutex

	// dies says the box falls over right away: a container that was run
	// with --rm is taken away with it, and one that was run without is
	// there, stopped, with the reason in it.
	dies bool
	// taken says the runtime refuses to make the container: the name is
	// held by one that is already up. It is what a race looks like.
	taken bool
	// stopFails says the runtime could not stop the box, and the box is
	// still up.
	stopFails bool
	// lossyStop says the runtime lost the container's exit code while
	// stopping it: the box did stop, and the runtime says it did not.
	//
	// It is what --rm looks like: the container's conmon takes the
	// container away as the box's init exits, and podman cannot read the
	// exit code it is waiting for.
	lossyStop bool
	// stoppedLeftover says the lossy runtime left the container behind,
	// stopped, instead of taking it away with --rm.
	stoppedLeftover bool
	// pids holds the process of each container, by name.
	pids map[string]int
	// containers holds the containers the runtime has, by name: true
	// when the container is running, false when it is there but has
	// fallen over.
	containers map[string]bool
	// networksOf holds the network each container is on, by name.
	networksOf map[string]string
	// boxesOf holds the box each container is, by name: the label the
	// container carries is what says.
	boxesOf map[string]string
	// starts holds every run, in order.
	starts [][]string
	// calls holds every call, in order.
	calls [][]string
	// networks holds the networks the runtime has, by name.
	networks map[string]fakeNetwork
}

// fakeNetwork is a network of the fake runtime.
type fakeNetwork struct {
	// ip is the address a box on this network has.
	ip string
	// gateway is the address the box reaches the machine at.
	gateway string
}

// there says whether the runtime has a container at all.
func (f *fakePodman) there() bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.containers) > 0
}

// run answers one podman call.
func (f *fakePodman) run(ctx context.Context, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls = append(f.calls, args)

	if f.containers == nil {
		f.containers = map[string]bool{}
	}
	if f.networks == nil {
		f.networks = map[string]fakeNetwork{}
	}

	if len(args) == 0 {
		return nil, nil
	}

	switch args[0] {
	case "info":
		return []byte("false"), nil

	case "network":
		return f.network(args)

	case "run":
		f.starts = append(f.starts, args)
		name := containerArg(args)
		removed := hasFlag(args, "--rm")
		if f.networksOf == nil {
			f.networksOf = map[string]string{}
		}
		if f.boxesOf == nil {
			f.boxesOf = map[string]string{}
		}
		f.networksOf[name] = flagArg(args, "--network")
		f.boxesOf[name] = flagArg(args, "--label")
		if f.taken {
			// Somebody else started the box while the machine was
			// looking: the name is taken, and the container is up.
			f.containers[name] = true
			return []byte("Error: creating container storage: name is already in use"),
				errors.New("exit status 125")
		}
		switch {
		case !f.dies:
			f.containers[name] = true
		case removed:
			// The runtime took it away when it exited.
			delete(f.containers, name)
		default:
			// It is there, stopped, and it says why.
			f.containers[name] = false
		}
		return nil, nil

	case "inspect":
		format := ""
		for i, arg := range args {
			if arg == "--format" && i+1 < len(args) {
				format = args[i+1]
			}
		}
		up, ok := f.containers[args[1]]
		if !ok {
			return []byte(fmt.Sprintf("Error: no such object: %q", args[1])), errors.New("exit status 1")
		}
		if strings.Contains(format, "ExitCode") {
			return []byte("1"), nil
		}
		if strings.Contains(format, "State.Pid") {
			// The box's process: the machine goes into its network
			// namespace to reach what the box serves.
			return []byte(strconv.Itoa(f.pidOf(args[1]))), nil
		}
		if strings.Contains(format, "Gateway") {
			// The box's own address, and the address the box
			// reaches the machine at — both on the box's own network.
			if !up {
				return []byte("|"), nil
			}
			network, ok := f.networks[networkInFormat(format)]
			if !ok {
				return []byte("|"), nil
			}
			return []byte(network.ip + "|" + network.gateway), nil
		}
		// The address, and whether the container is up.
		ip := ""
		if up {
			ip = f.address(args[1], format)
		}
		if strings.Contains(format, "State.Running") {
			running := "false"
			if up {
				running = "true"
			}
			return []byte(running + "|" + ip), nil
		}
		return []byte(ip), nil

	case "ps":
		// The runtime is asked for JSON, and the labels are what say
		// which box a container is.
		boxes := []map[string]any{}
		for name, up := range f.containers {
			if !up {
				continue
			}
			boxes = append(boxes, map[string]any{
				"Id":     name,
				"Labels": map[string]string{boxLabel: f.boxOf(name)},
			})
		}
		out, err := json.Marshal(boxes)
		if err != nil {
			return nil, err
		}
		return out, nil

	case "logs":
		return []byte("the box cannot boot: this init gives up"), nil

	case "stop", "rm":
		name := args[len(args)-1]
		if args[0] == "stop" && f.stopFails {
			// The runtime could not stop the box, and the box is up.
			return []byte("Error: failed to stop the container"), errors.New("exit status 125")
		}
		if args[0] == "stop" && f.lossyStop {
			if f.stoppedLeftover {
				f.containers[name] = false
			} else {
				delete(f.containers, name)
			}
			return []byte("Error: container 0123456789ab conmon exited prematurely, " +
					"exit code could not be retrieved: conmon process killed"),
				errors.New("exit status 125")
		}
		delete(f.containers, name)
		return nil, nil
	}

	return nil, nil
}

// newNetwork is a network with an address of its own.
//
// The runtime hands out the first address that is free, the way the
// real one does: a box that comes back to a network it had before gets
// the address it had.
func (f *fakePodman) newNetwork() fakeNetwork {
	for n := 1; ; n++ {
		ip := fmt.Sprintf("10.89.%d.2", n)
		taken := false
		for _, network := range f.networks {
			if network.ip == ip {
				taken = true
			}
		}
		if taken {
			continue
		}
		return fakeNetwork{
			ip:      ip,
			gateway: fmt.Sprintf("10.89.%d.1", n),
		}
	}
}

// containerArg is the name a run gives its container.
func containerArg(args []string) string {
	for i, arg := range args {
		if arg == "--name" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// createdNetworks are the networks the runtime was asked to make.
func (f *fakePodman) createdNetworks() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	names := []string{}
	for _, call := range f.calls {
		if len(call) > 2 && call[0] == "network" && call[1] == "create" {
			names = append(names, call[len(call)-1])
		}
	}
	return names
}

// removedNetworks are the networks the runtime was asked to take away.
func (f *fakePodman) removedNetworks() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	names := []string{}
	for _, call := range f.calls {
		if len(call) > 2 && call[0] == "network" && call[1] == "rm" {
			names = append(names, call[len(call)-1])
		}
	}
	return names
}

// network answers the runtime's network commands.
//
// Every box gets a network of its own, with an address of its own: the
// fake keeps them apart, the way the real runtime does.
func (f *fakePodman) network(args []string) ([]byte, error) {
	switch args[1] {
	case "create":
		name := args[len(args)-1]
		if _, ok := f.networks[name]; ok {
			// The real runtime says so, and the machine takes it as
			// "the network is already there".
			return []byte(fmt.Sprintf("Error: netavark (exit code 1): network already exists %s", name)),
				errors.New("exit status 125")
		}
		f.networks[name] = f.newNetwork()
		return []byte(name), nil

	case "rm":
		name := args[len(args)-1]
		if _, ok := f.networks[name]; !ok {
			return []byte(fmt.Sprintf("Error: unable to find network with name or ID %s: network not found", name)), errors.New("exit status 1")
		}
		delete(f.networks, name)
		return []byte(name), nil

	case "ls":
		names := []string{}
		for name := range f.networks {
			names = append(names, name)
		}
		sort.Strings(names)
		return []byte(strings.Join(names, "\n")), nil
	}

	return nil, nil
}

// networkInFormat is the network an inspect template names.
func networkInFormat(format string) string {
	start := strings.Index(format, `"`)
	if start < 0 {
		return ""
	}
	rest := format[start+1:]
	end := strings.Index(rest, `"`)
	if end < 0 {
		return ""
	}
	return rest[:end]
}

// address is the address a container has, as the runtime says it.
//
// A container that is on a network of its own has no address at the top
// level: the runtime keeps it in the network's own entry, and a template
// that asks the top level is answered with nothing. A template that
// names the network is answered with the address of that network.
func (f *fakePodman) address(container, format string) string {
	name := networkInFormat(format)
	if name == "" {
		return ""
	}
	network, ok := f.networks[name]
	if !ok {
		return ""
	}
	return network.ip
}

// askedForTheProcess says whether the machine asked the runtime where the
// box's process is.
//
// It is how the machine gets into the box's network: the process is in
// the namespace the box's own services are in.
func (f *fakePodman) askedForTheProcess() bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, call := range f.calls {
		for _, arg := range call {
			if arg == "{{.State.Pid}}" {
				return true
			}
		}
	}
	return false
}

// pidOf is the process of a container.
// The stand-in has no processes: every container has one of its own, and
// it is not a real one. The machine only asks for it to know which
// network namespace to enter.
func (f *fakePodman) pidOf(container string) int {
	if f.pids == nil {
		f.pids = map[string]int{}
	}
	if pid, ok := f.pids[container]; ok {
		return pid
	}
	pid := 1000 + len(f.pids)
	f.pids[container] = pid
	return pid
}

// boxOf is the box a container is: the label it carries says.
func (f *fakePodman) boxOf(container string) string {
	label := f.boxesOf[container]
	if _, id, found := strings.Cut(label, "="); found {
		return id
	}
	return label
}

// flagArg is the value that follows a flag.
func flagArg(args []string, flag string) string {
	for i, arg := range args {
		if arg == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// hasFlag says whether the command has that flag.
func hasFlag(args []string, flag string) bool {
	for _, arg := range args {
		if arg == flag {
			return true
		}
	}
	return false
}
