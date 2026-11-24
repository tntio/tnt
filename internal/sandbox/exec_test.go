package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestExec_TheCommandRunsInTheBoxsContainer is the command's place.
//
// The command runs in the box's own container: it sees the box's
// filesystem, the box's processes and the box's network. That is what
// makes it a way *into* the box.
func TestExec_TheCommandRunsInTheBoxsContainer(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	var argv []string
	manager.execRunner = func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
		argv = args
		fmt.Fprint(stdout, "hello\n")
		return nil
	}

	out := &strings.Builder{}
	code, err := manager.Exec(context.Background(), "web",
		ExecSpec{Command: "echo hello"}, nil, out, out)
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}
	if code != 0 {
		t.Errorf("the command exited with %d, want 0", code)
	}
	if !strings.Contains(out.String(), "hello") {
		t.Errorf("the command's output did not come back: %q", out.String())
	}

	if len(argv) == 0 {
		t.Fatal("the runtime was not asked to run anything")
	}
	if argv[0] != "exec" {
		t.Errorf("the runtime was asked for %q, want exec", argv[0])
	}
	if !hasFlag(argv, "--interactive") {
		t.Errorf("the command cannot read the session: %s", strings.Join(argv, " "))
	}
	if !strings.Contains(strings.Join(argv, " "), "echo hello") {
		t.Errorf("the command was not passed on: %s", strings.Join(argv, " "))
	}
	// The container is the box's own.
	if !strings.Contains(strings.Join(argv, " "), containerName("web")) {
		t.Errorf("the command did not run in the box's container: %s", strings.Join(argv, " "))
	}
}

// TestExec_TheQuotesAreSafe is the command line as a person wrote it.
//
// The command may hold anything, and the shell inside the box has to
// see it exactly as it was written.
func TestExec_TheQuotesAreSafe(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	var script string
	manager.execRunner = func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
		script = args[len(args)-1]
		return nil
	}

	_, err := manager.Exec(context.Background(), "web",
		ExecSpec{Command: `echo "it's here"`}, nil, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}

	want := `/bin/sh -c 'echo "it'\''s here"'; c=$?; echo $c > /var/lib/tnt/exit; exit $c`
	if script != want {
		t.Errorf("the script is %q, want %q", script, want)
	}
}

// TestExec_TheCommandLeavesItsExitCode is how the machine learns that the
// command is done.
//
// The runtime waits for its own input to end before it says the command
// is done, and the session's input does not end when the command does.
// So the command leaves its exit code in the box, and the machine waits
// for that.
func TestExec_TheCommandLeavesItsExitCode(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	var script string
	manager.execRunner = func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
		script = args[len(args)-1]
		return nil
	}

	_, err := manager.Exec(context.Background(), "web",
		ExecSpec{Command: "id"}, nil, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}

	if !strings.Contains(script, "echo $c > "+exitPath) {
		t.Errorf("the command does not leave its exit code: %q", script)
	}
}

// TestExec_TheRuntimeWaitsForItsOwnInput is the runtime's input.
//
// The machine gives the runtime a pipe of its own and not the session's
// stream: a session's input does not end when the command does, and a
// runtime that was given it would never say the command is done.
//
// The stand-in for the runtime here does what the real one does: it
// waits for its input to end. The session's input in this test never
// ends — and the command must still be over.
func TestExec_TheRuntimeWaitsForItsOwnInput(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	// The stand-in for the runtime: it writes the exit code into the
	// box, the way a command does, and then waits for its own input to
	// end.
	dir := t.TempDir()
	runtime := filepath.Join(dir, "podman")
	body := "#!/bin/sh\n" +
		"mkdir -p \"$(dirname \"$TNT_EXIT\")\"\n" +
		"echo 42 > \"$TNT_EXIT\"\n" +
		"cat > /dev/null\n" +
		"exit 0\n"
	if err := os.WriteFile(runtime, []byte(body), 0o755); err != nil {
		t.Fatalf("write the stand-in runtime: %v", err)
	}
	manager.binary = runtime

	// The exit file is inside the box: the machine reads it from the
	// box's own filesystem.
	exit := filepath.Join(manager.opts.BoxesDir, boxDir("web"), "rootfs", filepath.FromSlash(exitPath))
	t.Setenv("TNT_EXIT", exit)

	// The session's input: it never ends.
	session := &endlessReader{}

	code, err := manager.Exec(context.Background(), "web",
		ExecSpec{Command: "id"}, session, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}
	if code != 42 {
		t.Errorf("the command left with the code %d, want the 42 it wrote", code)
	}
}

// endlessReader is an input that never ends.
//
// It is what a session's input looks like when the person at the other
// end is still there.
type endlessReader struct{}

func (e *endlessReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

// TestExec_TheTerminalHearsTheEndOfTheInput is a terminal that hears the
// end.
//
// The session's input ends when the person at the keyboard is gone. A
// command with a terminal ends with it: the terminal says "there is no
// more" with an end-of-file, and the program inside the box reads it the
// way it reads a Ctrl-D at the keyboard.
//
// Without that, a shell waits for a person who is not there any more, and
// the box is held for as long as that shell lives.
func TestExec_TheTerminalHearsTheEndOfTheInput(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	// The stand-in for the runtime: it waits for a line, and says
	// whether it got one.
	dir := t.TempDir()
	runtime := filepath.Join(dir, "podman")
	given := filepath.Join(dir, "input")
	body := "#!/bin/sh\n" +
		"if read line; then echo \"got:$line\" > \"" + given + "\"; else echo eof > \"" + given + "\"; fi\n" +
		"exit 0\n"
	if err := os.WriteFile(runtime, []byte(body), 0o755); err != nil {
		t.Fatalf("write the stand-in runtime: %v", err)
	}
	manager.binary = runtime

	// The session's input: it ends right away — there is no more.
	session := strings.NewReader("")

	if _, err := manager.Exec(context.Background(), "web",
		ExecSpec{Command: "id", TTY: true}, session, io.Discard, io.Discard); err != nil {
		t.Fatalf("Exec failed: %v", err)
	}

	raw, err := os.ReadFile(given)
	if err != nil {
		t.Fatalf("read what the runtime was given: %v", err)
	}
	if !strings.Contains(string(raw), "eof") {
		t.Errorf("the runtime was given %q, want it to hear the end of the input", raw)
	}
}

// TestExec_ACommandWithoutATerminalIsNotToldAboutTheEnd is a command that
// has no terminal.
//
// The end of the session's input is the end of the person at the
// keyboard, and a command that was given no terminal has no keyboard to
// end: it runs the way it was asked to run.
func TestExec_ACommandWithoutATerminalIsNotToldAboutTheEnd(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	dir := t.TempDir()
	runtime := filepath.Join(dir, "podman")
	given := filepath.Join(dir, "input")
	body := "#!/bin/sh\n" +
		"cat > \"" + given + "\"\n" +
		"exit 0\n"
	if err := os.WriteFile(runtime, []byte(body), 0o755); err != nil {
		t.Fatalf("write the stand-in runtime: %v", err)
	}
	manager.binary = runtime

	session := strings.NewReader("")

	if _, err := manager.Exec(context.Background(), "web",
		ExecSpec{Command: "id"}, session, io.Discard, io.Discard); err != nil {
		t.Fatalf("Exec failed: %v", err)
	}

	raw, err := os.ReadFile(given)
	if err != nil {
		t.Fatalf("read what the runtime was given: %v", err)
	}
	if bytes.ContainsRune(raw, endOfFile) {
		t.Errorf("the runtime was given %q, want no end of the input in it", raw)
	}
}

// TestExec_TheTerminalSizeIsInThere is the terminal.
//
// The command runs in a terminal of the machine's own, and that terminal
// is as big as the window the client sits in front of. A program that
// asks how big it is gets the right answer.
func TestExec_TheTerminalSizeIsInThere(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	// The stand-in for the runtime: it asks its own terminal how big it
	// is, and writes the answer down.
	dir := t.TempDir()
	runtime := filepath.Join(dir, "podman")
	given := filepath.Join(dir, "size")
	body := "#!/bin/sh\n" +
		"stty size > \"" + given + "\"\n" +
		"exit 0\n"
	if err := os.WriteFile(runtime, []byte(body), 0o755); err != nil {
		t.Fatalf("write the stand-in runtime: %v", err)
	}
	manager.binary = runtime

	if _, err := manager.Exec(context.Background(), "web",
		ExecSpec{TTY: true, Width: 120, Height: 40, Command: "ls"}, nil, io.Discard, io.Discard); err != nil {
		t.Fatalf("Exec failed: %v", err)
	}

	raw, err := os.ReadFile(given)
	if err != nil {
		t.Fatalf("read the size of the terminal: %v", err)
	}
	if got := strings.TrimSpace(string(raw)); got != "40 120" {
		t.Errorf("the terminal is %q, want it to be %q", got, "40 120")
	}
}

// TestExec_TheCommandGetsATerminal is the terminal itself.
//
// A command that asked for a terminal gets one: that is what asking for
// one means.
func TestExec_TheCommandGetsATerminal(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	var argv []string
	manager.execRunner = func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
		argv = args
		return nil
	}

	_, err := manager.Exec(context.Background(), "web",
		ExecSpec{TTY: true, Width: 120, Height: 40, Command: "ls"}, nil, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}

	if !hasFlag(argv, "--tty") {
		t.Errorf("the command did not get a terminal: %s", strings.Join(argv, " "))
	}
}

// TestExec_TheStatusIsTheCommands is the status.
//
// A command that fails says so, and the caller is told: a script that
// runs something in a box has to be able to see how it ended.
func TestExec_TheStatusIsTheCommands(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	manager.execRunner = func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
		return exitWith(42)
	}

	code, err := manager.Exec(context.Background(), "web",
		ExecSpec{Command: "exit 42"}, nil, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}
	if code != 42 {
		t.Errorf("the command exited with %d, want 42", code)
	}
}

// TestExec_TheBoxIsWokenUpFirst is the box that has to be there.
//
// A command needs a machine to run on: a box that is asleep is woken up
// first.
func TestExec_TheBoxIsWokenUpFirst(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	manager.execRunner = func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
		return nil
	}

	if _, err := manager.Exec(context.Background(), "web",
		ExecSpec{Command: "ls"}, nil, io.Discard, io.Discard); err != nil {
		t.Fatalf("Exec failed: %v", err)
	}

	if len(fake.starts) != 1 {
		t.Fatalf("the box was run %d times, want 1: %v", len(fake.starts), fake.calls)
	}
}

// exitWith is a command that exits with a status.
//
// The sandbox reads the runtime's own exit status, so the stand-in has
// to produce a real one.
func exitWith(code int) error {
	name, args := "sh", []string{"-c", fmt.Sprintf("exit %d", code)}
	if runtime.GOOS == "windows" {
		name, args = "cmd", []string{"/c", fmt.Sprintf("exit %d", code)}
	}
	return exec.Command(name, args...).Run()
}
