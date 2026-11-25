// Package service manages the long-running tnt daemons on this machine.
//
// The platform is a mock, so there is no init system to talk to. A service
// here is two things:
//
//   - a unit file on disk, describing the daemon in the systemd
//     vocabulary, so the same description can be handed to systemd where
//     there is one;
//   - a background process the CLI starts and stops itself, tracked by a
//     pid file.
//
// The unit file is written, not executed. That is deliberate: installing a
// service must not need root, and the mock has to run the same way on a
// laptop as on a server.
package service

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gitea.com/tnthub/tnt/internal/project"
)

// Descriptor describes one long-running daemon.
type Descriptor struct {
	// Name is the service name, e.g. "tnt-server".
	Name string
	// Description is the one-line summary the unit file carries.
	Description string
	// Exec is the command, argv style. The first element is the program.
	Exec []string
	// Environment are the KEY=VALUE pairs the daemon runs with.
	Environment []string
}

// Server returns the descriptor for the platform API server.
//
// The gateway's address goes in the unit: the platform tells the machines
// and the clients where it is, and a daemon has nobody to ask.
func Server(exe, addr, statePath, gatewayAddr string) Descriptor {
	exec := []string{exe, "server", "--addr", addr}
	if gatewayAddr != "" {
		exec = append(exec, "--gateway", gatewayAddr)
	}
	if statePath != "" {
		exec = append(exec, "--state", statePath)
	}
	return Descriptor{
		Name:        "tnt-server",
		Description: "TNT platform API server",
		Exec:        exec,
	}
}

// Gateway returns the descriptor for the box gateway.
//
// The platform endpoint goes in the environment because a public connection
// to a sleeping box has to ask the platform to wake it. The gateway cannot
// start a platform inside itself and expect it to stay.
func Gateway(exe, addr, statePath, endpoint string) Descriptor {
	exec := []string{exe, "gateway", "--addr", addr}
	if statePath != "" {
		exec = append(exec, "--state", statePath)
	}
	d := Descriptor{
		Name:        "tnt-gateway",
		Description: "TNT box gateway",
		Exec:        exec,
	}
	if endpoint != "" {
		d.Environment = []string{"TNT_BASE_URL=" + endpoint}
	}
	return d
}

// Fleet returns the descriptor for the fleet node.
//
// The agent needs a platform endpoint: it is a separate process, so it
// cannot start a platform inside itself and expect it to stay.
func Fleet(exe, endpoint, fleetDir string) Descriptor {
	exec := []string{exe, "fleet", "node"}
	if endpoint != "" {
		exec = append(exec, "--endpoint", endpoint)
	}
	// The fleet directory is where the machine keeps the rootfs and the
	// boxes. A service has no home directory to guess from, so it is
	// named in the unit when the operator says where it is.
	if fleetDir != "" {
		exec = append(exec, "--fleet-dir", fleetDir)
	}
	return Descriptor{
		Name:        "tnt-fleet",
		Description: "TNT fleet node",
		Exec:        exec,
	}
}

// Unit renders the systemd unit file for the descriptor.
//
// The unit is written to disk but not handed to systemd — the mock runs
// the process itself. The file is still a real unit, so an operator can
// copy it into /etc/systemd/system and have it work.
func (d Descriptor) Unit() string {
	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=" + d.Description + "\n")
	b.WriteString("After=network-online.target\n")
	b.WriteString("\n[Service]\n")
	b.WriteString("Type=simple\n")
	b.WriteString("ExecStart=" + strings.Join(quoteArgs(d.Exec), " ") + "\n")
	for _, kv := range d.Environment {
		b.WriteString("Environment=\"" + kv + "\"\n")
	}
	b.WriteString("Restart=on-failure\n")
	b.WriteString("RestartSec=5\n")
	b.WriteString("\n[Install]\n")
	b.WriteString("WantedBy=default.target\n")
	return b.String()
}

// quoteArgs quotes the arguments of a command for a unit file.
//
// systemd splits an ExecStart line on whitespace, so an argument with a
// space in it has to be quoted.
func quoteArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "" {
			out = append(out, `""`)
			continue
		}
		if strings.ContainsAny(arg, " \t\"'\\") {
			out = append(out, `"`+strings.ReplaceAll(arg, `"`, `\"`)+`"`)
			continue
		}
		out = append(out, arg)
	}
	return out
}

// Record is what the manager remembers about an installed service.
//
// The daemon's command is stored here rather than derived again at start
// time: a service starts what was installed, not what the current command
// line happens to say.
type Record struct {
	// Name is the service name.
	Name string `json:"name"`
	// Description is the one-line summary.
	Description string `json:"description"`
	// Exec is the command, argv style.
	Exec []string `json:"exec"`
	// Environment are the KEY=VALUE pairs the daemon runs with.
	Environment []string `json:"environment"`
	// InstalledAt is when the service was installed.
	InstalledAt string `json:"installed_at"`
}

// InstallResult says what an install did.
type InstallResult struct {
	// Name is the service name.
	Name string
	// UnitPath is the unit file that was written.
	UnitPath string
	// RecordPath is the file the manager keeps its own notes in.
	RecordPath string
}

// StartResult says what a start did.
type StartResult struct {
	// Name is the service name.
	Name string
	// PID is the process id of the daemon.
	PID int
	// LogPath is where the daemon's output goes.
	LogPath string
}

// StopResult says what a stop did.
type StopResult struct {
	// Name is the service name.
	Name string
	// Stopped reports whether a running daemon was actually stopped.
	Stopped bool
}

// StatusResult describes a service.
type StatusResult struct {
	// Name is the service name.
	Name string
	// Running reports whether the daemon is up.
	Running bool
	// PID is the process id, when it is running.
	PID int
	// Since is when the daemon was started.
	Since string
}

// Manager owns the service files on this machine.
type Manager struct {
	// Dir is the directory the service files live in.
	Dir string
}

// DefaultDir returns the directory the service files live in.
//
// It sits next to the project config, so $TNT_CONFIG_DIR moves both —
// which is what keeps a test run away from the real machine.
func DefaultDir() string {
	return filepath.Join(filepath.Dir(project.DefaultConfigPath()), "services")
}

// NewManager returns a manager for the given directory.
func NewManager(dir string) *Manager {
	if strings.TrimSpace(dir) == "" {
		dir = DefaultDir()
	}
	return &Manager{Dir: dir}
}

// UnitPath returns the path of the unit file.
func (m *Manager) UnitPath(name string) string {
	return filepath.Join(m.Dir, name+".service")
}

// RecordPath returns the path of the manager's own notes.
func (m *Manager) RecordPath(name string) string {
	return filepath.Join(m.Dir, name+".json")
}

// PidPath returns the path of the pid file.
func (m *Manager) PidPath(name string) string {
	return filepath.Join(m.Dir, name+".pid")
}

// LogPath returns the path of the daemon's log.
func (m *Manager) LogPath(name string) string {
	return filepath.Join(m.Dir, name+".log")
}

// Install writes the unit file and remembers the service.
//
// Installing twice is fine: the second install overwrites the first.
func (m *Manager) Install(d Descriptor) (InstallResult, error) {
	if strings.TrimSpace(d.Name) == "" {
		return InstallResult{}, fmt.Errorf("the service needs a name")
	}
	if len(d.Exec) == 0 {
		return InstallResult{}, fmt.Errorf("service %q has no command", d.Name)
	}
	if err := os.MkdirAll(m.Dir, 0o755); err != nil {
		return InstallResult{}, fmt.Errorf("create the service directory: %w", err)
	}

	unitPath := m.UnitPath(d.Name)
	if err := os.WriteFile(unitPath, []byte(d.Unit()), 0o644); err != nil {
		return InstallResult{}, fmt.Errorf("write the unit file: %w", err)
	}

	record := Record{
		Name:        d.Name,
		Description: d.Description,
		Exec:        d.Exec,
		Environment: d.Environment,
		InstalledAt: time.Now().UTC().Format(time.RFC3339),
	}
	raw, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return InstallResult{}, fmt.Errorf("encode the service record: %w", err)
	}
	raw = append(raw, '\n')
	recordPath := m.RecordPath(d.Name)
	if err := os.WriteFile(recordPath, raw, 0o600); err != nil {
		return InstallResult{}, fmt.Errorf("write the service record: %w", err)
	}

	return InstallResult{Name: d.Name, UnitPath: unitPath, RecordPath: recordPath}, nil
}

// Load returns the record of an installed service.
func (m *Manager) Load(name string) (Record, error) {
	raw, err := os.ReadFile(m.RecordPath(name))
	if err != nil {
		if os.IsNotExist(err) {
			return Record{}, fmt.Errorf("service %q is not installed — run `tnt %s service install` first", name, name)
		}
		return Record{}, fmt.Errorf("read the service record: %w", err)
	}

	var record Record
	if err := json.Unmarshal(raw, &record); err != nil {
		return Record{}, fmt.Errorf("parse the service record: %w", err)
	}
	if len(record.Exec) == 0 {
		return Record{}, fmt.Errorf("the service record of %q has no command", name)
	}
	return record, nil
}

// Start starts an installed service.
//
// The daemon is detached from this process — it has to outlive the command
// that started it — and its output goes to a log file next to the unit.
func (m *Manager) Start(name string) (StartResult, error) {
	record, err := m.Load(name)
	if err != nil {
		return StartResult{}, err
	}

	if status, err := m.Status(name); err == nil && status.Running {
		return StartResult{}, fmt.Errorf("service %q is already running (pid=%d)", name, status.PID)
	}

	logPath := m.LogPath(name)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return StartResult{}, fmt.Errorf("open the service log: %w", err)
	}
	defer logFile.Close()

	cmd := exec.Command(record.Exec[0], record.Exec[1:]...)
	cmd.Env = append(os.Environ(), record.Environment...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	detach(cmd)

	if err := cmd.Start(); err != nil {
		return StartResult{}, fmt.Errorf("start %s: %w", name, err)
	}
	pid := cmd.Process.Pid

	// The child is not waited for on purpose: it is a daemon. Reap it when
	// it goes away so the machine does not keep a zombie around.
	go func() { _ = cmd.Wait() }()

	if err := os.WriteFile(m.PidPath(name), []byte(fmt.Sprintf("%d\n", pid)), 0o644); err != nil {
		return StartResult{}, fmt.Errorf("write the pid file: %w", err)
	}

	return StartResult{Name: name, PID: pid, LogPath: logPath}, nil
}

// Stop stops a running service.
//
// A missing pid file means the service is not running, which is not an
// error — stopping something that is stopped is fine.
func (m *Manager) Stop(name string) (StopResult, error) {
	pid, ok := m.readPID(name)
	if !ok {
		return StopResult{Name: name, Stopped: false}, nil
	}
	if !alive(pid) {
		_ = os.Remove(m.PidPath(name))
		return StopResult{Name: name, Stopped: false}, nil
	}

	terminate(pid)
	for i := 0; i < 50; i++ {
		if !alive(pid) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if alive(pid) {
		kill(pid)
		time.Sleep(200 * time.Millisecond)
	}

	_ = os.Remove(m.PidPath(name))
	return StopResult{Name: name, Stopped: true}, nil
}

// Status reports whether the service is running.
func (m *Manager) Status(name string) (StatusResult, error) {
	pid, ok := m.readPID(name)
	if !ok || !alive(pid) {
		// A pid file left behind by a crash is stale — clear it so the
		// next start is not refused.
		if ok {
			_ = os.Remove(m.PidPath(name))
		}
		return StatusResult{Name: name, Running: false}, nil
	}

	status := StatusResult{Name: name, Running: true, PID: pid}
	if info, err := os.Stat(m.PidPath(name)); err == nil {
		status.Since = info.ModTime().UTC().Format(time.RFC3339)
	}
	return status, nil
}

// readPID reads the pid file.
func (m *Manager) readPID(name string) (int, bool) {
	raw, err := os.ReadFile(m.PidPath(name))
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}
