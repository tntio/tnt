//go:build unix

package main_test

import (
	"os"
	"syscall"
)

// raiseWindowChanged says that the window moved.
//
// A terminal says so with a signal, and the signal goes to the process
// that is at the keyboard. Here that is the process running the
// scenario, because the command runs inside it.
func raiseWindowChanged() error {
	return syscall.Kill(os.Getpid(), syscall.SIGWINCH)
}
