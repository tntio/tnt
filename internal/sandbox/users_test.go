package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// passwd is the box's own /etc/passwd.
//
// It is the only truth about the box's people: the machine's own users
// are not the box's users.
const passwd = `root:x:0:0:root:/root:/bin/sh
alice:x:1000:1000:Alice:/home/alice:/bin/zsh
# a comment, and a line that is too short
bob:x:1001:1001:Bob:/home/bob:/bin/false
`

// TestManager_TheUsersAreTheBoxsOwn is the box's own people.
//
// The name on the SSH login says which user a session runs as, and the
// answer comes from the box: a box that has no user called "nobody" has
// no user called "nobody".
func TestManager_TheUsersAreTheBoxsOwn(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	manager.execRunner = func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
		fmt.Fprint(stdout, passwd)
		return nil
	}

	user, err := manager.User(context.Background(), "web", "alice")
	if err != nil {
		t.Fatalf("User failed: %v", err)
	}
	if user.UID != "1000" || user.GID != "1000" {
		t.Errorf("the user's numbers are %s:%s, want 1000:1000", user.UID, user.GID)
	}
	if user.Shell != "/bin/zsh" {
		t.Errorf("the user's shell is %q, want the box's own", user.Shell)
	}
	if user.Home != "/home/alice" {
		t.Errorf("the user's home is %q, want /home/alice", user.Home)
	}

	// A name the box does not have is not there, and saying so is the
	// whole answer.
	_, err = manager.User(context.Background(), "web", "nobody")
	if !errors.Is(err, ErrNoUser) {
		t.Errorf("the error is %v, want the box to have no such user", err)
	}
}

// TestManager_TheProgramsAreTheBoxsOwn is the box's own programs.
//
// The box is a machine of its own: it has what its rootfs has, and a
// program that was not installed is not there to be run.
func TestManager_TheProgramsAreTheBoxsOwn(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	manager.execRunner = func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
		fmt.Fprint(stdout, "/usr/lib/ssh/sftp-server\n")
		return nil
	}

	path, err := manager.Program(context.Background(), "web", "sftp-server")
	if err != nil {
		t.Fatalf("Program failed: %v", err)
	}
	if path != "/usr/lib/ssh/sftp-server" {
		t.Errorf("the program's path is %q, want the one the box gave", path)
	}
}

// TestManager_AProgramIsLookedForBeyondPath is the program that is not on
// PATH.
//
// A distribution does not have to put a program on PATH: sftp-server is
// in /usr/lib/openssh on Ubuntu and in /usr/libexec/openssh on Fedora,
// and OpenSSH has never required it on PATH. The box's shell is the one
// that looks, and the name is the shell's argument — a name is only ever
// a name.
func TestManager_AProgramIsLookedForBeyondPath(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	var asked []string
	manager.execRunner = func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
		asked = append([]string{}, argv...)
		fmt.Fprint(stdout, "/usr/lib/openssh/sftp-server\n")
		return nil
	}

	path, err := manager.Program(context.Background(), "web", "sftp-server")
	if err != nil {
		t.Fatalf("Program failed: %v", err)
	}
	if path != "/usr/lib/openssh/sftp-server" {
		t.Errorf("the program's path is %q, want the one the box gave", path)
	}

	// The box is asked to look in the places a distribution keeps
	// programs that are not meant to be called by name.
	script := strings.Join(asked, " ")
	for _, want := range []string{"command -v", "/usr/lib/", "/usr/libexec/"} {
		if !strings.Contains(script, want) {
			t.Errorf("the box was asked %q, want it to look for %q", script, want)
		}
	}

	// And the name goes in as an argument, not into the script.
	if len(asked) == 0 || asked[len(asked)-1] != "sftp-server" {
		t.Errorf("the shell was asked for %q, want the program's name as its argument", asked)
	}
}

// TestManager_AProgramThatIsNotThereIsNotThere is the program that is not there.
//
// The box's own shell says so, and the machine does not go looking for
// another one: the machine's programs are not the box's.
func TestManager_AProgramThatIsNotThereIsNotThere(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	manager.execRunner = func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
		return nil
	}

	_, err := manager.Program(context.Background(), "web", "sftp-server")
	if !errors.Is(err, ErrNoProgram) {
		t.Errorf("the error is %v, want the box to have no such program", err)
	}
}

// TestManager_TheAgentsSocketIsInTheBox is the agent's socket.
//
// The socket is in the box's own rootfs, so the box sees it: a process
// inside the box reaches it at the path it is told.
func TestManager_TheAgentsSocketIsInTheBox(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	// A socket's path is a fixed-size field, and the test's own
	// directory is long. The boxes are given a short one.
	boxes, err := os.MkdirTemp("", "tnt")
	if err != nil {
		t.Fatalf("make the boxes' directory: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(boxes) })
	manager.opts.BoxesDir = boxes

	listener, path, err := manager.AgentSocket(context.Background(), "web")
	if err != nil {
		t.Fatalf("AgentSocket failed: %v", err)
	}
	defer listener.Close()

	// The path in the box is one of the two the machine tries: the one
	// a person would like to see, or the short one when the box's own
	// directory is so long that the machine's path does not fit.
	if path != "/var/lib/tnt/agent.sock" && path != "/a.sock" {
		t.Errorf("the socket's path in the box is %q, want one of the machine's own", path)
	}

	// The socket is really there, in the box's own directory.
	rootfs := filepath.Join(manager.opts.BoxesDir, boxDir("web"), "rootfs")
	onDisk := filepath.Join(rootfs, filepath.FromSlash(path))
	if _, err := os.Stat(onDisk); err != nil {
		t.Fatalf("the socket is not in the box's rootfs: %v", err)
	}
}

// TestExec_TheCommandRunsAsTheBoxsUser is the user.
//
// The name on the SSH login says which user the session runs as, and
// the box's own /etc/passwd says what that means: the numbers the
// runtime wants, the shell, and the home.
func TestExec_TheCommandRunsAsTheBoxsUser(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	var argv []string
	manager.execRunner = func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
		argv = args
		if strings.Contains(strings.Join(args, " "), "cat /etc/passwd") {
			fmt.Fprint(stdout, passwd)
		}
		return nil
	}

	_, err := manager.Exec(context.Background(), "web",
		ExecSpec{Command: "ls", User: "alice"}, nil, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}

	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "--user 1000:1000") {
		t.Errorf("the command did not run as the box's alice: %s", joined)
	}
	if !strings.Contains(joined, "--workdir /home/alice") {
		t.Errorf("the command did not start in the user's home: %s", joined)
	}
	if !strings.Contains(joined, "/bin/zsh") {
		t.Errorf("the command did not run in the user's own shell: %s", joined)
	}
}

// TestExec_AUserThatIsNotThereRunsAsTheDefault is the user that is not there.
//
// A box has a handful of users on it. A name that is not among them
// cannot be run as, and the command runs as the runtime's own choice.
func TestExec_AUserThatIsNotThereRunsAsTheDefault(t *testing.T) {
	fake := &fakePodman{}
	manager := newFakeManager(t, fake)

	var argv []string
	manager.execRunner = func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
		argv = args
		if strings.Contains(strings.Join(args, " "), "cat /etc/passwd") {
			fmt.Fprint(stdout, passwd)
		}
		return nil
	}

	_, err := manager.Exec(context.Background(), "web",
		ExecSpec{Command: "ls", User: "nobody"}, nil, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}

	if hasFlag(argv, "--user") {
		t.Errorf("the command ran as somebody: %s", strings.Join(argv, " "))
	}
}
