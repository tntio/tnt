package store

import (
	"os/user"
	"testing"
)

func TestCurrentUserName(t *testing.T) {
	got := currentUserName()
	if got == "" {
		t.Fatal("currentUserName returned an empty name")
	}
	if got == "unknown" {
		t.Skip("the current user could not be determined on this machine")
	}

	// It should agree with the platform's own answer, which is what
	// os/user gives us.
	u, err := user.Current()
	if err != nil {
		t.Skipf("os/user is unavailable here: %v", err)
	}
	if got != u.Username {
		t.Errorf("currentUserName = %q, want %q", got, u.Username)
	}
}

func TestLocalPart(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"joshua", "joshua"},
		{"Joshua", "joshua"},
		// Windows returns DOMAIN\user from os/user.
		{`MACHINENAME\joshua`, "joshua"},
		// A dot is valid in the local part of an email address.
		{`CORP\j.smith`, "j.smith"},
		// A forward slash is not a Windows separator but shows up in
		// some path-shaped user names.
		{`domain/joshua`, "joshua"},
		{"joshua.smith", "joshua.smith"},
		{"joshua_smith", "joshua_smith"},
		{"joshua smith", "joshua-smith"},
		{"", "user"},
		{`\`, "user"},
		{"@@@", "user"},
	}

	for _, c := range cases {
		if got := localPart(c.in); got != c.want {
			t.Errorf("localPart(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestLocalPart_不带分隔符(t *testing.T) {
	// The whole point on Windows: the domain must not leak into the
	// email address.
	got := localPart(`MACHINENAME\joshua`)
	if got == "MACHINENAME" {
		t.Fatal("localPart kept the domain instead of the user")
	}
	for _, bad := range []string{`\`, "/", "@"} {
		if contains(got, bad) {
			t.Errorf("localPart(%q) = %q, want it to contain no %q", `MACHINENAME\joshua`, got, bad)
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
