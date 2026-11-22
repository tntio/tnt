package sandbox

import (
	"context"
	"fmt"
	"io"
	"os/exec"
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

	want := `exec /bin/sh -c 'echo "it'\''s here"'`
	if script != want {
		t.Errorf("the script is %q, want %q", script, want)
	}
}

// TestExec_TheTerminalSizeIsInThere is the terminal.
//
// The runtime's exec has no way of saying how big the terminal is, and
// a terminal that says it is zero by zero is a terminal that confuses
// every program that asks it.
func TestExec_TheTerminalSizeIsInThere(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	var script string
	var argv []string
	manager.execRunner = func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
		argv = args
		script = args[len(args)-1]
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

	if !strings.Contains(script, "stty rows 40 cols 120") {
		t.Errorf("the terminal's size was not set: %q", script)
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
