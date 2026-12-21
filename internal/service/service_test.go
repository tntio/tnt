package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestServiceHelperProcess is not a real test.
//
// It is the process the service manager starts and stops: the manager
// needs something that stays alive until it is told to stop, and the
// test binary is the one thing that is guaranteed to be there.
func TestServiceHelperProcess(t *testing.T) {
	if os.Getenv("TNT_SERVICE_HELPER") != "1" {
		return
	}
	time.Sleep(60 * time.Second)
}

func TestInstallWritesTheUnitFile(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir)

	result, err := m.Install(Descriptor{
		Name:        "tnt-server",
		Description: "TNT platform API server",
		Exec:        []string{"/usr/local/bin/tnt", "server", "--config", "/etc/tnt/server.yaml"},
	})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	if result.UnitPath != filepath.Join(dir, "tnt-server.service") {
		t.Errorf("UnitPath = %q, want it under %q", result.UnitPath, dir)
	}

	raw, err := os.ReadFile(result.UnitPath)
	if err != nil {
		t.Fatalf("read the unit file: %v", err)
	}
	unit := string(raw)
	for _, want := range []string{
		"[Unit]",
		"[Service]",
		"ExecStart=/usr/local/bin/tnt server --config /etc/tnt/server.yaml",
		"[Install]",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("the unit file does not carry %q:\n%s", want, unit)
		}
	}

	// The manager remembers what it installed — a service starts what was
	// installed, not what the command line says today.
	record, err := m.Load("tnt-server")
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if len(record.Exec) != 4 || record.Exec[1] != "server" {
		t.Errorf("Exec = %v, want the installed command", record.Exec)
	}
}

func TestInstallTwiceIsFine(t *testing.T) {
	m := NewManager(t.TempDir())

	d := Descriptor{Name: "tnt-server", Exec: []string{"/bin/true"}}
	if _, err := m.Install(d); err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	d.Exec = []string{"/bin/false"}
	if _, err := m.Install(d); err != nil {
		t.Fatalf("the second Install failed: %v", err)
	}

	record, err := m.Load("tnt-server")
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if record.Exec[0] != "/bin/false" {
		t.Errorf("Exec = %v, want the second install to win", record.Exec)
	}
}

// Gherkin scenario: 没装过的服务是停止状态 (features/service.feature)
func TestAServiceThatIsNotInstalledCannotStart(t *testing.T) {
	m := NewManager(t.TempDir())

	if _, err := m.Start("tnt-server"); err == nil {
		t.Fatal("starting a service that was never installed should have failed")
	}
}

func TestStartStopAndStatus(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir)

	if _, err := m.Install(Descriptor{
		Name:        "tnt-helper",
		Exec:        []string{os.Args[0], "-test.run=TestServiceHelperProcess"},
		Environment: []string{"TNT_SERVICE_HELPER=1"},
	}); err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	// Nothing is running yet.
	status, err := m.Status("tnt-helper")
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if status.Running {
		t.Error("the service should not be running yet")
	}

	started, err := m.Start("tnt-helper")
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if started.PID <= 0 {
		t.Errorf("PID = %d, want a real process id", started.PID)
	}
	t.Cleanup(func() { _, _ = m.Stop("tnt-helper") })

	// Give the process a moment to come up.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		status, err = m.Status("tnt-helper")
		if err != nil {
			t.Fatalf("Status failed: %v", err)
		}
		if status.Running {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !status.Running {
		t.Fatal("the service should be running")
	}
	if status.PID != started.PID {
		t.Errorf("status PID = %d, want %d", status.PID, started.PID)
	}

	// Starting it twice is refused.
	if _, err := m.Start("tnt-helper"); err == nil {
		t.Error("starting a running service should have failed")
	}

	stopped, err := m.Stop("tnt-helper")
	if err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if !stopped.Stopped {
		t.Error("the service should have been stopped")
	}

	status, err = m.Status("tnt-helper")
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if status.Running {
		t.Error("the service should not be running after the stop")
	}
}

// Gherkin scenario: 停一个没在跑的服务不算错 (features/service.feature)
func TestStoppingAServiceThatIsNotRunningIsNotAnError(t *testing.T) {
	m := NewManager(t.TempDir())

	result, err := m.Stop("tnt-server")
	if err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if result.Stopped {
		t.Error("nothing was running, so nothing was stopped")
	}
}

func TestTheUnitFileQuotesArgumentsWithSpaces(t *testing.T) {
	d := Descriptor{
		Name: "tnt-server",
		Exec: []string{"/usr/local/bin/tnt", "server", "--config", "/tmp/a b/server.yaml"},
	}
	unit := d.Unit()
	if !strings.Contains(unit, `"/tmp/a b/server.yaml"`) {
		t.Errorf("the unit file does not quote the argument:\n%s", unit)
	}
}
