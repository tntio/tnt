//go:build !unix

package cli

import (
	"io"
	"os"
	"time"

	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/term"
)

// watchWindow tells the session about every change of the window.
//
// There is no signal for a window that changes on this machine, so the
// window is looked at every second. It is the way Coder does it here
// too.
//
// The returned function stops the watching.
func watchWindow(session *gossh.Session, in io.Reader) func() {
	f, isFile := in.(*os.File)
	if !isFile {
		return func() {}
	}
	fd := int(f.Fd())

	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				width, height, err := term.GetSize(fd)
				if err != nil {
					continue
				}
				_ = session.WindowChange(height, width)
			}
		}
	}()

	return func() { close(done) }
}
