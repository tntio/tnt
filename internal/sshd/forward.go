package sshd

import (
	"context"
	"net"
	"strconv"
	"sync"

	"github.com/gliderlabs/ssh"
	gossh "golang.org/x/crypto/ssh"

	"gitea.com/tnthub/tnt/internal/sandbox"
)

// The reverse port forward.
//
// The client asks the machine to listen, and every connection that
// comes to that listener is carried back over the SSH connection to the
// client, which dials the address the person asked for. It is Coder's
// shape, word for word: the far side opens a channel per connection,
// and the bytes go both ways.
//
// The difference is where the machine listens. Coder's agent *is* the
// workspace, so the port it opens is the workspace's own localhost. In
// tnt the box is a container and the machine is the host that carries
// it: a port that belongs to the box is the box's own address, and a
// port that is forwarded *from* the box is the machine's — at the
// address the box reaches the machine at. Only the box's own
// connections are served: a box that could reach another box's way out
// would be reaching into another project.

// forwarder holds the listeners the clients asked for.
//
// The key is the box the listener belongs to and the address the client
// asked for: two boxes on the same machine may ask for the same name,
// and each of them gets its own.
type forwarder struct {
	mu       sync.Mutex
	forwards map[string]net.Listener
}

// newForwarder returns a forwarder with nothing in it.
func newForwarder() *forwarder {
	return &forwarder{forwards: map[string]net.Listener{}}
}

// put remembers a listener under a key.
func (f *forwarder) put(key string, ln net.Listener) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forwards[key] = ln
}

// forget takes a listener away without closing it.
//
// The listener is closed by whoever made it; this only says that it is
// not there any more.
func (f *forwarder) forget(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.forwards, key)
}

// take takes a listener away and closes it.
//
// A listener that is not there is not an error: the client asked for it
// to be closed, and it is closed.
func (f *forwarder) take(key string) {
	f.mu.Lock()
	ln, ok := f.forwards[key]
	delete(f.forwards, key)
	f.mu.Unlock()

	if ok {
		ln.Close()
	}
}

// handleTCPIPForward answers the client's request to listen on the far
// side.
//
// The listener is on the machine, at the address the box reaches the
// machine at: the box cannot reach the machine's own loopback — it is
// a container with a network of its own — and the machine's other
// addresses are not the box's business. What the client asked for is
// the name of the port.
func (s *Server) handleTCPIPForward(ctx ssh.Context, _ *ssh.Server, req *gossh.Request) (bool, []byte) {
	conn, ok := ctx.Value(ssh.ContextKeyConn).(*gossh.ServerConn)
	if !ok {
		return false, nil
	}

	var payload struct {
		Addr string
		Port uint32
	}
	if err := gossh.Unmarshal(req.Payload, &payload); err != nil {
		s.logf("the forwarding request cannot be read: %v", err)
		return false, nil
	}

	box, _ := ctx.Value(boxKey{}).(string)
	if box == "" {
		s.logf("a forwarding request arrived without a box")
		return false, nil
	}
	if payload.Port > 65535 {
		return false, nil
	}

	network, err := s.Sandbox.Network(ctx, box)
	if err != nil {
		s.logf("could not ask the box %s about the network: %v", box, err)
		return false, nil
	}

	host := network.Host
	if host == "" {
		host = "0.0.0.0"
	}
	address := net.JoinHostPort(host, strconv.Itoa(int(payload.Port)))

	listener, err := net.Listen("tcp", address)
	if err != nil {
		s.logf("could not listen on %s for the box %s: %v", address, box, err)
		return false, nil
	}

	key := forwardKey(box, payload.Addr, int(payload.Port))
	s.forwards.put(key, listener)
	if network.Name == "" {
		s.logf("the box %s has a forward on %s", box, address)
	} else {
		s.logf("the box %s has a forward on %s (network %s)", box, address, network.Name)
	}

	// The port that was opened: a client that asked for port 0 is told
	// which port it got, and the channel says the same.
	port := uint32(listener.Addr().(*net.TCPAddr).Port)

	// The listener belongs to the connection that asked for it: when
	// the connection goes, the listener goes with it.
	go func() {
		<-ctx.Done()
		listener.Close()
	}()

	go s.acceptForwarded(ctx, conn, box, network, listener, key, forwardedTCP{
		// The client recognizes the channel by the address it asked
		// for, so that is what the channel says.
		Addr: payload.Addr,
		Port: port,
	})

	return true, gossh.Marshal(&forwardedSuccess{port})
}

// handleStreamLocalForward answers the client's request for a socket on
// the far side.
//
// The socket is in the box's own rootfs, so the box reaches it at the
// path the client asked for — which is what makes it the box's socket
// and not the machine's.
func (s *Server) handleStreamLocalForward(ctx ssh.Context, _ *ssh.Server, req *gossh.Request) (bool, []byte) {
	conn, ok := ctx.Value(ssh.ContextKeyConn).(*gossh.ServerConn)
	if !ok {
		return false, nil
	}

	var payload struct {
		SocketPath string
	}
	if err := gossh.Unmarshal(req.Payload, &payload); err != nil {
		s.logf("the socket request cannot be read: %v", err)
		return false, nil
	}

	box, _ := ctx.Value(boxKey{}).(string)
	if box == "" {
		s.logf("a socket request arrived without a box")
		return false, nil
	}

	listener, err := s.Sandbox.Socket(ctx, box, payload.SocketPath)
	if err != nil {
		s.logf("could not make the socket %q in the box %s: %v", payload.SocketPath, box, err)
		return false, nil
	}

	key := forwardKey(box, payload.SocketPath, 0)
	s.forwards.put(key, listener)
	s.logf("the box %s has a socket at %s", box, payload.SocketPath)

	// The socket belongs to the connection that asked for it: when the
	// connection goes, the socket goes with it.
	go func() {
		<-ctx.Done()
		listener.Close()
	}()

	go s.acceptSocket(ctx, conn, box, listener, key, payload.SocketPath)

	return true, nil
}

// acceptForwarded serves what comes to a listener.
//
// Every connection gets a channel of its own back to the client, and
// the bytes go both ways.
func (s *Server) acceptForwarded(ctx context.Context, conn *gossh.ServerConn, box string, network *sandbox.Network, listener net.Listener, key string, address forwardedTCP) {
	defer listener.Close()
	defer s.forwards.forget(key)

	for {
		local, err := listener.Accept()
		if err != nil {
			return
		}
		go s.serveForwarded(ctx, conn, box, network, local, address)
	}
}

// serveForwarded carries one connection back to the client.
func (s *Server) serveForwarded(ctx context.Context, conn *gossh.ServerConn, box string, network *sandbox.Network, local net.Conn, address forwardedTCP) {
	origin, port, err := net.SplitHostPort(local.RemoteAddr().String())
	if err != nil {
		local.Close()
		return
	}

	// Only the box's own connections are served. The machine carries
	// many boxes, and a box that could reach another box's way out
	// would be reaching into another project.
	if !s.belongsToBox(ctx, box, network, origin) {
		s.logf("a connection to the forward of the box %s came from %s, which is not the box", box, origin)
		local.Close()
		return
	}

	address.OriginAddr = origin
	address.OriginPort = uint32(atoiOrZero(port))

	channel, reqs, err := conn.OpenChannel("forwarded-tcpip", gossh.Marshal(&address))
	if err != nil {
		s.logf("could not open a channel for the forward of the box %s: %v", box, err)
		local.Close()
		return
	}
	go gossh.DiscardRequests(reqs)

	relay(channel, local)
}

// acceptSocket serves what comes to a socket.
func (s *Server) acceptSocket(ctx context.Context, conn *gossh.ServerConn, box string, listener net.Listener, key string, path string) {
	defer listener.Close()
	defer s.forwards.forget(key)

	for {
		local, err := listener.Accept()
		if err != nil {
			return
		}
		go s.serveSocket(ctx, conn, box, local, path)
	}
}

// serveSocket carries one connection on the socket back to the client.
func (s *Server) serveSocket(ctx context.Context, conn *gossh.ServerConn, box string, local net.Conn, path string) {
	payload := gossh.Marshal(&forwardedSocket{SocketPath: path})

	channel, reqs, err := conn.OpenChannel("forwarded-streamlocal@openssh.com", payload)
	if err != nil {
		s.logf("could not open a channel for the socket of the box %s: %v", box, err)
		local.Close()
		return
	}
	go gossh.DiscardRequests(reqs)

	relay(channel, local)
}

// belongsToBox says whether an address is the box's own.
//
// The box may have been started again and have a new address since the
// forward was made, so a name that does not match is looked up again
// before it is refused.
func (s *Server) belongsToBox(ctx context.Context, box string, network *sandbox.Network, origin string) bool {
	if origin == network.Box {
		return true
	}

	fresh, err := s.Sandbox.Network(ctx, box)
	if err != nil {
		return false
	}
	return origin == fresh.Box
}

// handleCancelForward answers the client's request to stop listening.
func (s *Server) handleCancelForward(ctx ssh.Context, _ *ssh.Server, req *gossh.Request) (bool, []byte) {
	box, _ := ctx.Value(boxKey{}).(string)
	if box == "" {
		return true, nil
	}

	switch req.Type {
	case "cancel-tcpip-forward":
		var payload struct {
			Addr string
			Port uint32
		}
		if err := gossh.Unmarshal(req.Payload, &payload); err != nil {
			return true, nil
		}
		s.forwards.take(forwardKey(box, payload.Addr, int(payload.Port)))

	case "cancel-streamlocal-forward@openssh.com":
		var payload struct {
			SocketPath string
		}
		if err := gossh.Unmarshal(req.Payload, &payload); err != nil {
			return true, nil
		}
		s.forwards.take(forwardKey(box, payload.SocketPath, 0))
	}

	return true, nil
}

// forwardKey is what a listener is remembered under.
//
// It is the box and the address the client asked for: the machine
// carries many boxes, and each of them may ask for the same name.
func forwardKey(box, addr string, port int) string {
	if port == 0 {
		return box + "|" + addr
	}
	return box + "|" + net.JoinHostPort(addr, strconv.Itoa(port))
}

// forwardedTCP is the address a forwarded channel carries.
//
// It is the shape the SSH protocol gives a "forwarded-tcpip" channel.
type forwardedTCP struct {
	Addr       string
	Port       uint32
	OriginAddr string
	OriginPort uint32
}

// forwardedSocket is the path a forwarded socket channel carries.
//
// It is the shape the SSH protocol gives a
// "forwarded-streamlocal@openssh.com" channel.
type forwardedSocket struct {
	SocketPath string
}

// forwardedSuccess is the answer to a request to listen.
//
// The port is the one that was opened: a client that asked for port 0
// is told which port it got.
type forwardedSuccess struct {
	Port uint32
}

// atoiOrZero reads a number, and says 0 when it is not one.
func atoiOrZero(text string) int {
	number, err := strconv.Atoi(text)
	if err != nil {
		return 0
	}
	return number
}
