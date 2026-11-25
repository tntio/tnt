package sshd

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gossh "golang.org/x/crypto/ssh"

	"gitea.com/tnthub/tnt/internal/sandbox"
)

// Gherkin scenario: 进不去别人的箱子 (features/ssh.feature)
// TestServer_TheSessionRunsInTheBoxTheTunnelNamed is the isolation.
//
// A machine carries many boxes, and the name on the SSH login is
// something the client chose. The box is named by the tunnel: the
// publish is the box's, and the platform checked it. So a session runs
// in the box the tunnel said, whatever the client called itself.
func TestServer_TheSessionRunsInTheBoxTheTunnelNamed(t *testing.T) {
	sb := &recordingSandbox{}
	srv := New(sb, testHostKey(t))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)

	client := connect(t, srv, "box_1")

	session := dialSSH(t, client, "somebody-else")

	var out strings.Builder
	session.Stdout = &out
	if err := session.Start("echo hello"); err != nil {
		t.Fatalf("the command was refused: %v", err)
	}
	if err := session.Wait(); err != nil {
		t.Fatalf("the session failed: %v", err)
	}

	if got := sb.runBox(); got != "box_1" {
		t.Errorf("the session ran in %q, want the box the tunnel named", got)
	}
	if got := sb.runCommand(); got != "echo hello" {
		t.Errorf("the session ran %q, want the command the client asked for", got)
	}
	if !strings.Contains(out.String(), "ran echo hello") {
		t.Errorf("the command's output did not come back: %q", out.String())
	}
}

// Gherkin scenario: 命令的退出码就是它的退出码 (features/ssh.feature)
// TestServer_TheStatusIsTheCommands is the status.
//
// A command that fails says so, and the client is told: a script that
// runs something in a box has to be able to see how it ended.
func TestServer_TheStatusIsTheCommands(t *testing.T) {
	sb := &recordingSandbox{code: 42}
	srv := New(sb, testHostKey(t))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)

	client := connect(t, srv, "box_1")

	session := dialSSH(t, client, "tnt")
	session.Stdout = io.Discard
	if err := session.Start("exit 42"); err != nil {
		t.Fatalf("the command was refused: %v", err)
	}

	err := session.Wait()
	var exitErr *gossh.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("the session ended with %v, want an exit status", err)
	}
	if exitErr.ExitStatus() != 42 {
		t.Errorf("the status is %d, want 42", exitErr.ExitStatus())
	}
}

// TestServer_NoPasswordIsAsked is the trust.
//
// The client proved which project it is with a certificate the platform
// signed, and the publish says which box that project may go into.
// Asking again here would only be a second and weaker way of saying
// the same thing.
func TestServer_NoPasswordIsAsked(t *testing.T) {
	sb := &recordingSandbox{}
	srv := New(sb, testHostKey(t))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)

	client := connect(t, srv, "box_1")

	// No key, no password: the handshake is enough.
	session := dialSSH(t, client, "tnt")
	session.Stdout = io.Discard
	if err := session.Start("ls"); err != nil {
		t.Fatalf("the command was refused: %v", err)
	}
	_ = session.Wait()
}

// connect opens a connection and hands it to the endpoint.
//
// The endpoint does not listen on a socket, so the test makes the
// connection itself: it is the tunnel that would have carried it.
func connect(t *testing.T, srv *Server, box string) net.Conn {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		srv.Accept(box, conn)
	}()

	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}

// dialSSH speaks SSH to the endpoint, the way a client does.
func dialSSH(t *testing.T, conn net.Conn, user string) *gossh.Session {
	t.Helper()

	raw, chans, reqs, err := gossh.NewClientConn(conn, "tnt", &gossh.ClientConfig{
		User:            user,
		HostKeyCallback: gossh.InsecureIgnoreHostKey(),
		Timeout:         10 * time.Second,
	})
	if err != nil {
		t.Fatalf("the handshake failed: %v", err)
	}

	client := gossh.NewClient(raw, chans, reqs)
	t.Cleanup(func() { client.Close() })

	session, err := client.NewSession()
	if err != nil {
		t.Fatalf("the session failed: %v", err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

// testHostKey is a key for the endpoint to present.
func testHostKey(t *testing.T) gossh.Signer {
	t.Helper()

	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("make a key: %v", err)
	}
	signer, err := gossh.NewSignerFromKey(key)
	if err != nil {
		t.Fatalf("make a signer: %v", err)
	}
	return signer
}

// recordingSandbox remembers what it was told to run, and where.
type recordingSandbox struct {
	mu   sync.Mutex
	box  string
	cmd  string
	code int
	// address is where the box's own ports are. It is what the machine
	// dials for a forwarded port.
	address string
	// port is the port the machine last looked for.
	port int
	// host is the address the machine last asked the box to connect to.
	host string
	// agent is the path, inside the box, of the client's ssh agent.
	agent string
	// network is what the machine and the box look like to each other.
	// Empty means the loopback on both sides.
	network *sandbox.Network
	// networkBox is the box the machine last asked about.
	networkBox string
	// socket is the path of the socket the machine last made.
	socket string
}

func (s *recordingSandbox) Ensure(_ context.Context, _ string, port int) (string, error) {
	s.mu.Lock()
	s.port = port
	address := s.address
	s.mu.Unlock()

	if address == "" {
		return "127.0.0.1:1", nil
	}
	return address, nil
}

// Dial opens a connection to a port of the box, from inside the box.
//
// The stand-in is the box: it connects to the address it was given, and
// it remembers what it was asked for.
func (s *recordingSandbox) Dial(_ context.Context, _ string, host string, port int) (net.Conn, error) {
	s.mu.Lock()
	s.host = host
	s.port = port
	address := s.address
	s.mu.Unlock()

	if address == "" {
		return nil, fmt.Errorf("the box has no port %d", port)
	}
	return net.DialTimeout("tcp", address, 2*time.Second)
}

// dialHost is the address the machine last asked the box to connect to.
func (s *recordingSandbox) dialHost() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.host
}

func (s *recordingSandbox) Start(context.Context, string) error { return nil }

func (s *recordingSandbox) Refresh(string) {}

func (s *recordingSandbox) Remove(context.Context, string) error { return nil }

func (s *recordingSandbox) Stop(context.Context, string) error { return nil }

func (s *recordingSandbox) SetLimits(int, int) {}

func (s *recordingSandbox) Running(context.Context) ([]string, error) { return nil, nil }

func (s *recordingSandbox) Networks(context.Context) ([]string, error) { return nil, nil }

// Program says where a program is in the box.
//
// The stand-in has the one program a box is asked for most often.
func (s *recordingSandbox) Program(_ context.Context, _ string, name string) (string, error) {
	if name == "sftp-server" {
		return "/usr/lib/ssh/sftp-server", nil
	}
	return "", fmt.Errorf("%w: %q", sandbox.ErrNoProgram, name)
}

// AgentSocket makes a socket the box can reach.
func (s *recordingSandbox) AgentSocket(_ context.Context, _ string) (net.Listener, string, error) {
	dir, err := os.MkdirTemp("", "tnt-agent-")
	if err != nil {
		return nil, "", err
	}
	ln, err := net.Listen("unix", filepath.Join(dir, "agent.sock"))
	if err != nil {
		return nil, "", err
	}
	return ln, "/var/lib/tnt/agent.sock", nil
}

// Socket makes a unix socket in the box.
//
// The stand-in has no filesystem for the box, so the socket is in a
// directory of its own.
func (s *recordingSandbox) Socket(_ context.Context, _ string, path string) (net.Listener, error) {
	dir, err := os.MkdirTemp("", "tnt-socket-")
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("unix", filepath.Join(dir, "socket"))
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	s.socket = path
	s.mu.Unlock()

	return ln, nil
}

// Network says what the machine and the box look like to each other.
//
// The stand-in has no network of its own: both are on the loopback.
func (s *recordingSandbox) Network(_ context.Context, box string) (*sandbox.Network, error) {
	s.mu.Lock()
	s.networkBox = box
	network := s.network
	s.mu.Unlock()

	if network != nil {
		return network, nil
	}
	return &sandbox.Network{Box: "127.0.0.1", Host: "127.0.0.1"}, nil
}

// runNetwork is the box the machine last asked about.
func (s *recordingSandbox) runNetwork() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.networkBox
}

// runSocket is the path of the socket the machine last made.
func (s *recordingSandbox) runSocket() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.socket
}

// Exec remembers the box and the command, and says what it ran.
func (s *recordingSandbox) Exec(_ context.Context, box string, spec sandbox.ExecSpec, _ io.Reader, stdout, _ io.Writer) (int, error) {
	s.mu.Lock()
	s.box = box
	s.cmd = spec.Command
	s.agent = spec.AgentSocket
	code := s.code
	s.mu.Unlock()

	fmt.Fprintf(stdout, "ran %s\n", spec.Command)
	return code, nil
}

// runPort is the port the machine last looked for in the box.
func (s *recordingSandbox) runPort() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.port
}

// runAgent is the path, inside the box, of the client's ssh agent.
func (s *recordingSandbox) runAgent() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.agent
}

// runBox is the box the last command ran in.
func (s *recordingSandbox) runBox() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.box
}

// runCommand is the command that ran last.
func (s *recordingSandbox) runCommand() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cmd
}
