//go:build windows

package service

import (
	"os"
	"os/exec"
	"syscall"
)

// detach puts the daemon in its own process group.
//
// The daemon outlives the command that started it, so it must not be
// killed together with it.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// terminate stops the daemon.
//
// Windows has no SIGTERM, so this is the hard stop.
func terminate(pid int) {
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}

// kill stops the daemon the hard way.
func kill(pid int) {
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}

// alive reports whether the process is still running.
//
// os.FindProcess opens the process handle on Windows, so it fails when
// there is no such process.
func alive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	p.Release()
	return true
}
