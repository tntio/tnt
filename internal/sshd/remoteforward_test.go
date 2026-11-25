package sshd

import (
	"context"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/sandbox"
)

// TestServer_ARemoteForwardCarriesTheBoxOut is the reverse forward.
//
// The client asked the machine to listen, and what comes to that
// listener travels back over the SSH connection to the address on the
// client's own machine.
func TestServer_ARemoteForwardCarriesTheBoxOut(t *testing.T) {
	// The service on the client's own machine: what the forward leads
	// to.
	local, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer local.Close()
	go echoBack(local)

	sb := &recordingSandbox{}
	srv := New(sb, testHostKey(t))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)

	client := connect(t, srv, "box_1")
	sshClient := dialClient(t, client)

	// The client asks the machine to listen: the far side listens, and
	// the connection comes back here.
	listener, err := sshClient.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("the machine refused to listen: %v", err)
	}
	defer listener.Close()

	go func() {
		remote, err := listener.Accept()
		if err != nil {
			return
		}
		defer remote.Close()

		near, err := net.Dial("tcp", local.Addr().String())
		if err != nil {
			return
		}
		defer near.Close()

		// The bytes go both ways at the same time: the service says
		// back what it is given, and it would not if the way back
		// waited for the way there to end.
		done := make(chan struct{})
		go func() {
			_, _ = io.Copy(near, remote)
			close(done)
		}()
		_, _ = io.Copy(remote, near)
		<-done
	}()

	// Something in the box connects to the machine's forward.
	port := listener.Addr().(*net.TCPAddr).Port
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 5*time.Second)
	if err != nil {
		t.Fatalf("dial the forward: %v", err)
	}
	defer conn.Close()

	if _, err := conn.Write([]byte("hello")); err != nil {
		t.Fatalf("write: %v", err)
	}

	got := make([]byte, 5)
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "hello" {
		t.Errorf("the forward said %q, want the client's own answer", got)
	}
}

// TestServer_ARemoteForwardIsTheBoxsOwn is the isolation.
//
// The machine carries many boxes. A box that could reach another box's
// way out would be reaching into another project, so a connection that
// does not come from the box is refused.
func TestServer_ARemoteForwardIsTheBoxsOwn(t *testing.T) {
	sb := &recordingSandbox{network: &sandbox.Network{Box: "10.89.0.9", Host: "127.0.0.1"}}
	srv := New(sb, testHostKey(t))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)

	client := connect(t, srv, "box_1")
	sshClient := dialClient(t, client)

	listener, err := sshClient.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("the machine refused to listen: %v", err)
	}
	defer listener.Close()

	// The connection comes from the loopback, and the box is somewhere
	// else: it is not the box's own connection.
	port := listener.Addr().(*net.TCPAddr).Port
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 5*time.Second)
	if err != nil {
		t.Fatalf("dial the forward: %v", err)
	}
	defer conn.Close()

	// The connection is taken and dropped: nothing comes back.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	got := make([]byte, 1)
	if _, err := conn.Read(got); err == nil {
		t.Error("the forward answered a connection that was not the box's")
	}
}

// TestServer_ARemoteForwardAsksTheBoxForItsNetwork is where the
// machine listens.
//
// The port is on the machine, at the address the box reaches the
// machine at: the box cannot reach the machine's own loopback, and the
// machine's other addresses are not the box's business.
func TestServer_ARemoteForwardAsksTheBoxForItsNetwork(t *testing.T) {
	sb := &recordingSandbox{network: &sandbox.Network{Box: "10.89.0.9", Host: "127.0.0.1"}}
	srv := New(sb, testHostKey(t))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)

	client := connect(t, srv, "box_1")
	sshClient := dialClient(t, client)

	if _, err := sshClient.Listen("tcp", "127.0.0.1:0"); err != nil {
		t.Fatalf("the machine refused to listen: %v", err)
	}

	if got := sb.runNetwork(); got != "box_1" {
		t.Errorf("the machine asked about %q, want the box the tunnel named", got)
	}
}

// TestServer_ASocketForwardIsInTheBox is the socket forward.
//
// The socket is made in the box's own filesystem, so the box reaches it
// at the path the client asked for.
func TestServer_ASocketForwardIsInTheBox(t *testing.T) {
	sb := &recordingSandbox{}
	srv := New(sb, testHostKey(t))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)

	client := connect(t, srv, "box_1")
	sshClient := dialClient(t, client)

	path := t.TempDir() + "/forward.sock"
	listener, err := sshClient.Listen("unix", path)
	if err != nil {
		t.Fatalf("the machine refused the socket: %v", err)
	}
	defer listener.Close()

	if got := sb.runSocket(); got != path {
		t.Errorf("the socket is at %q, want the path the client asked for", got)
	}
}
