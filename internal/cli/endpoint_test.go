package cli

import "testing"

// TestNormalizeEndpoint_TheVersionIsPartOfTheURL is the one address shape.
//
// The user names the platform; the version prefix is the protocol's
// business. Both spellings mean the same server, and neither one is
// carried around to every command afterwards.
func TestNormalizeEndpoint_TheVersionIsPartOfTheURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"https://tnthub.com", "https://tnthub.com/api/v1"},
		{"https://tnthub.com/", "https://tnthub.com/api/v1"},
		{"https://tnthub.com/api/v1", "https://tnthub.com/api/v1"},
		{"https://tnthub.com/api/v1/", "https://tnthub.com/api/v1"},
		{"http://127.0.0.1:8080", "http://127.0.0.1:8080/api/v1"},
		{"  http://127.0.0.1:8080/api/v1  ", "http://127.0.0.1:8080/api/v1"},
	}
	for _, c := range cases {
		if got := normalizeEndpoint(c.in); got != c.want {
			t.Errorf("normalizeEndpoint(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestPlatformAddress_TheVersionIsNotPartOfIt is the address the user is
// given.
//
// The version prefix is the protocol's business: it goes on when the
// command talks to the API, and it does not stay in the address the
// project remembers.
func TestPlatformAddress_TheVersionIsNotPartOfIt(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"https://tnthub.com", "https://tnthub.com"},
		{"https://tnthub.com/", "https://tnthub.com"},
		{"https://tnthub.com/api/v1", "https://tnthub.com"},
		{"https://tnthub.com/api/v1/", "https://tnthub.com"},
		{"http://127.0.0.1:8080/api/v1", "http://127.0.0.1:8080"},
		{"  http://127.0.0.1:8080/api/v1  ", "http://127.0.0.1:8080"},
	}
	for _, c := range cases {
		if got := platformAddress(c.in); got != c.want {
			t.Errorf("platformAddress(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
