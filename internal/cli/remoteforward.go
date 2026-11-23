package cli

import (
	"context"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"

	gossh "golang.org/x/crypto/ssh"
)

// The remote port forward.
//
// The machine listens, and every connection that comes to the listener
// travels back over the SSH connection to this machine, where it is
// handed to the address that was asked for.
//
// It is Coder's shape, word for word: the client asks the far side to
// listen, the far side opens a channel per connection, and the bytes go
// both ways.

// remoteForwardTCP is a port on the far side and an address here.
//
// The format is remote_port:local_address:local_port.
var remoteForwardTCP = regexp.MustCompile(`^(\d+):(.+):(\d+)$`)

// remoteForwardUnix is a socket on the far side and a socket here.
//
// The format is remote_socket_path:local_socket_path.
var remoteForwardUnix = regexp.MustCompile(`^(\/.+):(\/.+)$`)

// remoteForward is one port that is forwarded from the far side.
type remoteForward struct {
	// local is where the connections go on this machine.
	local net.Addr
	// remote is the address the far side is asked to listen on.
	remote net.Addr
}

// parseRemoteForwards reads the remote forwards of a command line.
//
// A forward that is written wrongly is a mistake in the command line,
// and it is said so before anything is opened.
func parseRemoteForwards(specs []string) ([]remoteForward, error) {
	forwards := make([]remoteForward, 0, len(specs))
	for _, spec := range specs {
		forward, err := parseRemoteForward(spec)
		if err != nil {
			return nil, err
		}
		forwards = append(forwards, forward)
	}
	return forwards, nil
}

// parseRemoteForward reads one remote forward.
//
// The two shapes are Coder's: a port on the far side and an address
// here, or a socket on each side.
func parseRemoteForward(spec string) (remoteForward, error) {
	if m := remoteForwardTCP.FindStringSubmatch(spec); m != nil {
		return parseRemoteForwardTCP(m)
	}
	if m := remoteForwardUnix.FindStringSubmatch(spec); m != nil {
		return parseRemoteForwardUnix(m)
	}
	return remoteForward{}, fmt.Errorf(
		"a remote forward is remote_port:local_address:local_port, or a path on each side, got %q", spec)
}

// parseRemoteForwardTCP reads a forward of a port to an address.
//
// The far side is asked to listen on its own loopback: the machine
// decides for itself where the box reaches it.
func parseRemoteForwardTCP(m []string) (remoteForward, error) {
	remotePort, err := strconv.Atoi(m[1])
	if err != nil {
		return remoteForward{}, fmt.Errorf("the remote port is not a number: %q", m[1])
	}
	if remotePort < 1 || remotePort > 65535 {
		return remoteForward{}, fmt.Errorf("the remote port %d is not a port", remotePort)
	}

	localAddress, err := net.ResolveIPAddr("ip", m[2])
	if err != nil {
		return remoteForward{}, fmt.Errorf("the local address %q is not an address", m[2])
	}
	localPort, err := strconv.Atoi(m[3])
	if err != nil {
		return remoteForward{}, fmt.Errorf("the local port is not a number: %q", m[3])
	}
	if localPort < 1 || localPort > 65535 {
		return remoteForward{}, fmt.Errorf("the local port %d is not a port", localPort)
	}

	return remoteForward{
		local: &net.TCPAddr{IP: localAddress.IP, Port: localPort},
		remote: &net.TCPAddr{
			IP:   net.ParseIP("127.0.0.1"),
			Port: remotePort,
		},
	}, nil
}

// parseRemoteForwardUnix reads a forward of a socket to a socket.
//
// The socket on the far side is the box's own: it is made in the box's
// filesystem, so the box reaches it at the path that was asked for.
func parseRemoteForwardUnix(m []string) (remoteForward, error) {
	return remoteForward{
		local:  &net.UnixAddr{Name: m[2], Net: "unix"},
		remote: &net.UnixAddr{Name: m[1], Net: "unix"},
	}, nil
}

// describe says what the forward is, for a person to read.
//
// The far side decides where it listens, so the port is all the client
// can say about it.
func (f remoteForward) describe() string {
	if f.remote.Network() == "unix" {
		return f.remote.String()
	}

	_, port, err := net.SplitHostPort(f.remote.String())
	if err != nil {
		return f.remote.String()
	}
	return "port " + port
}

// sshRemoteForward asks the far side to listen, and carries what comes
// to the listener back here.
//
// Every connection that comes to the listener is handed to the address
// on this machine, and the bytes go both ways.
func sshRemoteForward(ctx context.Context, stderr io.Writer, client *gossh.Client, forward remoteForward) error {
	listener, err := client.Listen(forward.remote.Network(), forward.remote.String())
	if err != nil {
		return fmt.Errorf("the machine could not listen on %s: %w", forward.remote, err)
	}

	go func() {
		for {
			remote, err := listener.Accept()
			if err != nil {
				return
			}

			go func() {
				defer remote.Close()

				local, err := net.Dial(forward.local.Network(), forward.local.String())
				if err != nil {
					fmt.Fprintf(stderr, "tnt box ssh: the forward could not reach %s: %v\n", forward.local, err)
					return
				}
				defer local.Close()

				relayBytes(local, remote)
			}()
		}
	}()

	return nil
}
