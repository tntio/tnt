package gateway

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// The framing below is provisional.
//
// The gateway protocol has not been finalised yet. Everything about it that
// the CLI depends on is confined to this file, so when the real protocol
// lands only this file and its callers change.
//
// The shape:
//
//	gateway -> client:  "TNT/1 200 ok\n"        (optional)
//	then raw bytes in both directions
//
// **The client says nothing.** The publish it wants is named in the TLS
// handshake, and the publish record says what that publish opens — a port of
// a box, or the box itself. There is nothing for the client to add, and a
// line saying it anyway could only disagree with the record.
//
// The machine is the other half: it registers the port it publishes and it
// opens the connection that carries one client's bytes. Those frames are in
// the node package, which both ends of that link share.
//
// **Who is asking is not on the wire at all.** The identity travels in the
// TLS handshake as a client certificate, which the client buys from the
// platform with its project and the gateway checks against the platform's
// authority. The private key itself never reaches the gateway, and neither does
// anything else that could be replayed by someone reading the connection.

// ProtocolVersion is the framing version of the gateway's replies.
const ProtocolVersion = "TNT/1"

// Reply is the gateway's answer to a request.
type Reply struct {
	// Status is an HTTP-like status code.
	Status int
	// Message is human-readable detail.
	Message string
}

// Err is returned when the gateway refuses the request.
func (r Reply) Err() error {
	if r.Status < 400 {
		return nil
	}
	return fmt.Errorf("gateway refused the request: %d %s", r.Status, r.Message)
}

// Handshake reads the gateway's reply.
//
// It returns a reader that the caller must use for the tunnel. The reason it
// hands a reader back instead of leaving the connection alone is buffering:
// reading the reply line with a bufio.Reader may pull tunnel bytes into the
// buffer, and reading from the raw connection afterwards would drop them.
// Handing the same reader to the tunnel keeps every byte.
//
// A gateway is allowed to skip the reply and go straight to tunnelling. In
// that case the reply is empty and the reader is simply at its position.
func Handshake(conn io.Reader) (*bufio.Reader, Reply, error) {
	br := bufio.NewReader(conn)

	line, err := br.ReadString('\n')
	if err != nil {
		if err == io.EOF && strings.TrimSpace(line) == "" {
			// No reply — the gateway went straight to tunnelling.
			return br, Reply{}, nil
		}
		return nil, Reply{}, fmt.Errorf("read gateway reply: %w", err)
	}

	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) < 2 || fields[0] != ProtocolVersion {
		return nil, Reply{}, fmt.Errorf("malformed gateway reply: %q", strings.TrimSpace(line))
	}

	status, err := strconv.Atoi(fields[1])
	if err != nil {
		return nil, Reply{}, fmt.Errorf("malformed gateway reply status: %q", fields[1])
	}

	reply := Reply{Status: status}
	if len(fields) > 2 {
		reply.Message = strings.Join(fields[2:], " ")
	}
	return br, reply, nil
}
