package cli

import "testing"

func TestParsePortSpec(t *testing.T) {
	cases := []struct {
		spec       string
		wantBindIP string
		wantLocal  int
		wantRemote int
		wantAddr   string
	}{
		{"80", "", 80, 80, "127.0.0.1:80"},
		{"8080:80", "", 8080, 80, "127.0.0.1:8080"},
		{":80", "", 0, 80, "127.0.0.1:0"},
		{"127.0.0.1:8080:80", "127.0.0.1", 8080, 80, "127.0.0.1:8080"},
		{"127.0.0.1::80", "127.0.0.1", 0, 80, "127.0.0.1:0"},
		{"0.0.0.0:9000:9000", "0.0.0.0", 9000, 9000, "0.0.0.0:9000"},
	}

	for _, c := range cases {
		got, err := ParsePortSpec(c.spec)
		if err != nil {
			t.Errorf("ParsePortSpec(%q) failed: %v", c.spec, err)
			continue
		}
		if got.BindIP != c.wantBindIP {
			t.Errorf("ParsePortSpec(%q).BindIP = %q, want %q", c.spec, got.BindIP, c.wantBindIP)
		}
		if got.LocalPort != c.wantLocal {
			t.Errorf("ParsePortSpec(%q).LocalPort = %d, want %d", c.spec, got.LocalPort, c.wantLocal)
		}
		if got.RemotePort != c.wantRemote {
			t.Errorf("ParsePortSpec(%q).RemotePort = %d, want %d", c.spec, got.RemotePort, c.wantRemote)
		}
		if got.Address() != c.wantAddr {
			t.Errorf("ParsePortSpec(%q).Address() = %q, want %q", c.spec, got.Address(), c.wantAddr)
		}
	}
}

func TestParsePortSpec_RejectsBadInput(t *testing.T) {
	bad := []string{"", "  ", "abc", "80:abc", "abc:80", "1:2:3:4", "80:", ":", "99999", "127.0.0.1:80"}
	for _, spec := range bad {
		if _, err := ParsePortSpec(spec); err == nil {
			t.Errorf("ParsePortSpec(%q) should have failed", spec)
		}
	}
}
