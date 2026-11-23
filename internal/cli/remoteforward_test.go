package cli

import (
	"testing"
)

// TestParseRemoteForward_APortAndAnAddress is the port forward.
//
// The syntax is Coder's: the port on the far side, and the address
// here that the connections go to.
func TestParseRemoteForward_APortAndAnAddress(t *testing.T) {
	forward, err := parseRemoteForward("8080:127.0.0.1:3000")
	if err != nil {
		t.Fatalf("parseRemoteForward failed: %v", err)
	}

	if got := forward.remote.String(); got != "127.0.0.1:8080" {
		t.Errorf("the far side listens on %q, want 127.0.0.1:8080", got)
	}
	if got := forward.local.String(); got != "127.0.0.1:3000" {
		t.Errorf("the connections go to %q, want 127.0.0.1:3000", got)
	}
}

// TestParseRemoteForward_APathOnEachSide is the socket forward.
//
// The socket on the far side is the box's own, and the one here is the
// person's.
func TestParseRemoteForward_APathOnEachSide(t *testing.T) {
	forward, err := parseRemoteForward("/run/app.sock:/tmp/app.sock")
	if err != nil {
		t.Fatalf("parseRemoteForward failed: %v", err)
	}

	if got := forward.remote.String(); got != "/run/app.sock" {
		t.Errorf("the far side has %q, want /run/app.sock", got)
	}
	if got := forward.local.String(); got != "/tmp/app.sock" {
		t.Errorf("the connections go to %q, want /tmp/app.sock", got)
	}
}

// TestParseRemoteForward_AWrongOneIsRefused is the forward that is written
// wrongly.
//
// A wrong command line is said so, and said so before anything is
// opened.
func TestParseRemoteForward_AWrongOneIsRefused(t *testing.T) {
	for _, spec := range []string{
		"nonsense",
		"8080:127.0.0.1",
		"8080:127.0.0.1:3000:4000",
		"http:127.0.0.1:3000",
		"8080:not-an-address:3000",
	} {
		if _, err := parseRemoteForward(spec); err == nil {
			t.Errorf("the forward %q was accepted, want it refused", spec)
		}
	}
}

// TestRemoteForward_WhatItSays is what the person is told.
//
// The far side decides where it listens, so the port is all the client
// can say about it.
func TestRemoteForward_WhatItSays(t *testing.T) {
	forward, err := parseRemoteForward("8080:127.0.0.1:3000")
	if err != nil {
		t.Fatalf("parseRemoteForward failed: %v", err)
	}
	if got := forward.describe(); got != "port 8080" {
		t.Errorf("the forward is described as %q, want the port", got)
	}

	socket, err := parseRemoteForward("/run/app.sock:/tmp/app.sock")
	if err != nil {
		t.Fatalf("parseRemoteForward failed: %v", err)
	}
	if got := socket.describe(); got != "/run/app.sock" {
		t.Errorf("the forward is described as %q, want the path", got)
	}
}

// TestSessionEnv_TheVariablesOfASession is the variables of a session.
//
// The syntax is Coder's: one flag may carry several variables, and
// they are separated by commas.
func TestSessionEnv_TheVariablesOfASession(t *testing.T) {
	variables, err := sessionEnv([]string{"FOO=bar,BAR=baz", "QUX=quux"})
	if err != nil {
		t.Fatalf("sessionEnv failed: %v", err)
	}

	want := []string{"FOO=bar", "BAR=baz", "QUX=quux"}
	if len(variables) != len(want) {
		t.Fatalf("the variables are %v, want %v", variables, want)
	}
	for i, variable := range variables {
		if variable != want[i] {
			t.Errorf("the variable is %q, want %q", variable, want[i])
		}
	}
}

// TestSessionEnv_AWrongOneIsRefused is the variable that is written
// wrongly.
//
// A wrong command line is said so, and said so before anything is
// opened.
func TestSessionEnv_AWrongOneIsRefused(t *testing.T) {
	for _, spec := range []string{"FOO", "=bar", " =bar"} {
		if _, err := sessionEnv([]string{spec}); err == nil {
			t.Errorf("the variable %q was accepted, want it refused", spec)
		}
	}
}
