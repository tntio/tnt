//go:build unix

package cli

import (
	"io"
	"os"
	"os/signal"
	"syscall"

	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/term"
)

// watchWindow tells the session about every change of the window.
//
// The signal is the one a terminal sends when it is pulled. The person
// at the keyboard hears nothing about it, but the program in the box
// has to lay itself out again for the window there is now.
//
// The returned function stops the watching.
func watchWindow(session *gossh.Session, in io.Reader) func() {
	f, isFile := in.(*os.File)
	if !isFile {
		return func() {}
	}
	fd := int(f.Fd())

	changed := make(chan os.Signal, 1)
	signal.Notify(changed, syscall.SIGWINCH)

	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-changed:
				width, height, err := term.GetSize(fd)
				if err != nil {
					continue
				}
				_ = session.WindowChange(height, width)
			}
		}
	}()

	return func() {
		signal.Stop(changed)
		close(done)
	}
}
