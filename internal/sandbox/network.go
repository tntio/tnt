package sandbox

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// The machine and the box, as they look to each other.
//
// A box is a container on the machine that carries it, and it is on a
// network of its own: no other box on this machine is on that network,
// so no other box can reach it. The container has an address of its own
// there, and the machine has an address the container reaches it at: the
// two are neighbours on one network, and neither of them is the other.
//
// It matters for the ports: a port that is forwarded *to* a box is the
// box's own address, and a port that is forwarded *from* a box is the
// machine's. Getting them the wrong way round sends a request to the
// machine instead of to the box.

// Network says what the machine and a box look like to each other.
func (m *Manager) Network(ctx context.Context, name string) (*Network, error) {
	b := m.boxFor(name)

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := m.startLocked(ctx, b, name); err != nil {
		return nil, err
	}

	ip, gateway, err := m.network(ctx, b)
	if err != nil {
		return nil, err
	}
	return &Network{Name: NetworkName(b.id), Box: ip, Host: gateway}, nil
}

// network asks the runtime what the box's address is, and what address
// the box reaches the machine at.
//
// Both are the ones of the box's own network: the machine is at that
// network's gateway, and the box is at an address of its own on it. The
// machine's loopback is not one of them — the box cannot reach it.
func (m *Manager) network(ctx context.Context, b *box) (ip string, gateway string, err error) {
	out, err := m.podman(ctx, "inspect", b.name, "--format", inspectNetwork(NetworkName(b.id)))
	if err != nil {
		return "", "", fmt.Errorf("ask the runtime about the box %q: %w", b.name, err)
	}

	parts := strings.SplitN(strings.TrimSpace(string(out)), "|", 2)
	if len(parts) < 2 || parts[0] == "" {
		return "", "", fmt.Errorf("the box %q has no address of its own", b.name)
	}
	return parts[0], parts[1], nil
}

// inspectNetwork is the podman template that says where a box is.
//
// A box is on a network of its own, and its address is on that network:
// the runtime keeps it in the network's own entry, and not at the top
// level, where the default network's address would be. An older runtime
// that knows only the top level is asked as well — it is the same
// address, said in the older way.
func inspectNetwork(network string) string {
	return fmt.Sprintf(`{{$n := index .NetworkSettings.Networks %q}}`+
		`{{if $n}}{{$n.IPAddress}}|{{$n.Gateway}}`+
		`{{else}}{{.NetworkSettings.IPAddress}}|{{.NetworkSettings.Gateway}}{{end}}`, network)
}

// inspectAddress is the podman template that says where a box is.
//
// It is the address of the box on its own network, and it is the same
// address the network template above names — without the gateway, for
// the callers that want only the address.
func inspectAddress(network string) string {
	return fmt.Sprintf(`{{$n := index .NetworkSettings.Networks %q}}`+
		`{{if $n}}{{$n.IPAddress}}{{else}}{{.NetworkSettings.IPAddress}}{{end}}`, network)
}

// maxSocketPath is how long a socket's path may be.
//
// The path is a fixed-size field in the system calls that make a
// socket, and it is the *machine's* own path that has to fit: it is
// longer than the path inside the box, because the box's directory is
// under it.
const maxSocketPath = 103

// socketTooLong says whether a path is too long for a socket.
func socketTooLong(path string) bool {
	return len(path) > maxSocketPath
}

// Socket makes a unix socket inside a box, at the path that was asked
// for.
//
// The socket is in the box's own rootfs, so the box reaches it at the
// path the caller gave. The machine's own path to it is longer — and a
// socket's path is a fixed-size field, so a long one is refused.
func (m *Manager) Socket(ctx context.Context, name, path string) (net.Listener, error) {
	b := m.boxFor(name)

	b.mu.Lock()
	defer b.mu.Unlock()

	if err := m.startLocked(ctx, b, name); err != nil {
		return nil, err
	}

	clean, err := socketPath(path)
	if err != nil {
		return nil, err
	}

	onDisk := filepath.Join(b.rootfs, filepath.FromSlash(strings.TrimPrefix(clean, "/")))
	if socketTooLong(onDisk) {
		return nil, fmt.Errorf("the socket %q in the box %q has too long a path: %d characters, and a socket's path holds %d",
			clean, name, len(onDisk), maxSocketPath)
	}

	if err := os.MkdirAll(filepath.Dir(onDisk), 0o700); err != nil {
		return nil, fmt.Errorf("make the socket's directory in the box %q: %w", name, err)
	}

	// A socket that is already there belongs to a session that is
	// gone. It is taken away, so the new one can have the name.
	if err := os.Remove(onDisk); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("take away the old socket in the box %q: %w", name, err)
	}

	listener, err := net.Listen("unix", onDisk)
	if err != nil {
		return nil, fmt.Errorf("make the socket %q in the box %q: %w", clean, name, err)
	}
	return listener, nil
}

// socketPath says whether a path is one a socket can have inside a box.
//
// A path that goes up and out of the box is refused: the socket is the
// box's, and the box's filesystem is where it belongs.
func socketPath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("the socket's path is empty")
	}
	if !strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("the socket's path %q is not an absolute path", path)
	}

	clean := filepath.Clean(path)
	if clean != "/" && strings.HasPrefix(clean, "/../") {
		return "", fmt.Errorf("the socket's path %q goes out of the box", path)
	}
	if clean == "/.." || strings.Contains(clean, "/../") {
		return "", fmt.Errorf("the socket's path %q goes out of the box", path)
	}
	return clean, nil
}
