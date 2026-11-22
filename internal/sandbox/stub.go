package sandbox

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

// Stub stands in for a box.
//
// It is what the machine runs when it has no container runtime: a
// listener that behaves like a box — port 22 echoes, as a fake sshd
// would, and any other port answers with a small HTTP response.
//
// It says so in the answer. This is a stand-in, and pretending otherwise
// would be a lie the reader cannot check.
type Stub struct {
	mu sync.Mutex
	// listeners holds the box's listeners, by box and by port.
	listeners map[string]map[int]net.Listener
	// running holds the boxes that are up: the stand-in has no
	// container, so "running" is "it was started and not stopped".
	running map[string]bool
}

// NewStub returns a stand-in sandbox.
func NewStub() *Stub {
	return &Stub{
		listeners: map[string]map[int]net.Listener{},
		running:   map[string]bool{},
	}
}

// Running returns the boxes the stand-in has running.
func (s *Stub) Running(_ context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	boxes := []string{}
	for name := range s.running {
		boxes = append(boxes, name)
	}
	return boxes, nil
}

// Ensure opens a listener for the box's port and returns its address.
//
// The port is the one the box publishes, and it decides how the listener
// answers. The listener binds a loopback port of its own — the box's port
// is what the client asks for, not what the machine happens to be able to
// bind.
func (s *Stub) Ensure(_ context.Context, name string, port int) (string, error) {
	if err := checkPort(port); err != nil {
		return "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.listeners == nil {
		s.listeners = map[string]map[int]net.Listener{}
	}
	if s.running == nil {
		s.running = map[string]bool{}
	}
	s.running[name] = true
	if s.listeners[name] == nil {
		s.listeners[name] = map[int]net.Listener{}
	}
	if ln, ok := s.listeners[name][port]; ok {
		return ln.Addr().String(), nil
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("listen for the box: %w", err)
	}
	go serve(ln, name, port)
	s.listeners[name][port] = ln
	return ln.Addr().String(), nil
}

// Start says the box is up.
//
// The stand-in has nothing to boot: it answers on the ports it is asked
// for, whenever it is asked. It is remembered as running all the same —
// the machine reports what it has running, and a stand-in that never said
// so would look like a machine that lost all its boxes.
func (s *Stub) Start(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running == nil {
		s.running = map[string]bool{}
	}
	s.running[name] = true
	return nil
}

// Refresh forgets what the machine knows about a box.
//
// There is nothing to forget: a stand-in's address does not move.
func (s *Stub) Refresh(string) {}

// Stop puts the box to sleep.
//
// The stand-in has no container to stop: it closes the box's listeners,
// so the box stops answering until somebody comes back.
func (s *Stub) Stop(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for port, ln := range s.listeners[name] {
		ln.Close()
		delete(s.listeners[name], port)
	}
	delete(s.listeners, name)
	delete(s.running, name)
	return nil
}

// SetLimits says how much of the machine each box may use.
//
// The stand-in runs no container, so it has no use for the limits.
func (s *Stub) SetLimits(int, int) {}

// Exec pretends to run a command in a box.
//
// The stand-in has no container to run it in: it says what it would
// have run and comes back with the status the command asked for. A
// stand-in that could only ever answer "fine" could not tell whether a
// client carries a status back the way it should.
func (s *Stub) Exec(_ context.Context, name string, spec ExecSpec, _ io.Reader, stdout, _ io.Writer) (int, error) {
	s.mu.Lock()
	s.running[name] = true
	s.mu.Unlock()

	command := strings.TrimSpace(spec.Command)
	if command == "" {
		command = "the login shell"
	}
	fmt.Fprintf(stdout, "TNT local box %q (simulated) ran: %s\n", name, command)

	if code, ok := exitStatus(command); ok {
		return code, nil
	}
	return 0, nil
}

// Close closes the listeners the stand-in holds.
//
// A box in a podman container keeps running when the machine goes away; a
// stand-in's listeners live in this process, so they go with it.
func (s *Stub) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, ports := range s.listeners {
		for _, ln := range ports {
			ln.Close()
		}
	}
	s.listeners = map[string]map[int]net.Listener{}
	s.running = map[string]bool{}
	return nil
}

// Remove closes the box's listeners.
func (s *Stub) Remove(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for port, ln := range s.listeners[name] {
		ln.Close()
		delete(s.listeners[name], port)
	}
	delete(s.listeners, name)
	delete(s.running, name)
	return nil
}

// serve accepts connections until the listener goes away.
func serve(ln net.Listener, name string, port int) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go handle(conn, name, port)
	}
}

// handle serves one connection.
func handle(conn net.Conn, name string, port int) {
	defer conn.Close()

	if port == 22 {
		echo(conn)
		return
	}
	serveHTTP(conn, name, port)
}

// echo mirrors everything back, which is what a fake sshd would do.
func echo(conn net.Conn) {
	buf := make([]byte, 32*1024)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if _, werr := conn.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// serveHTTP answers with a small HTTP response describing the box.
func serveHTTP(conn net.Conn, name string, port int) {
	// Read the request line, then whatever headers follow. A client may
	// send a bare request line with no newline and no headers, so the
	// reads have deadlines — waiting for a blank line that never comes
	// would hang the connection.
	conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	br := bufio.NewReader(conn)
	first, err := br.ReadString('\n')
	if err != nil && first == "" {
		return
	}

	conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	for {
		line, err := br.ReadString('\n')
		if err != nil || strings.TrimSpace(line) == "" {
			break
		}
	}
	conn.SetReadDeadline(time.Time{})

	body := fmt.Sprintf("TNT local box %q (simulated) on port %d\n", name, port)
	resp := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		len(body), body)
	conn.Write([]byte(resp))
}
