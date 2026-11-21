package node

import (
	"bufio"
	"bytes"
	"net"
	"testing"
)

func TestWriteRequest_一行说清机群和主机(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteRequest(&buf, Request{Fleet: "team", Host: "web-01"}); err != nil {
		t.Fatalf("WriteRequest failed: %v", err)
	}

	got := buf.String()
	if got != "TNT/1 node fleet=team host=web-01\n" {
		t.Errorf("frame = %q", got)
	}
}

func TestWriteRequest_缺东西就报错(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteRequest(&buf, Request{Host: "web-01"}); err == nil {
		t.Error("a request without a fleet should have been refused")
	}
	buf.Reset()
	if err := WriteRequest(&buf, Request{Fleet: "team"}); err == nil {
		t.Error("a request without a host should have been refused")
	}
}

func TestHandshake_读完回复还能接着读隧道(t *testing.T) {
	// The reply and the bytes after it arrive together, so the reader
	// the caller gets has to hold both.
	client, serverConn := net.Pipe()
	go func() {
		defer serverConn.Close()
		// The request first: a pipe is synchronous, so the other side
		// has to read it before the reply can be written.
		br := bufio.NewReader(serverConn)
		br.ReadString('\n')
		serverConn.Write([]byte("TNT/1 200 ok\nraw bytes"))
	}()
	defer client.Close()

	br, reply, err := Handshake(client, Request{Fleet: "team", Host: "web-01"})
	if err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}
	if reply.Status != 200 {
		t.Errorf("status = %d, want 200", reply.Status)
	}

	rest := make([]byte, len("raw bytes"))
	if _, err := br.Read(rest); err != nil {
		t.Fatalf("read the rest: %v", err)
	}
	if string(rest) != "raw bytes" {
		t.Errorf("rest = %q, want %q", rest, "raw bytes")
	}
}

func TestHandshake_平台拒绝时报错(t *testing.T) {
	client, serverConn := net.Pipe()
	go func() {
		defer serverConn.Close()
		br := bufio.NewReader(serverConn)
		br.ReadString('\n')
		serverConn.Write([]byte("TNT/1 403 refused\n"))
	}()
	defer client.Close()

	_, reply, err := Handshake(client, Request{Fleet: "team", Host: "web-01"})
	if err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}
	if err := reply.Err(); err == nil {
		t.Error("a 403 should be an error")
	}
}

func TestHandshake_平台不说话就挂断也不算数错(t *testing.T) {
	// The platform hung up without a word. There is no reply to read, so
	// the handshake has nothing to report — the caller finds out from the
	// closed connection.
	client, serverConn := net.Pipe()
	go func() {
		defer serverConn.Close()
		br := bufio.NewReader(serverConn)
		br.ReadString('\n')
	}()
	defer client.Close()

	_, reply, err := Handshake(client, Request{Fleet: "team", Host: "web-01"})
	if err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}
	if reply.Status != 0 {
		t.Errorf("status = %d, want 0 — the platform said nothing", reply.Status)
	}
}

func TestParseRequest_读出机群和主机(t *testing.T) {
	req := ParseRequest("TNT/1 node fleet=team host=web-01\n")
	if req.Fleet != "team" {
		t.Errorf("Fleet = %q, want %q", req.Fleet, "team")
	}
	if req.Host != "web-01" {
		t.Errorf("Host = %q, want %q", req.Host, "web-01")
	}
}

func TestParseRequest_看不懂就是空(t *testing.T) {
	req := ParseRequest("garbage")
	if req.Fleet != "" || req.Host != "" {
		t.Errorf("request = %+v, want it empty", req)
	}
}
