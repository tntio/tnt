package sshd

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	gossh "golang.org/x/crypto/ssh"
)

// TestServer_AForwardedPortGoesIntoTheBox is the forwarded port.
//
// The client asked for a port from where it sits. The box is the one that
// connects: the address the client wrote is the box's own — the client's
// 127.0.0.1 is the box's 127.0.0.1, and not the machine's.
//
// It is Coder's shape and Kubernetes' shape: the far side is the one that
// dials.
func TestServer_AForwardedPortGoesIntoTheBox(t *testing.T) {
	// A listener that stands for the box's own port.
	box, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer box.Close()
	go echoBack(box)

	sb := &recordingSandbox{address: box.Addr().String()}
	srv := New(sb, testHostKey(t))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)

	client := connect(t, srv, "box_1")
	sshClient := dialClient(t, client)

	// The channel is the client's own way of asking for a port.
	conn, err := sshClient.Dial("tcp", "127.0.0.1:80")
	if err != nil {
		t.Fatalf("the forwarded port was refused: %v", err)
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
		t.Errorf("the port said %q, want the box's own answer", got)
	}

	// The machine asked the box to connect, and it asked for the port the
	// client wanted.
	if got := sb.runPort(); got != 80 {
		t.Errorf("the machine looked for port %d, want 80", got)
	}

	// And it asked for the address the client wrote: the client's
	// 127.0.0.1 is the box's 127.0.0.1, and not the machine's.
	if got := sb.dialHost(); got != "127.0.0.1" {
		t.Errorf("the machine asked the box to connect to %q, want the 127.0.0.1 the client wrote", got)
	}
}

// TestServer_TheSFTPServerIsTheBoxsOwn is the sftp subsystem.
//
// The files are the box's own: the sftp server runs inside the box, so
// the box needs no sshd of its own — sftp-server is a program, not a
// daemon.
func TestServer_TheSFTPServerIsTheBoxsOwn(t *testing.T) {
	sb := &recordingSandbox{}
	srv := New(sb, testHostKey(t))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)

	client := connect(t, srv, "box_1")
	sshClient := dialClient(t, client)

	ch, reqs, err := sshClient.OpenChannel("session", nil)
	if err != nil {
		t.Fatalf("the session channel failed: %v", err)
	}
	defer ch.Close()
	go gossh.DiscardRequests(reqs)

	ok, err := ch.SendRequest("subsystem", true, gossh.Marshal(subsystemRequest{Subsystem: "sftp"}))
	if err != nil {
		t.Fatalf("the subsystem request failed: %v", err)
	}
	if !ok {
		t.Fatal("the box refused the sftp subsystem")
	}

	// The box's own sftp server is what runs, and it says what it ran.
	out := make(chan string, 1)
	go func() {
		reader := bufio.NewReader(ch)
		text, _ := reader.ReadString('\n')
		out <- text
	}()

	select {
	case text := <-out:
		if !strings.Contains(text, "sftp-server") {
			t.Errorf("the box ran %q, want its own sftp server", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the box said nothing")
	}

	if got := sb.runCommand(); !strings.Contains(got, "sftp-server") {
		t.Errorf("the box ran %q, want its own sftp server", got)
	}
}

// TestServer_TheClientGetsItsAgentIntoTheBox is the agent.
//
// The client asked for its ssh agent to reach into the box. The box is
// given a socket, and the session is told where it is.
func TestServer_TheClientGetsItsAgentIntoTheBox(t *testing.T) {
	sb := &recordingSandbox{}
	srv := New(sb, testHostKey(t))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)

	client := connect(t, srv, "box_1")
	sshClient := dialClient(t, client)

	session, err := sshClient.NewSession()
	if err != nil {
		t.Fatalf("the session failed: %v", err)
	}
	defer session.Close()

	// The request the client makes, before the session starts.
	ok, err := session.SendRequest("auth-agent-req@openssh.com", true, nil)
	if err != nil {
		t.Fatalf("the agent request failed: %v", err)
	}
	if !ok {
		t.Fatal("the box refused the agent")
	}

	session.Stdout = io.Discard
	if err := session.Start("ls"); err != nil {
		t.Fatalf("the command was refused: %v", err)
	}
	_ = session.Wait()

	if got := sb.runAgent(); got == "" {
		t.Error("the box was given no agent")
	}
}

// subsystemRequest asks for a subsystem.
//
// It is the shape the SSH protocol gives the request.
type subsystemRequest struct {
	Subsystem string
}

// dialClient speaks SSH to the endpoint and gives back the client.
func dialClient(t *testing.T, conn net.Conn) *gossh.Client {
	t.Helper()

	raw, chans, reqs, err := gossh.NewClientConn(conn, "tnt", &gossh.ClientConfig{
		User:            "tnt",
		HostKeyCallback: gossh.InsecureIgnoreHostKey(),
		Timeout:         10 * time.Second,
	})
	if err != nil {
		t.Fatalf("the handshake failed: %v", err)
	}

	client := gossh.NewClient(raw, chans, reqs)
	t.Cleanup(func() { client.Close() })
	return client
}

// echoBack mirrors what comes in, which is what a box's port does.
func echoBack(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			_, _ = io.Copy(conn, conn)
		}()
	}
}
