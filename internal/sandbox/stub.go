package sandbox

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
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
	// listeners holds the box's listeners, by box and by port: the ones
	// the machine reaches the box at.
	listeners map[string]map[int]net.Listener
	// loopbacks holds the box's own listeners, by box and by port: the
	// ones on the box's loopback, which only a connection made from
	// inside the box reaches.
	loopbacks map[string]map[int]net.Listener
	// services holds the services a scenario put on the box's own
	// loopback, by port.
	//
	// They are not by box: the stand-in is one box, and a scenario that
	// wants a service in a box wants it in the box there is.
	services map[int]net.Listener
	// running holds the boxes that are up: the stand-in has no
	// container, so "running" is "it was started and not stopped".
	running map[string]bool
	// networks holds the boxes that have a network of their own. The
	// stand-in has no network to speak of, but every box still has one
	// of its own — that is the shape the machine keeps.
	networks map[string]bool
	// missing holds the programs the stand-in's box does not have.
	missing map[string]bool
	// refused holds the ports nothing is listening on. A port that is
	// not there is part of the picture: a published port the box does
	// not serve has to fail the way a real one would.
	refused map[int]bool
}

// NewStub returns a stand-in sandbox.
func NewStub() *Stub {
	return &Stub{
		listeners: map[string]map[int]net.Listener{},
		loopbacks: map[string]map[int]net.Listener{},
		services:  map[int]net.Listener{},
		running:   map[string]bool{},
		networks:  map[string]bool{},
		missing:   map[string]bool{},
		refused:   map[int]bool{},
	}
}

// Refuse says nothing is listening on a port of the box.
//
// A published port that the box does not serve is not an error at
// publish time — the name is the record, and the port may come up later.
// It is an error when a connection arrives, and this is how a scenario
// makes that happen.
func (s *Stub) Refuse(port int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.refused == nil {
		s.refused = map[int]bool{}
	}
	s.refused[port] = true
	if s.loopbacks != nil {
		for _, ports := range s.loopbacks {
			if ln, ok := ports[port]; ok {
				ln.Close()
				delete(ports, port)
			}
		}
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
//
// This is the box's address on its own network. It is not the box's own
// loopback — a service that listens on the box's 127.0.0.1 is not reached
// this way, and that is what Dial is for.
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
	if s.networks == nil {
		s.networks = map[string]bool{}
	}
	s.running[name] = true
	// A box that runs is on a network of its own.
	s.networks[name] = true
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

// Dial opens a connection to a port of the box, from inside the box.
//
// The stand-in has no network of its own, and it says so by keeping two
// sets of listeners: the ones the machine reaches the box at, and the
// ones on the box's own loopback. Only a connection made from inside the
// box reaches the second set — which is the whole point of the shape.
//
// It is what most of the services in a box look like: they listen on the
// box's own 127.0.0.1, and nowhere else.
func (s *Stub) Dial(_ context.Context, name string, _ string, port int) (net.Conn, error) {
	if err := checkPort(port); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.loopbacks == nil {
		s.loopbacks = map[string]map[int]net.Listener{}
	}
	if s.running == nil {
		s.running = map[string]bool{}
	}
	if s.networks == nil {
		s.networks = map[string]bool{}
	}
	s.running[name] = true
	s.networks[name] = true
	if s.loopbacks[name] == nil {
		s.loopbacks[name] = map[int]net.Listener{}
	}

	// Nothing is listening on this port. The box is running; the port
	// is not.
	if s.refused[port] {
		return nil, fmt.Errorf("nothing is listening on port %d in the box", port)
	}

	// The service the scenario put on the box's own loopback, if it put
	// one there.
	if ln, ok := s.services[port]; ok {
		return net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	}

	ln, ok := s.loopbacks[name][port]
	if !ok {
		// The box's own port answers the way the box does.
		var err error
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, fmt.Errorf("listen for the box: %w", err)
		}
		go serve(ln, name, port)
		s.loopbacks[name][port] = ln
	}

	return net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
}

// Loopback puts a service on the box's own loopback, at a port.
//
// The machine cannot reach it from outside: only a connection made from
// inside the box can. It is what a service in a box looks like — most of
// them listen on the box's own 127.0.0.1, and nowhere else.
//
// The service says back what it is given: the scenario wants to see that
// the bytes travelled the whole way.
func (s *Stub) Loopback(port int) (net.Listener, error) {
	if err := checkPort(port); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.services == nil {
		s.services = map[int]net.Listener{}
	}
	if ln, ok := s.services[port]; ok {
		return ln, nil
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for the box's own service: %w", err)
	}
	go mirror(ln)
	s.services[port] = ln
	return ln, nil
}

// Start says the box is up.
//
// The stand-in has nothing to boot: it answers on the ports it is asked
// for, whenever it is asked. It is remembered as running all the same —
// the machine reports what it has running, and a stand-in that never said
// so would look like a machine that lost all its boxes.
//
// The box is on a network of its own from now on, the way it is on a
// real machine.
func (s *Stub) Start(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running == nil {
		s.running = map[string]bool{}
	}
	if s.networks == nil {
		s.networks = map[string]bool{}
	}
	s.running[name] = true
	s.networks[name] = true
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
//
// The box's network goes with it: a sleeping box holds nothing, the
// way it holds no container.
func (s *Stub) Stop(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for port, ln := range s.listeners[name] {
		ln.Close()
		delete(s.listeners[name], port)
	}
	delete(s.listeners, name)
	delete(s.running, name)
	delete(s.networks, name)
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
func (s *Stub) Exec(ctx context.Context, name string, spec ExecSpec, _ io.Reader, stdout, _ io.Writer) (int, error) {
	s.mu.Lock()
	s.running[name] = true
	s.mu.Unlock()

	// The window: the stand-in says what the terminal became, the way a
	// program inside a box notices that the window moved.
	if spec.Resize != nil {
		go func() {
			for size := range spec.Resize {
				fmt.Fprintf(stdout, "TNT local box %q (simulated) terminal is now %d %d\n", name, size.Rows, size.Cols)
			}
		}()
	}

	command := strings.TrimSpace(spec.Command)
	if command == "" {
		// A shell waits for the person at the keyboard, and so does
		// the stand-in: a session that ended the moment it began
		// would be nothing like a session.
		fmt.Fprintf(stdout, "TNT local box %q (simulated) ran: the login shell\n", name)
		if spec.TTY {
			fmt.Fprintf(stdout, "TNT local box %q (simulated) terminal is %d %d\n", name, spec.Height, spec.Width)
		}
		<-ctx.Done()
		return 0, nil
	}

	fmt.Fprintf(stdout, "TNT local box %q (simulated) ran: %s", name, command)
	if spec.User != "" {
		fmt.Fprintf(stdout, " (as %s)", spec.User)
	}
	fmt.Fprintln(stdout)

	if spec.TTY {
		fmt.Fprintf(stdout, "TNT local box %q (simulated) has a terminal\n", name)
		fmt.Fprintf(stdout, "TNT local box %q (simulated) terminal is %d %d\n", name, spec.Height, spec.Width)
	}

	// The one command whose answer is about the terminal itself: a
	// program in the box asks how big it is.
	if command == "stty size" {
		fmt.Fprintf(stdout, "%d %d\n", spec.Height, spec.Width)
	}

	for _, variable := range spec.Env {
		fmt.Fprintf(stdout, "TNT local box %q (simulated) has %s\n", name, variable)
	}

	if spec.AgentSocket != "" {
		fmt.Fprintf(stdout, "TNT local box %q (simulated) has SSH_AUTH_SOCK=%s\n",
			name, spec.AgentSocket)
	}

	if code, ok := exitStatus(command); ok {
		return code, nil
	}
	return 0, nil
}

// Program says where a program is in the stand-in's box.
//
// The stand-in has the one program a box is asked for most often, and
// nothing else: it is a stand-in, not a distribution.
func (s *Stub) Program(_ context.Context, _ string, name string) (string, error) {
	s.mu.Lock()
	missing := s.missing[name]
	s.mu.Unlock()

	if name == "sftp-server" && !missing {
		return "/usr/lib/ssh/sftp-server", nil
	}
	return "", fmt.Errorf("%w: %q", ErrNoProgram, name)
}

// Without says the stand-in's box does not have a program.
//
// It is how a scenario asks for a box whose rootfs is short of one: the
// program is what the box would run, and a box without it is a box
// without it.
func (s *Stub) Without(program string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.missing == nil {
		s.missing = map[string]bool{}
	}
	s.missing[program] = true
}

// AgentSocket makes a socket the stand-in's box can reach.
//
// The socket is in a directory of its own, and the path it is given is
// the one inside the box: the stand-in's box has no filesystem to put
// anything in.
func (s *Stub) AgentSocket(_ context.Context, _ string) (net.Listener, string, error) {
	dir, err := os.MkdirTemp("", "tnt-agent-")
	if err != nil {
		return nil, "", fmt.Errorf("make the agent's directory: %w", err)
	}

	ln, err := net.Listen("unix", filepath.Join(dir, "agent.sock"))
	if err != nil {
		return nil, "", fmt.Errorf("make the agent's socket: %w", err)
	}
	return ln, AgentPath, nil
}

// Socket makes a unix socket for a box.
//
// The stand-in's box has no filesystem to put anything in, so the
// socket is in a directory of its own — and the path it is given is
// the one inside the box.
func (s *Stub) Socket(_ context.Context, _ string, path string) (net.Listener, error) {
	clean, err := socketPath(path)
	if err != nil {
		return nil, err
	}

	dir, err := os.MkdirTemp("", "tnt-socket-")
	if err != nil {
		return nil, fmt.Errorf("make the socket's directory: %w", err)
	}

	ln, err := net.Listen("unix", filepath.Join(dir, "socket"))
	if err != nil {
		return nil, fmt.Errorf("make the socket %q: %w", clean, err)
	}
	return ln, nil
}

// Network says what the machine and a box look like to each other.
//
// The stand-in has no network of its own: the box and the machine that
// carries it are both on the loopback, and that is the whole of it.
//
// The network is still there, and it is the box's own: every box has one
// of its own, the way it has one on a real machine. Two boxes are on
// two networks, and neither of them is on the other's.
func (s *Stub) Network(_ context.Context, name string) (*Network, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.networks == nil {
		s.networks = map[string]bool{}
	}
	s.networks[name] = true

	return &Network{
		Name: NetworkName(name),
		Box:  "127.0.0.1",
		Host: "127.0.0.1",
	}, nil
}

// Networks returns the networks the machine has for its boxes.
//
// It is the machine's own answer, the way Running is: what the
// stand-in has is what it says.
func (s *Stub) Networks(_ context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	networks := []string{}
	for name := range s.networks {
		networks = append(networks, NetworkName(name))
	}
	return networks, nil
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
	s.networks = map[string]bool{}
	return nil
}

// Remove closes the box's listeners.
//
// The box's network goes with it: a box that is deleted is not a box,
// and the machine keeps nothing of it.
func (s *Stub) Remove(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for port, ln := range s.listeners[name] {
		ln.Close()
		delete(s.listeners[name], port)
	}
	delete(s.listeners, name)
	delete(s.running, name)
	delete(s.networks, name)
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

// mirror serves a listener that says back what it is given.
//
// It is the box's own service: the scenario wants to see that the bytes
// travelled the whole way.
func mirror(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go echo(conn)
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
