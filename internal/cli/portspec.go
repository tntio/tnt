package cli

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

// PortSpec is a parsed port mapping in the kubectl style.
//
// The syntax is [IP:][LOCAL_PORT:]REMOTE_PORT:
//
//	"8080:80"           local 8080, remote 80
//	":80"               local port picked automatically, remote 80
//	"80"                local 80, remote 80
//	"127.0.0.1:8080:80" bind to 127.0.0.1, local 8080, remote 80
type PortSpec struct {
	// BindIP is the local address to listen on. Empty means 127.0.0.1.
	BindIP string
	// LocalPort is the local port to listen on. 0 means pick a free one.
	LocalPort int
	// RemotePort is the port inside the box to connect to.
	RemotePort int
}

// Host returns the local address to bind to, defaulting to 127.0.0.1.
//
// Binding to loopback by default is deliberate: a forwarded port is
// usually something local — a dev server, a database — and exposing it on
// every interface by accident is not a good default.
func (p PortSpec) Host() string {
	if p.BindIP == "" {
		return "127.0.0.1"
	}
	return p.BindIP
}

// Address returns the local listen address.
func (p PortSpec) Address() string {
	return net.JoinHostPort(p.Host(), strconv.Itoa(p.LocalPort))
}

// ParsePortSpec parses a kubectl-style port mapping.
func ParsePortSpec(spec string) (PortSpec, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return PortSpec{}, fmt.Errorf("port mapping is required")
	}

	parts := strings.Split(spec, ":")

	var p PortSpec
	switch len(parts) {
	case 1:
		// "REMOTE" — local port mirrors the remote one.
		remote, err := parsePort(parts[0], "remote")
		if err != nil {
			return PortSpec{}, err
		}
		p = PortSpec{RemotePort: remote, LocalPort: remote}

	case 2:
		// "LOCAL:REMOTE" — the local part may be empty.
		local, err := parsePort(parts[0], "local")
		if err != nil {
			return PortSpec{}, err
		}
		remote, err := parsePort(parts[1], "remote")
		if err != nil {
			return PortSpec{}, err
		}
		p = PortSpec{LocalPort: local, RemotePort: remote}

	case 3:
		// "IP:LOCAL:REMOTE"
		p.BindIP = parts[0]
		if p.BindIP == "" {
			return PortSpec{}, fmt.Errorf("invalid port mapping %q", spec)
		}
		local, err := parsePort(parts[1], "local")
		if err != nil {
			return PortSpec{}, err
		}
		remote, err := parsePort(parts[2], "remote")
		if err != nil {
			return PortSpec{}, err
		}
		p = PortSpec{BindIP: p.BindIP, LocalPort: local, RemotePort: remote}

	default:
		return PortSpec{}, fmt.Errorf("invalid port mapping %q", spec)
	}

	// The remote port is the whole point of the mapping — it has to be
	// there. The local port may be 0, which means "pick a free one".
	if p.RemotePort == 0 {
		return PortSpec{}, fmt.Errorf("invalid port mapping %q: the remote port is required", spec)
	}

	return p, nil
}

// parsePort parses a single port number. An empty string means 0.
func parsePort(s, which string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid %s port %q", which, s)
	}
	if n < 0 || n > 65535 {
		return 0, fmt.Errorf("%s port %d is out of range", which, n)
	}
	return n, nil
}
