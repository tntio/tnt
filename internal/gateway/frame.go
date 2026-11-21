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
//	client -> gateway:  "TNT/1 port=8080 token=<token>\n"
//	gateway -> client:  "TNT/1 200 ok\n"        (optional)
//	then raw bytes in both directions
//
// One line of request, one line of reply, then the tunnel. The raw bytes
// are whatever the remote port speaks — HTTP, SSH, anything.

// ProtocolVersion is the framing version sent on the request line.
const ProtocolVersion = "TNT/1"

// Request is the first thing the client sends after the TLS handshake.
type Request struct {
	// RemotePort is the port inside the box to connect to.
	RemotePort int
	// Token identifies the user. The gateway resolves the user from it.
	Token string
}

// WriteRequest writes the request frame.
func WriteRequest(w io.Writer, req Request) error {
	if req.RemotePort <= 0 || req.RemotePort > 65535 {
		return fmt.Errorf("invalid remote port %d", req.RemotePort)
	}

	// The token can contain characters that would break the line format,
	// so percent-encode it.
	line := fmt.Sprintf("%s port=%d token=%s\n",
		ProtocolVersion, req.RemotePort, encodeToken(req.Token))
	if _, err := io.WriteString(w, line); err != nil {
		return fmt.Errorf("write gateway request: %w", err)
	}
	return nil
}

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

// Handshake sends the request frame and reads the gateway's reply.
//
// It returns a reader that the caller must use for the tunnel. The reason it
// hands a reader back instead of leaving the connection alone is buffering:
// reading the reply line with a bufio.Reader may pull tunnel bytes into the
// buffer, and reading from the raw connection afterwards would drop them.
// Handing the same reader to the tunnel keeps every byte.
//
// A gateway is allowed to skip the reply and go straight to tunnelling. In
// that case the reply is empty and the reader is simply at its position.
func Handshake(conn io.ReadWriter, req Request) (*bufio.Reader, Reply, error) {
	if err := WriteRequest(conn, req); err != nil {
		return nil, Reply{}, err
	}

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

// encodeToken percent-encodes the characters that would break the line format.
func encodeToken(token string) string {
	var b strings.Builder
	for i := 0; i < len(token); i++ {
		c := token[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			b.WriteByte(c)
		case c == '-' || c == '_' || c == '.' || c == '~':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
