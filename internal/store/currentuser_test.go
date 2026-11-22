package store

import (
	"os/user"
	"testing"
)

func TestCurrentUserName(t *testing.T) {
	got := CurrentUserName()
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
