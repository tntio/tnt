package node

import (
	"strings"
	"testing"
)

func TestControlURL_TheEndpointBecomesTheControlChannel(t *testing.T) {
	cases := map[string]string{
		"http://127.0.0.1:8080/api/v1": "ws://127.0.0.1:8080/api/v1/nodes/connect",
		"http://127.0.0.1:8080":        "ws://127.0.0.1:8080/nodes/connect",
		"https://tnthub.com/api/v1/":   "wss://tnthub.com/api/v1/nodes/connect",
	}
	for endpoint, want := range cases {
		got, err := ControlURL(endpoint)
		if err != nil {
			t.Errorf("ControlURL(%q) failed: %v", endpoint, err)
			continue
		}
		if got != want {
			t.Errorf("ControlURL(%q) = %q, want %q", endpoint, got, want)
		}
	}
}

func TestControlURL_NotAnHTTPEndpoint(t *testing.T) {
	for _, endpoint := range []string{"", "   ", "ftp://example.com", "not a url"} {
		if _, err := ControlURL(endpoint); err == nil {
			t.Errorf("ControlURL(%q) should have failed", endpoint)
		}
	}
}

func TestMessage_RoundTrips(t *testing.T) {
	raw, err := Encode(Message{
		Type:  TypeAssign,
		ID:    "pub-1a2b3c",
		BoxID: "box_9f8e7d6c",
		Box:   "web",
		Port:  22,
	})
	if err != nil {
		t.Fatalf("Encode failed: %v", err)
	}

	msg, err := Decode(raw)
	if err != nil {
		t.Fatalf("Decode failed: %v", err)
	}
	if msg.Type != TypeAssign || msg.ID != "pub-1a2b3c" || msg.Box != "web" || msg.Port != 22 {
		t.Errorf("the message did not survive the round trip: %+v", msg)
	}
	// The box's id is what the machine tells the boxes apart by: a name
	// is unique per account, and two accounts may each own a box called
	// "web".
	if msg.BoxID != "box_9f8e7d6c" {
		t.Errorf("BoxID = %q, want %q", msg.BoxID, "box_9f8e7d6c")
	}
}

func TestDecode_NoType(t *testing.T) {
	if _, err := Decode([]byte(`{"id":"pub-x"}`)); err == nil {
		t.Fatal("a message with no type should have been refused")
	}
}

func TestPublishFrame_RoundTrips(t *testing.T) {
	var b strings.Builder
	if err := WritePublish(&b, "pub-1a2b3c", "nod_7f3a", 22); err != nil {
		t.Fatalf("WritePublish failed: %v", err)
	}

	id, nodeID, port, ok := ParsePublish(b.String())
	if !ok {
		t.Fatalf("ParsePublish refused %q", b.String())
	}
	if id != "pub-1a2b3c" || nodeID != "nod_7f3a" || port != 22 {
		t.Errorf("ParsePublish = (%q, %q, %d), want (pub-1a2b3c, nod_7f3a, 22)", id, nodeID, port)
	}
}

func TestPublishFrame_RejectsWhatIsMissing(t *testing.T) {
	var b strings.Builder
	if err := WritePublish(&b, "", "nod_7f3a", 22); err == nil {
		t.Error("a publish with no id should have been refused")
	}

	b.Reset()
	if err := WritePublish(&b, "pub-1a2b3c", "", 22); err == nil {
		t.Error("a publish with no node should have been refused")
	}

	b.Reset()
	if err := WritePublish(&b, "pub-1a2b3c", "nod_7f3a", 70000); err == nil {
		t.Error("a publish with a port that is not a port should have been refused")
	}

	// A publish of a box's shell has no port: the session runs in the
	// box, and there is no port of it to name.
	b.Reset()
	if err := WritePublish(&b, "pub-1a2b3c", "nod_7f3a", 0); err != nil {
		t.Errorf("a publish of a box's shell should have been allowed: %v", err)
	}
}

func TestParsePublish_NotAPublishFrame(t *testing.T) {
	for _, line := range []string{
		"TNT/1 port=22\n",
		"TNT/2 work work=7f3a\n",
		"garbage\n",
	} {
		if _, _, _, ok := ParsePublish(line); ok {
			t.Errorf("ParsePublish(%q) should have said no", line)
		}
	}
}

func TestWorkFrame_RoundTrips(t *testing.T) {
	// The gateway asks for a connection.
	request := "TNT/2 work work=7f3a\n"
	workID, ok := ParseWork(request)
	if !ok || workID != "7f3a" {
		t.Fatalf("ParseWork(%q) = (%q, %v), want (7f3a, true)", request, workID, ok)
	}

	// The machine answers with the connection it opened.
	var b strings.Builder
	if err := WriteWork(&b, "pub-1a2b3c", "7f3a"); err != nil {
		t.Fatalf("WriteWork failed: %v", err)
	}
	publishID, work, ok := ParseWorkFrame(b.String())
	if !ok {
		t.Fatalf("ParseWorkFrame refused %q", b.String())
	}
	if publishID != "pub-1a2b3c" || work != "7f3a" {
		t.Errorf("ParseWorkFrame = (%q, %q), want (pub-1a2b3c, 7f3a)", publishID, work)
	}
}

func TestParseWorkFrame_NotAWorkFrame(t *testing.T) {
	for _, line := range []string{
		"TNT/2 publish id=pub-x node=nod_y port=22\n",
		"TNT/1 port=22\n",
		"garbage\n",
	} {
		if _, _, ok := ParseWorkFrame(line); ok {
			t.Errorf("ParseWorkFrame(%q) should have said no", line)
		}
	}
}
