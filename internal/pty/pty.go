// Package pty opens pseudo-terminals.
//
// A terminal has two ends: the master, which the program that owns the
// terminal holds, and the slave, which the program that runs inside the
// terminal holds. The size of the terminal lives in the pair, so the
// one holding the master is the one who can change it — and the one
// holding the master is the one the kernel tells when it changed.
//
// That is why this package exists. A session that has to follow the
// window needs somebody who owns the terminal, and the terminal of a
// container runtime is not that somebody: the runtime holds it, and
// there is no way to say "the window is now this big" to it.
//
// Opening a terminal is a Unix thing. On Windows there is none, and the
// functions here say so.
package pty

import (
	"os"
	"os/exec"
)

// Winsize is the size of a terminal, in characters.
type Winsize struct {
	// Rows is the number of lines.
	Rows uint16
	// Cols is the number of columns.
	Cols uint16
}

// Attach gives cmd the terminal as its own.
//
// The command becomes the leader of the terminal's session, with the
// terminal as its controlling one. That is what makes the kernel hand
// it a SIGWINCH when the size changes — the command hears about the
// window the way a program at a keyboard does.
func Attach(cmd *exec.Cmd, slave *os.File) {
	attach(cmd, slave)
}
