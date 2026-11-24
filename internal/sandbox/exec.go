package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DefaultShell is the shell a command runs in when the box does not say
// otherwise.
//
// It is the one every rootfs has. The box's own shell is a thing the
// operator puts in the rootfs, and a box that has one can be reached by
// naming it.
const DefaultShell = "/bin/sh"

// exitPath is where a command in a box says that it is done.
//
// It is a path inside the box: the command writes its exit code there,
// and the machine reads it from the box's own filesystem. The runtime is
// waiting for its own input to end before it says the command is done,
// and the session's input does not end when the command does — so the
// command has to say so itself.
//
// It is not under /run: the runtime mounts /run as a temporary
// filesystem of its own, and what is written there is not the box's.
const exitPath = "/var/lib/tnt/exit"

// exitPoll is how often the machine looks for the exit code.
const exitPoll = 20 * time.Millisecond

// endOfFile is what a terminal says when there is no more input.
//
// It is the character a person presses with Ctrl-D, and it is what the
// machine sends into a command with a terminal when the session's input
// ends: the program inside the box reads it the way it reads a Ctrl-D
// at the keyboard, and ends.
const endOfFile = 0x04

// Exec runs a command inside a box.
//
// The command runs in the box's container, so it sees the box's own
// filesystem, its own processes and its own network: that is what makes
// this a way *into* the box rather than a way to the machine that
// carries it.
//
// The box is started first if it is asleep. A command needs a machine to
// run on, and a box that is asleep is a box that has to be booted before
// anything can happen in it.
func (m *Manager) Exec(ctx context.Context, name string, spec ExecSpec, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	b := m.boxFor(name)

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := m.startLocked(ctx, b, name); err != nil {
		return 0, err
	}

	spec = m.prepare(ctx, b, spec)

	shell := spec.Shell
	if shell == "" {
		shell = m.shell()
	}
	argv := execArgv(b.name, shell, spec)

	run := m.execRunner
	if run == nil {
		run = m.runCommandFor(b, spec.TTY)
	}

	errOut := stderr
	if spec.TTY {
		// A terminal has one stream: what the command writes to its
		// error output is what it writes to the terminal.
		errOut = stdout
	}

	err := run(ctx, argv, stdin, stdout, errOut)
	if err == nil {
		return 0, nil
	}

	// The command says what it left with, and the machine says it back.
	var left *exitError
	if errors.As(err, &left) {
		return left.code, nil
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code := exitErr.ExitCode()
		if code < 0 {
			// The command was killed by a signal. The shell says 128
			// plus the signal, and -1 would travel as a number that
			// means nothing.
			code = 255
		}
		return code, nil
	}
	return 0, fmt.Errorf("run the command in the box %q: %w", name, err)
}

// prepare settles the details of a command before it is run: who it
// runs as, and what it knows about the world.
//
// A user given as a name is looked up in the box's own /etc/passwd, and
// the box's own shell and home come with it. A user given as a number
// is taken as it is: the runtime wants numbers, and whoever asked for
// one knew what they were doing.
func (m *Manager) prepare(ctx context.Context, b *box, spec ExecSpec) ExecSpec {
	if spec.User != "" && !isNumericUser(spec.User) {
		user, err := m.userLocked(ctx, b, spec.User)
		switch {
		case err == nil:
			spec.User = user.UID + ":" + user.GID
			if spec.Shell == "" && user.Shell != "" {
				spec.Shell = user.Shell
			}
			if spec.Workdir == "" && user.Home != "" {
				spec.Workdir = user.Home
			}
		case errors.Is(err, ErrNoUser):
			// The box has no such user. The command runs as the
			// runtime's own choice, which is root — and the machine
			// says so rather than running it as somebody else.
			m.logf("the box has no user %q: the command runs as the runtime's own choice", spec.User)
			spec.User = ""
		default:
			// The box could not be asked. That is not the same as the
			// user not being there, and it is not hidden.
			m.logf("could not look the user %q up in the box: %v", spec.User, err)
			spec.User = ""
		}
	}

	if spec.AgentSocket != "" {
		// The command is told where the agent is: the path is the one
		// inside the box, because that is where the command is.
		spec.Env = append(spec.Env, "SSH_AUTH_SOCK="+spec.AgentSocket)
	}

	return spec
}

// runCommandFor returns the runner for a command in a box.
//
// The runner is bound to the box, because the box is where the command
// says that it is done. It is told whether the command has a terminal,
// because the end of the session's input means something different to a
// command with one.
func (m *Manager) runCommandFor(b *box, terminal bool) func(context.Context, []string, io.Reader, io.Writer, io.Writer) error {
	return func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
		return m.runCommand(ctx, b, argv, stdin, stdout, stderr, terminal)
	}
}

// runCommand runs the podman CLI.
//
// **The runtime is given a stdin of its own.** The session's stream goes
// into the command, and not into the runtime: the runtime waits for its
// own input to end before it says the command is done, and the session's
// input does not end when the command does. A runtime that was given the
// session's stream would leave the session waiting for a command that
// has already answered.
//
// So the machine holds the pipe, and closes it when the command says it
// is done — which is what the exit code in the box is for.
func (m *Manager) runCommand(ctx context.Context, b *box, argv []string, stdin io.Reader, stdout, stderr io.Writer, terminal bool) error {
	// Where the command says it is done. It is inside the box: the
	// command writes there, and the machine reads it from the box's own
	// filesystem.
	host := filepath.Join(b.rootfs, filepath.FromSlash(exitPath))
	if err := os.MkdirAll(filepath.Dir(host), 0o700); err != nil {
		return fmt.Errorf("make the exit file's directory in the box %q: %w", b.id, err)
	}
	os.Remove(host)

	cmd := exec.CommandContext(ctx, m.binary, argv...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	// A command with no input of its own — the machine asking the box a
	// question — gets no pipe: the runtime reads nothing, and it says the
	// command is done as soon as the command is.
	var pw *os.File
	if stdin != nil {
		pr, pipe, err := os.Pipe()
		if err != nil {
			return fmt.Errorf("make the pipe for the command: %w", err)
		}
		defer pr.Close()
		pw = pipe
		cmd.Stdin = pr

		// The session's stream goes into the pipe.
		go func() {
			io.Copy(pw, stdin)
			// The session's input is over. A command with a terminal
			// ends with it: the terminal says "there is no more" with
			// an end-of-file, and the program inside the box has to
			// hear it. Without that, a shell waits for a person who is
			// not there any more, and the box is held for as long as
			// that shell lives.
			if terminal {
				pw.Write([]byte{endOfFile})
			}
			pw.Close()
		}()
	}

	if err := cmd.Start(); err != nil {
		return err
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	if pw == nil {
		// Nothing to wait for: the runtime says when it is done.
		return <-done
	}

	// The command says it is done by writing its exit code into the
	// box. The pipe is closed then, and that is what ends the runtime's
	// wait.
	ticker := time.NewTicker(exitPoll)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			// The runtime is done. The command may have died with it,
			// and then there is no exit code to read.
			if code, ok := readExitCode(host); ok {
				return &exitError{code: code}
			}
			return err
		case <-ticker.C:
			if code, ok := readExitCode(host); ok {
				pw.Close()
				<-done
				return &exitError{code: code}
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// readExitCode reads the exit code a command in a box left behind.
//
// A file that is not there yet means the command has not said it is done.
func readExitCode(path string) (int, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return 0, false
	}
	return code, true
}

// exitError is the exit code of a command in a box.
type exitError struct {
	code int
}

func (e *exitError) Error() string {
	return fmt.Sprintf("the command left with the code %d", e.code)
}

// shell returns the shell a command runs in.
func (m *Manager) shell() string {
	if m.opts.Shell != "" {
		return m.opts.Shell
	}
	return DefaultShell
}

// execArgv assembles `podman exec …` for one command in one box.
//
//   - `--interactive`: the command reads the session's input.
//   - `--tty`: the command gets a terminal, when it asked for one.
//   - `--user`, `--workdir`, `--env`: who the command is, where it
//     starts and what it knows about the world.
//   - the container and the script: the box's own container, and what
//     the shell inside it runs.
func execArgv(container, shell string, spec ExecSpec) []string {
	args := []string{"exec", "--interactive"}
	if spec.TTY {
		args = append(args, "--tty")
	}
	if spec.User != "" {
		args = append(args, "--user", spec.User)
	}
	if spec.Workdir != "" {
		args = append(args, "--workdir", spec.Workdir)
	}
	for _, kv := range spec.Env {
		args = append(args, "--env", kv)
	}
	return append(args, container, shell, "-c", execScript(shell, spec))
}

// execScript is what the shell inside the box runs.
//
// A command is run the way a shell runs it: the shell, with the command
// line as its argument. An interactive session gets the login shell
// instead.
//
// The terminal's size is set first. The runtime's exec has no way of
// saying how big the terminal is, and a terminal that says it is zero by
// zero is a terminal that confuses every program that asks it.
//
// The last thing the script does is leave the exit code in the box. The
// machine waits for it: the runtime waits for its own input to end before
// it says the command is done, and the session's input does not end when
// the command does. The script leaves the code and gives it back as its
// own, so the runtime says the same thing either way.
func execScript(shell string, spec ExecSpec) string {
	parts := []string{}
	if spec.TTY {
		if rows, cols := spec.Height, spec.Width; rows > 0 && cols > 0 {
			parts = append(parts, fmt.Sprintf("stty rows %d cols %d 2>/dev/null", rows, cols))
		}
	}
	if strings.TrimSpace(spec.Command) == "" {
		parts = append(parts, shell+" -l")
	} else {
		parts = append(parts, shell+" -c "+shellQuote(spec.Command))
	}
	parts = append(parts, "c=$?; echo $c > "+exitPath+"; exit $c")
	return strings.Join(parts, "; ")
}

// shellQuote puts a command line into single quotes.
//
// The command line is a person's: it may hold anything, and the shell
// inside the box must see it exactly as it was written.
func shellQuote(command string) string {
	return "'" + strings.ReplaceAll(command, "'", `'\''`) + "'"
}

// exitStatus reads a status out of a command that says what it exits
// with.
//
// It is what the stand-in sandbox answers with: a stand-in that could
// only ever say "fine" could not tell whether a client carries a status
// back the way it should.
func exitStatus(command string) (int, bool) {
	fields := strings.Fields(command)
	if len(fields) != 2 || fields[0] != "exit" {
		return 0, false
	}
	code, err := strconv.Atoi(fields[1])
	if err != nil || code < 0 || code > 255 {
		return 0, false
	}
	return code, true
}
