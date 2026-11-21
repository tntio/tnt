// Package node speaks the platform's node channel.
//
// A node is a machine that serves a fleet. It holds **one** connection to
// the platform and keeps it open: while the connection is there the node
// is online, and when it drops the platform marks the node lost. There is
// no heartbeat to lose and no timer to tune — the connection *is* the
// heartbeat.
//
// The node proves who it is with a client certificate, the same way the
// gateway does: it trades its token for a certificate at the platform and
// presents it in the handshake. So the token never travels to the node
// channel either.
//
// The shape:
//
//	client -> platform:  "TNT/1 node fleet=team host=web-01\n"
//	platform -> client:  "TNT/1 200 ok\n"
//	then the connection stays open
//
// One line of request, one line of reply, then silence until somebody
// closes the connection.
package node

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// ProtocolVersion is the framing version sent on the request line.
const ProtocolVersion = "TNT/1"

// Request is the first thing a node sends after the TLS handshake.
type Request struct {
	// Fleet is the fleet the node serves.
	Fleet string
	// Host is the machine's name.
	Host string
}

// WriteRequest writes the request frame.
func WriteRequest(w io.Writer, req Request) error {
	if strings.TrimSpace(req.Fleet) == "" {
		return fmt.Errorf("the node needs a fleet")
	}
	if strings.TrimSpace(req.Host) == "" {
		return fmt.Errorf("the node needs a host name")
	}

	line := fmt.Sprintf("%s node fleet=%s host=%s\n",
		ProtocolVersion, req.Fleet, req.Host)
	if _, err := io.WriteString(w, line); err != nil {
		return fmt.Errorf("write node request: %w", err)
	}
	return nil
}

// Reply is the platform's answer to a request.
type Reply struct {
	// Status is an HTTP-like status code.
	Status int
	// Message is human-readable detail.
	Message string
}

// Err is returned when the platform refuses the request.
func (r Reply) Err() error {
	if r.Status < 400 {
		return nil
	}
	return fmt.Errorf("the platform refused the node: %d %s", r.Status, r.Message)
}

// Handshake sends the request frame and reads the platform's reply.
//
// It returns a reader that the caller must use for the rest of the
// connection: reading the reply line with a bufio.Reader may pull bytes
// that follow it into the buffer, and reading from the raw connection
// afterwards would drop them.
//
// A platform is allowed to skip the reply and go straight to holding the
// connection open. In that case the reply is empty and the reader is simply
// at its position.
func Handshake(conn io.ReadWriter, req Request) (*bufio.Reader, Reply, error) {
	if err := WriteRequest(conn, req); err != nil {
		return nil, Reply{}, err
	}

	br := bufio.NewReader(conn)

	line, err := br.ReadString('\n')
	if err != nil {
		if err == io.EOF && strings.TrimSpace(line) == "" {
			// No reply — the platform went straight to holding the
			// connection open.
			return br, Reply{}, nil
		}
		return nil, Reply{}, fmt.Errorf("read the platform's reply: %w", err)
	}

	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) < 2 || fields[0] != ProtocolVersion {
		return nil, Reply{}, fmt.Errorf("malformed reply: %q", strings.TrimSpace(line))
	}

	status, err := strconv.Atoi(fields[1])
	if err != nil {
		return nil, Reply{}, fmt.Errorf("malformed reply status: %q", fields[1])
	}

	reply := Reply{Status: status}
	if len(fields) > 2 {
		reply.Message = strings.Join(fields[2:], " ")
	}
	return br, reply, nil
}

// ParseRequest pulls the fleet and the host out of a request frame.
//
// It is the server's half: the platform reads the frame and learns which
// fleet the node serves and what the machine is called.
func ParseRequest(line string) Request {
	req := Request{}
	for _, field := range strings.Fields(strings.TrimSpace(line)) {
		name, value, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		switch name {
		case "fleet":
			req.Fleet = value
		case "host":
			req.Host = value
		}
	}
	return req
}
