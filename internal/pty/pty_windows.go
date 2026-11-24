//go:build windows

package pty

import (
	"errors"
	"os"
	"os/exec"
)

// errNoTerminal says that this machine has no terminals of this kind.
//
// Windows has a console, and a program can be given one — but it is
// not a pair of files that can be opened, sized and handed to another
// program. The machine that carries boxes is a Unix machine, and this
// is where the difference is said out loud.
var errNoTerminal = errors.New("a pseudo-terminal is not available on Windows")

// Open opens a terminal and returns its two ends.
func Open() (*os.File, *os.File, error) {
	return nil, nil, errNoTerminal
}

// SetSize sets the size of the terminal.
func SetSize(*os.File, Winsize) error {
	return errNoTerminal
}

// Size returns the size of the terminal.
func Size(*os.File) (Winsize, error) {
	return Winsize{}, errNoTerminal
}

// attach gives cmd the terminal as its own.
func attach(cmd *exec.Cmd, slave *os.File) {
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
}
