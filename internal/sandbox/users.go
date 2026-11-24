package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// The box's own people and programs.
//
// A box is a machine of its own: it has its own users, its own
// programs and its own filesystem. The machine that carries it can ask
// what the box has, but it cannot answer for the box — a box that has
// no user called "alice" has no user called "alice", whatever the
// machine has.

// agentPaths are the paths the agent's socket is tried at, inside the
// box.
//
// The first one is the one a person would like to see. The second is
// shorter, and it is there for the boxes whose directory is so long
// that the machine's own path does not fit in a socket's address: a
// socket's path is a fixed-size field, and a long one is refused.
//
// Neither is under /run: the runtime mounts /run as a temporary
// filesystem of its own, and a socket written there is not one the box
// can reach.
var agentPaths = []string{
	"/var/lib/tnt/agent.sock",
	"/a.sock",
}

// AgentPath is where the socket is, inside the box.
//
// The machine's own path is of no use to anything that runs in the box:
// the box has its own filesystem, and this is the path in it.
const AgentPath = "/var/lib/tnt/agent.sock"

// User is a user of a box.
//
// It is what the box's own /etc/passwd says, and nothing more.
type User struct {
	// Name is the user's name.
	Name string
	// UID and GID are the numbers the runtime wants.
	UID string
	GID string
	// Shell is the user's own shell.
	Shell string
	// Home is where the user starts.
	Home string
}

// ErrNoUser says the box has no user by that name.
//
// It is not a failure of the box: a box is a machine with a handful of
// users on it, and a name that is not among them is simply not there.
var ErrNoUser = errors.New("the box has no such user")

// User returns the user a box knows by name.
//
// The name is the one on the SSH login, and it says which user the
// session runs as — never which box.
func (m *Manager) User(ctx context.Context, name, user string) (*User, error) {
	b := m.boxFor(name)

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := m.startLocked(ctx, b, name); err != nil {
		return nil, err
	}
	return m.userLocked(ctx, b, user)
}

// userLocked looks a user up in the box's own /etc/passwd.
//
// The caller holds the box's lock.
func (m *Manager) userLocked(ctx context.Context, b *box, name string) (*User, error) {
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("%w: the name is empty", ErrNoUser)
	}

	passwd, err := m.capture(ctx, b, "cat", "/etc/passwd")
	if err != nil {
		return nil, err
	}
	return lookupUser(passwd, name)
}

// lookupUser finds a user in the contents of a /etc/passwd.
//
// The file is the box's own, and it is the only truth about the box's
// people: the machine's own users are not the box's users.
func lookupUser(passwd, name string) (*User, error) {
	scanner := bufio.NewScanner(strings.NewReader(passwd))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		fields := strings.Split(line, ":")
		if len(fields) < 7 {
			continue
		}
		if fields[0] != name {
			continue
		}

		return &User{
			Name:  fields[0],
			UID:   fields[2],
			GID:   fields[3],
			Home:  fields[5],
			Shell: fields[6],
		}, nil
	}
	return nil, fmt.Errorf("%w: %q", ErrNoUser, name)
}

// findProgram is the shell's search for a program in a box.
//
// The name is the shell's first argument, so a name is only ever a name.
//
// The shell's PATH is asked first, and then the places a distribution
// keeps programs that are not meant to be called by name: sftp-server is
// in /usr/lib/openssh on Ubuntu and in /usr/libexec/openssh on Fedora,
// and it has never been on PATH — the box's own sshd names it by its
// full path for the same reason.
const findProgram = `
path=$(command -v "$1" 2>/dev/null) || path=
if [ -z "$path" ]; then
	for candidate in "/usr/lib/$1" "/usr/libexec/$1" "/usr/sbin/$1" /usr/lib/*/"$1" /usr/libexec/*/"$1"; do
		if [ -f "$candidate" ] && [ -x "$candidate" ]; then
			path=$candidate
			break
		fi
	done
fi
printf '%s\n' "$path"
`

// Program returns the path of a program inside a box.
//
// It is the box's own program: the box is a machine of its own, and
// what it has installed is its own business.
//
// A distribution does not have to put a program on PATH, so the box is
// asked to look further than PATH before it says it has none.
func (m *Manager) Program(ctx context.Context, name, program string) (string, error) {
	b := m.boxFor(name)

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := m.startLocked(ctx, b, name); err != nil {
		return "", err
	}

	if strings.TrimSpace(program) == "" {
		return "", fmt.Errorf("%w: the name is empty", ErrNoProgram)
	}

	// The shell is asked, because the box's programs are the ones its
	// own shell can find: the machine's PATH is not the box's.
	out, err := m.capture(ctx, b, "/bin/sh", "-c", findProgram, "tnt", program)
	if err != nil {
		return "", err
	}

	path := firstLine(out)
	if path == "" {
		return "", fmt.Errorf("%w: %q", ErrNoProgram, program)
	}
	return path, nil
}

// AgentSocket makes a socket the box can reach.
//
// The socket is on the machine's own filesystem, in the box's own
// rootfs, so the box sees it too: a process inside the box that talks
// to the path is talking to the machine.
//
// The path it is given is the one *inside* the box — the machine's own
// path is of no use to anything that runs in the box.
func (m *Manager) AgentSocket(ctx context.Context, name string) (net.Listener, string, error) {
	b := m.boxFor(name)

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := m.startLocked(ctx, b, name); err != nil {
		return nil, "", err
	}

	var lastErr error
	for _, inBox := range agentPaths {
		onDisk := filepath.Join(b.rootfs, filepath.FromSlash(strings.TrimPrefix(inBox, "/")))
		if socketTooLong(onDisk) {
			lastErr = fmt.Errorf("the agent's socket in the box %q has too long a path: %d characters, and a socket's path holds %d",
				name, len(onDisk), maxSocketPath)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(onDisk), 0o700); err != nil {
			lastErr = fmt.Errorf("make the agent's directory in the box %q: %w", name, err)
			continue
		}

		// A socket that is already there belongs to a session that is
		// gone. It is taken away, so the new one can have the name.
		if err := os.Remove(onDisk); err != nil && !os.IsNotExist(err) {
			lastErr = fmt.Errorf("take away the old agent's socket in the box %q: %w", name, err)
			continue
		}

		listener, err := net.Listen("unix", onDisk)
		if err != nil {
			lastErr = fmt.Errorf("make the agent's socket in the box %q: %w", name, err)
			continue
		}
		return listener, inBox, nil
	}

	return nil, "", lastErr
}

// capture runs a command in the box and returns what it wrote.
//
// It is how the machine asks the box a question: the answer comes back
// as the box's own words.
func (m *Manager) capture(ctx context.Context, b *box, argv ...string) (string, error) {
	run := m.execRunner
	if run == nil {
		// The machine is asking the box a question: there is no
		// terminal and no session, so the question has no input.
		run = m.runCommandFor(ExecSpec{})
	}

	var out bytes.Buffer
	full := append([]string{"exec", b.name}, argv...)
	if err := run(ctx, full, nil, &out, &out); err != nil {
		return "", fmt.Errorf("run %q in the box: %w", strings.Join(argv, " "), err)
	}
	return out.String(), nil
}

// firstLine is the first line of some text, without the line ending.
func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return strings.TrimSpace(line)
}

// isNumericUser says whether a user is given as a number.
//
// A number is taken as it is: "1000" and "1000:1000" are what the
// runtime wants, and a name is looked up in the box.
func isNumericUser(user string) bool {
	for _, part := range strings.Split(user, ":") {
		if part == "" {
			return false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}
