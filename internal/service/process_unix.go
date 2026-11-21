//go:build !windows

package service

import (
	"os/exec"
	"syscall"
)

// detach puts the daemon in its own session.
//
// Without this the daemon would stay in the command's process group and
// die with it — a service that only lives as long as the shell that
// started it is not a service.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// terminate asks the daemon to stop.
//
// SIGTERM is the polite request: a daemon that has a chance to finish
// what it is doing gets to do it.
func terminate(pid int) {
	_ = syscall.Kill(pid, syscall.SIGTERM)
}

// kill stops the daemon the hard way, for one that ignored SIGTERM.
func kill(pid int) {
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

// alive reports whether the process is still running.
//
// Signal 0 does not deliver anything — it only asks the kernel whether
// the process could be signalled at all.
func alive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}
