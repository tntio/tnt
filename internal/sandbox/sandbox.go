// Package sandbox runs the workload a box carries.
//
// A box is a container on the machine that holds it. The machine
// materializes the fleet's rootfs for the box, starts it, and says how to
// reach the box's ports.
//
// **The box's first process is the rootfs's own init.** /sbin/init runs as
// PID 1, always. A rootfs without one is refused: there is no second shape
// of box, and a container whose PID 1 is a sleep is not a machine — it is
// a process pretending to be one.
//
// **How the machine reaches a box.** The container is on a network of its
// own and has an address on it, and the machine dials that address
// directly. Nothing is published, nothing is forwarded, and no host port
// is spent: a port becomes reachable the moment the client asks for it,
// and the container does not change when it does.
//
// **Every box has a network of its own.** The machine makes one network
// per box and puts the box on it, so two boxes are never neighbours: one
// of them cannot reach the other, not even by taking the other's
// address. The network lives with the box: it goes when the box is put
// to sleep or deleted, so the machine keeps nothing of a box that is
// not running.
//
// **The machine keeps no containers.** The container is run with --rm, so
// the runtime takes it away when it exits: a box that sleeps — or that
// dies — leaves nothing behind, and a box that is woken up is a new
// container over the same files. A fresh boot of the box's own rootfs is
// what waking a machine means.
//
// That is what a rootful podman on Linux does, and it is the only shape
// this sandbox has. A rootless runtime cannot be reached that way — its
// network lives in a namespace of its own — so the sandbox refuses one
// rather than pretend.
package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
)

// Sandbox is the machine's half of a box.
//
// It is what the node talks to when the platform asks for a box's port to
// be reachable: the sandbox makes the box runnable and says where to reach
// it.
type Sandbox interface {
	// Ensure makes sure the box runs and returns the address it has on
	// its own network.
	//
	// It is the box's address and not the machine's: the machine is not
	// on the box's network. What a client reaches *inside* the box is
	// Dial's business — the box is the one that goes there.
	Ensure(ctx context.Context, box string, port int) (string, error)

	// Dial opens a connection to a port of the box, from inside the box.
	//
	// The address is the one the client asked for, and it is resolved and
	// connected from inside the box: the client's "127.0.0.1" is the box's
	// 127.0.0.1, not the machine's. The machine cannot reach it any other
	// way — the box has a network of its own, and what is on its loopback
	// is not on the machine's.
	//
	// It is Coder's shape and Kubernetes' shape: the far side is the one
	// that dials.
	Dial(ctx context.Context, box string, host string, port int) (net.Conn, error)

	// Start makes sure the box runs, without asking where it is.
	//
	// It is what the platform asks for when a box is made: a new box is
	// not asleep, it is a machine that has to be booted. No port is
	// named, because nothing is being published yet.
	Start(ctx context.Context, box string) error

	// Refresh forgets what the machine knows about a box, so that the next
	// Ensure looks at the runtime again.
	//
	// It is what happens when the address the machine had stopped
	// working: the box was restarted, and it has another address now.
	Refresh(box string)

	// Remove stops the box and takes its files away.
	Remove(ctx context.Context, box string) error

	// Stop puts the box to sleep.
	//
	// The container stops and goes away, and the box's files stay: the
	// box is asleep, not gone. The next Ensure makes a new container
	// over the same files.
	Stop(ctx context.Context, box string) error

	// SetLimits says how much of the machine each box may use.
	//
	// The fleet says how big its boxes are, and the machine tells the
	// runtime. Zero leaves it to the runtime.
	SetLimits(cpus, memoryMiB int)

	// Running returns the boxes the machine has running.
	//
	// It is the machine's own answer, and it is the truth: the runtime
	// is asked what it has, not what the machine remembers. The platform
	// checks its own picture against it, so a box the machine does not
	// have is a box that is not running — whatever the platform thought.
	Running(ctx context.Context) ([]string, error)

	// Networks returns the networks the machine has for its boxes.
	//
	// It is the machine's own answer, the way Running is: the runtime is
	// asked what it has, not what the machine remembers. A box that is
	// not in the answer has no network of its own — it was taken away
	// with the box.
	Networks(ctx context.Context) ([]string, error)

	// Exec runs a command inside a box.
	//
	// The box is woken up first if it is asleep: a command needs a
	// machine to run on. The streams are the command's own — what comes
	// in on stdin goes out on stdout and stderr as the command writes
	// it — and the number it returns is the command's exit status.
	//
	// This is how a person gets into a box: the machine runs the
	// command inside the box's container, so the box needs no sshd of
	// its own.
	Exec(ctx context.Context, box string, spec ExecSpec, stdin io.Reader, stdout, stderr io.Writer) (int, error)

	// Program returns the path of a program inside a box.
	//
	// It is the box's own program and not the machine's: the box is a
	// machine of its own, and what it has installed is its own
	// business.
	//
	// ErrNoProgram says the box has no such program.
	Program(ctx context.Context, box string, name string) (string, error)

	// AgentSocket makes a socket the box can reach, and returns the
	// listener and the path the socket has inside the box.
	//
	// The socket is on the machine's own filesystem, in the box's own
	// directory, so the box sees it too: a process inside the box that
	// talks to the path is talking to the machine. The path it is given
	// is the one *inside* the box — the machine's path is not of use to
	// anything that runs in the box.
	AgentSocket(ctx context.Context, box string) (net.Listener, string, error)

	// Socket makes a unix socket inside a box, at the path that was
	// asked for.
	//
	// The socket is in the box's own rootfs, so the box reaches it at
	// the path the caller gave: the machine's own path to it is longer,
	// and nothing that runs in the box can see that one.
	Socket(ctx context.Context, box string, path string) (net.Listener, error)

	// Network says what the machine and a box look like to each other.
	//
	// The box has an address of its own on the machine's network, and
	// the machine has an address the box reaches it at. A port that is
	// forwarded *to* a box is the box's own address; a port that is
	// forwarded *from* a box is the machine's.
	Network(ctx context.Context, box string) (*Network, error)
}

// Network is what the machine and a box look like to each other.
//
// It is the network the box is on: the box's own address on it, and the
// address the box reaches the machine at.
type Network struct {
	// Name is the network the box is on.
	//
	// Every box has a network of its own: the machine makes one for
	// each box and takes it away when the box is gone. Two boxes are
	// never on the same network, so one of them cannot reach the
	// other — not even by taking the other's address.
	Name string

	// Box is the box's own address on that network.
	Box string

	// Host is the address the box reaches the machine at: the
	// network's own gateway, and not the machine's loopback — the box
	// cannot reach that one.
	Host string
}

// ErrNoProgram says the box has no program by that name.
//
// A box is a machine of its own: it has what its rootfs has, and a
// program that was not installed is not there to be run.
var ErrNoProgram = errors.New("the box has no such program")

// ExecSpec says what to run inside a box.
type ExecSpec struct {
	// Command is the command line to run, the way a person would type
	// it. Empty means the box's login shell.
	Command string
	// Env are the environment variables the command gets.
	Env []string
	// TTY says whether the command wants a terminal.
	TTY bool
	// Term is the kind of terminal it wants, when it wants one.
	Term string
	// Width and Height are how big the terminal is.
	Width  int
	Height int
	// Workdir is where the command starts, inside the box.
	Workdir string
	// User is who the command runs as. Empty means the runtime's own
	// choice.
	//
	// It is a name or a number: a name is looked up in the box's own
	// /etc/passwd, and a number is taken as it is.
	User string
	// Shell is the shell the command runs in. Empty means the
	// sandbox's own default.
	Shell string
	// AgentSocket is the path, inside the box, of the socket that
	// leads to the client's ssh agent. Empty means there is no agent.
	AgentSocket string
	// Resize carries the new size of the terminal while the command
	// runs. It is nil when the command has no terminal.
	//
	// It is how the window follows: whoever holds the terminal changes
	// its size, and the command inside hears about it the way a
	// program at a keyboard does.
	Resize <-chan Window
}

// Window is the size of a terminal, in characters.
//
// It is what the person at the keyboard says about the window they are
// sitting in front of, and what the box is told: a program in the box
// lays its output out for a terminal of that size.
type Window struct {
	// Rows is the number of lines.
	Rows int
	// Cols is the number of columns.
	Cols int
}

// initBinary is the container's PID 1: the rootfs's own init.
const initBinary = "/sbin/init"

// containerPrefix is what every container this sandbox starts is called.
const containerPrefix = "tnt-"

// networkPrefix is what every network this sandbox makes is called.
const networkPrefix = "tnt-net-"

// containerName is the container's name for a box.
//
// The name is derived from the box's, and it carries a hash of it: two
// boxes whose names differ only in punctuation must not land on the same
// container.
func containerName(box string) string {
	return containerPrefix + sanitize(box) + "-" + shortHash(box)
}

// NetworkName is the name of the network a box has.
//
// Every box has a network of its own, and the name says which box it
// belongs to: it is derived from the box's id and carries a hash of it,
// so two boxes never share a network. The name cannot be read back to
// the box, the way the network's label can.
func NetworkName(box string) string {
	return networkPrefix + sanitize(box) + "-" + shortHash(box)
}

// boxDir is the directory a box keeps its files in.
//
// The name is sanitized for the filesystem, and it carries the same hash,
// so two boxes never share a directory.
func boxDir(box string) string {
	return sanitize(box) + "-" + shortHash(box)
}

// BoxRootfsPath returns the path a box's root filesystem lives at.
//
// A box whose root is a block has its filesystem mounted there; a box
// made from a template keeps its own copy there. Both use the same
// directory, so a box's files are always in one place under boxes/.
func BoxRootfsPath(boxesDir, box string) string {
	return filepath.Join(boxesDir, boxDir(box), "rootfs")
}

// sanitize replaces the characters a container name or a directory name
// cannot hold, keeping the result readable.
func sanitize(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	cleaned := strings.Trim(b.String(), "-.")
	if cleaned == "" {
		cleaned = "box"
	}
	return cleaned
}

// shortHash is a short, stable digest of a string.
//
// It is not a secret and does not have to be: it only has to tell two
// names apart.
func shortHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])[:8]
}

// checkPort refuses a port that is not a port.
func checkPort(port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("%d is not a port", port)
	}
	return nil
}
