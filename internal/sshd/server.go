// Package sshd is the machine's SSH endpoint.
//
// A machine carries boxes, and a person who wants into one does not
// need an sshd inside it: the machine speaks the SSH protocol itself,
// and the session it opens runs a command **in the box** — the box's
// own filesystem, the box's own processes, the box's own network.
//
// **The endpoint does not listen on a socket.** Nothing on the network
// can reach it. The connections come from the publisher: a publish that
// wants a box's shell hands its tunnel over, and the box the tunnel
// belongs to comes with it.
//
// That is the whole of the isolation story on this side: the box is
// named by the tunnel, not by the name on the SSH login. A machine
// carries many boxes, and a login name is something the client chose —
// the publish is something the platform checked.
package sshd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/gliderlabs/ssh"
	gossh "golang.org/x/crypto/ssh"

	"gitea.com/tnthub/tnt/internal/sandbox"
)

// dialTimeout is how long the machine waits for the box to answer.
//
// The box is on the machine's own network, one hop away: it either
// answers at once or it is not there.
const dialTimeout = 10 * time.Second

// handOverTimeout is how long a connection waits to be picked up.
//
// The endpoint is not busy: it takes a connection as it comes. The
// timeout is only there so that a connection nobody takes does not hang
// around for ever.
const handOverTimeout = 30 * time.Second

// Conn is a connection that knows which box it is for.
//
// The box comes with the connection, not with the login name: only the
// tunnel knows which box a session belongs to.
type Conn struct {
	net.Conn
	// Box is the box the session runs in.
	Box string
}

// boxKey is the context key the box is kept under.
type boxKey struct{}

// Server is the machine's SSH endpoint.
//
// It serves the SSH protocol and runs the sessions in the boxes.
type Server struct {
	// Sandbox runs the commands. It is the machine's half of a box.
	Sandbox sandbox.Sandbox

	// HostKey is the key the server presents.
	//
	// It belongs to the machine, not to a box: every box the machine
	// carries is reached with the same key, and the key stays the same
	// across restarts, so a client's known_hosts does not go stale every
	// time the machine comes back.
	HostKey gossh.Signer

	// Logf writes a line to the log. nil means no logging.
	Logf func(format string, args ...any)

	conns chan Conn

	// forwards holds the listeners the clients asked for.
	forwards *forwarder

	mu     sync.Mutex
	closed bool
	done   chan struct{}
}

// New returns an endpoint.
//
// The host key may be nil: the server will then make one for this run,
// which is enough to talk to a client that does not check it.
func New(sb sandbox.Sandbox, hostKey gossh.Signer) *Server {
	return &Server{
		Sandbox:  sb,
		HostKey:  hostKey,
		conns:    make(chan Conn, 16),
		forwards: newForwarder(),
		done:     make(chan struct{}),
	}
}

// Accept hands a connection to the endpoint.
//
// The box is the one the session belongs to: the publisher knows it,
// because the publish is the box's.
func (s *Server) Accept(box string, conn net.Conn) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		conn.Close()
		return
	}

	c := Conn{Conn: conn, Box: box}
	select {
	case s.conns <- c:
	case <-s.done:
		conn.Close()
	case <-time.After(handOverTimeout):
		s.logf("nobody took the connection for the box %s", box)
		conn.Close()
	}
}

// Serve runs the endpoint until it is closed.
//
// The listener it serves is not a socket: it is the queue of the
// connections the publisher handed over.
func (s *Server) Serve(ctx context.Context) error {
	listener := &listener{conns: s.conns, done: s.done, addr: &net.TCPAddr{}}

	srv := &ssh.Server{
		Handler: s.session,
		ServerConfigCallback: func(ssh.Context) *gossh.ServerConfig {
			// The trust is in the tunnel: the client proved which
			// project it is with a certificate the platform signed, and
			// the publish says which box that project may go into.
			// Asking again here would only be a second and weaker way
			// of saying the same thing.
			return &gossh.ServerConfig{NoClientAuth: true}
		},
		ConnCallback: func(ctx ssh.Context, conn net.Conn) net.Conn {
			if c, ok := conn.(*Conn); ok {
				ctx.SetValue(boxKey{}, c.Box)
			}
			return conn
		},
		// A terminal is always given: the client asked for one, and
		// the box is a machine — it can have one.
		PtyCallback: func(ssh.Context, ssh.Pty) bool { return true },
		ChannelHandlers: map[string]ssh.ChannelHandler{
			// The session channel is the usual one. The other is a
			// forwarded port: the client wants to reach a port of
			// the box.
			"session":      ssh.DefaultSessionHandler,
			"direct-tcpip": s.forward,
		},
		SubsystemHandlers: map[string]ssh.SubsystemHandler{
			// sftp is a program, not a daemon: it runs inside the
			// box, so the files are the box's own.
			"sftp": s.sftp,
		},
		RequestHandlers: map[string]ssh.RequestHandler{
			// The client wants a port on the far side: the machine
			// listens, and every connection that comes to it is
			// carried back over this connection.
			"tcpip-forward":                          s.handleTCPIPForward,
			"cancel-tcpip-forward":                   s.handleCancelForward,
			"streamlocal-forward@openssh.com":        s.handleStreamLocalForward,
			"cancel-streamlocal-forward@openssh.com": s.handleCancelForward,
		},
	}
	if s.HostKey != nil {
		srv.AddHostKey(s.HostKey)
	}

	go func() {
		<-ctx.Done()
		s.Close()
	}()

	err := srv.Serve(listener)
	if errors.Is(err, io.EOF) || errors.Is(err, ssh.ErrServerClosed) {
		return nil
	}
	return err
}

// Close stops the endpoint.
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	close(s.done)
	return nil
}

// session runs one SSH session in a box.
//
// The command is the session's: what the client asked to run, or
// nothing at all — which means the box's login shell.
func (s *Server) session(sess ssh.Session) {
	box, _ := sess.Context().Value(boxKey{}).(string)
	if box == "" {
		// A connection without a box is not a session. Every
		// connection comes from a publish, and every publish is a box.
		s.logf("a connection arrived without a box")
		_ = sess.Exit(1)
		return
	}

	spec := sandbox.ExecSpec{
		Command: sess.RawCommand(),
		Env:     sess.Environ(),
		// The name on the login says which *user* the session runs as.
		// It never says which box: the box is the tunnel's, and the
		// tunnel is what the platform checked.
		User: sess.User(),
	}
	if pty, windows, ok := sess.Pty(); ok {
		spec.TTY = true
		spec.Term = pty.Term
		spec.Width = pty.Window.Width
		spec.Height = pty.Window.Height
		// The window has to be read: the channel it comes in has room
		// for one message, and a client that resizes its window would
		// block on the second one.
		resize := make(chan sandbox.Window, 1)
		spec.Resize = resize
		go s.applyWindows(windows, resize)
	}
	if spec.Term != "" {
		// The terminal's type is part of the pty request, not of the
		// environment: the command has to be told separately.
		spec.Env = append(spec.Env, "TERM="+spec.Term)
	}

	ctx, cancel := context.WithCancel(sess.Context())
	defer cancel()

	// The client's ssh agent, if it asked for one: the box gets a
	// socket, and every connection to it goes back to the client.
	if ssh.AgentRequested(sess) {
		s.forwardAgent(ctx, sess, box, &spec)
	}

	// A signal from the client ends the session. It cannot be handed
	// to the process inside the box — the runtime's exec has no way of
	// saying it — so the session ends instead, and the machine says so
	// rather than pretending the signal was delivered.
	signals := make(chan ssh.Signal, 1)
	sess.Signals(signals)
	defer sess.Signals(nil)

	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case <-done:
				return
			case sig, ok := <-signals:
				if !ok {
					return
				}
				s.logf("the client sent %s — the session ends", sig)
				cancel()
			}
		}
	}()

	code, err := s.Sandbox.Exec(ctx, box, spec, sess, sess, sess.Stderr())
	if err != nil {
		s.logf("could not run the command in the box %s: %v", box, err)
		_ = sess.Exit(255)
		return
	}
	_ = sess.Exit(code)
}

// applyWindows hands the window's changes to the command in the box.
//
// Only the last size matters: a size that has not been taken yet is
// stale, and it is dropped rather than passed on.
func (s *Server) applyWindows(windows <-chan ssh.Window, out chan sandbox.Window) {
	for w := range windows {
		size := sandbox.Window{Rows: int(w.Height), Cols: int(w.Width)}
		select {
		case out <- size:
		default:
			// The last size is still waiting for the command to take
			// it. It is stale now, so it goes.
			select {
			case <-out:
			default:
			}
			select {
			case out <- size:
			default:
			}
		}
	}
}

// forward opens a channel into a port of the box.
//
// The target is a port *inside the box*: the address the client wrote,
// and not the machine's. The client asked for a port from where it sits,
// and inside the box that is what it means.
//
// **The connection is made from inside the box.** The box has a network
// of its own, and what is on its loopback is not on the machine's: a
// service that listens on 127.0.0.1 inside the box is invisible from out
// there, and most of the services in a box look like that. So the box is
// the one that dials — the address the client wrote is the box's own.
//
// It is Coder's shape and Kubernetes' shape: the far side is the one that
// dials.
func (s *Server) forward(srv *ssh.Server, conn *gossh.ServerConn, newChan gossh.NewChannel, ctx ssh.Context) {
	var data struct {
		DestAddr   string
		DestPort   uint32
		OriginAddr string
		OriginPort uint32
	}
	if err := gossh.Unmarshal(newChan.ExtraData(), &data); err != nil {
		newChan.Reject(gossh.ConnectionFailed, "the forwarding request cannot be read")
		return
	}

	box, _ := ctx.Value(boxKey{}).(string)
	if box == "" {
		newChan.Reject(gossh.ConnectionFailed, "the connection carries no box")
		return
	}

	port := int(data.DestPort)
	if port < 1 || port > 65535 {
		newChan.Reject(gossh.ConnectionFailed, "that is not a port")
		return
	}

	local, err := s.Sandbox.Dial(ctx, box, data.DestAddr, port)
	if err != nil {
		newChan.Reject(gossh.ConnectionFailed, err.Error())
		return
	}

	ch, reqs, err := newChan.Accept()
	if err != nil {
		local.Close()
		return
	}
	go gossh.DiscardRequests(reqs)

	relay(ch, local)
}

// sftp serves the sftp subsystem.
//
// The files are the box's own: the sftp server runs *inside* the box,
// so it sees the box's filesystem, the box's users and the box's
// permissions. The box needs no sshd for this — sftp-server is a
// program that is run per session, not a daemon that waits.
func (s *Server) sftp(sess ssh.Session) {
	box, _ := sess.Context().Value(boxKey{}).(string)
	if box == "" {
		s.logf("a connection arrived without a box")
		_ = sess.Exit(1)
		return
	}

	program, err := s.Sandbox.Program(sess.Context(), box, "sftp-server")
	if err != nil {
		s.logf("the box %s cannot serve sftp: %v", box, err)

		// The client is told too, in the session's own words: a client
		// that only hears "Connection closed" takes it for a network
		// that went away.
		if errors.Is(err, sandbox.ErrNoProgram) {
			fmt.Fprintln(sess.Stderr(), "this box has no sftp server: sftp-server is not installed in it")
		} else {
			fmt.Fprintf(sess.Stderr(), "the box's sftp server could not be run: %v\n", err)
		}
		_ = sess.Exit(1)
		return
	}

	spec := sandbox.ExecSpec{
		// The shell runs the program and gives way to it: the sftp
		// server owns the session's streams from then on.
		Command: "exec " + program,
		User:    sess.User(),
	}

	ctx, cancel := context.WithCancel(sess.Context())
	defer cancel()

	code, err := s.Sandbox.Exec(ctx, box, spec, sess, sess, sess.Stderr())
	if err != nil {
		s.logf("could not run the sftp server in the box %s: %v", box, err)
		_ = sess.Exit(255)
		return
	}
	_ = sess.Exit(code)
}

// forwardAgent gives the box a way to the client's ssh agent.
//
// The socket is in the box, so a process inside the box reaches it at
// the path it is told. Every connection to that socket becomes a
// channel back to the client, which serves it from the client's own
// agent.
//
// The agent is the client's own: the client asks for it and the client
// serves it. The machine carries the bytes and nothing else — it never
// sees a key.
func (s *Server) forwardAgent(ctx context.Context, sess ssh.Session, box string, spec *sandbox.ExecSpec) {
	listener, path, err := s.Sandbox.AgentSocket(ctx, box)
	if err != nil {
		s.logf("could not make the agent's socket in the box %s: %v", box, err)
		return
	}

	spec.AgentSocket = path
	go ssh.ForwardAgentConnections(listener, sess)
}

// relay carries bytes in both directions until either side is done.
func relay(ch gossh.Channel, conn net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		_, _ = io.Copy(ch, conn)
		_ = ch.CloseWrite()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(conn, ch)
		_ = conn.Close()
	}()

	wg.Wait()
}

// logf writes one log line, if logging is on.
func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// listener hands the endpoint the connections the publisher fed it.
//
// It is not a socket. Nothing can connect to it from the network: the
// only way in is a tunnel the platform opened for a box.
type listener struct {
	conns chan Conn
	done  chan struct{}
	addr  net.Addr
}

// Accept waits for the next connection.
func (l *listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return &c, nil
	case <-l.done:
		return nil, io.EOF
	}
}

// Close stops the listener.
func (l *listener) Close() error {
	return nil
}

// Addr says where the listener would be, if it were a socket.
//
// There is no socket: the address is a formality the SSH library asks
// for, and it says so.
func (l *listener) Addr() net.Addr {
	return l.addr
}

// String describes the endpoint.
func (s *Server) String() string {
	return "the SSH endpoint of this machine"
}
