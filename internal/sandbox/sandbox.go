// Package sandbox stands in for the workload a box runs.
//
// In a real deployment the box is a container on the machine, and the
// machine publishes the container's port to the gateway. There is no
// container runtime here, so the machine starts a listener that behaves
// like one: port 22 echoes — a fake sshd — and any other port answers
// with a small HTTP response.
//
// It says so in the answer. This is a stand-in, and pretending otherwise
// would be a lie the reader cannot check.
package sandbox

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"time"
)

// Listen opens a listener that behaves like a box serving the given port.
//
// The port is the one the box publishes, and it decides how the listener
// answers. The listener binds a loopback port of its own — the box's port
// is what the client asks for, not what the machine happens to be able to
// bind.
func Listen(box string, port int) (net.Listener, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for the sandbox: %w", err)
	}

	go serve(ln, box, port)
	return ln, nil
}

// serve accepts connections until the listener goes away.
func serve(ln net.Listener, box string, port int) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go handle(conn, box, port)
	}
}

// handle serves one connection.
func handle(conn net.Conn, box string, port int) {
	defer conn.Close()

	if port == 22 {
		echo(conn)
		return
	}
	serveHTTP(conn, box, port)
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
func serveHTTP(conn net.Conn, box string, port int) {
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

	body := fmt.Sprintf("TNT local box %q (simulated) on port %d\n", box, port)
	resp := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		len(body), body)
	conn.Write([]byte(resp))
}
