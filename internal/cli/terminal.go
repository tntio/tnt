package cli

import (
	"errors"
	"io"
	"os"

	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/term"
)

// rawTerminal puts the terminal into raw mode and returns the way back.
//
// Raw means: no echo (the box's terminal does the echoing), no line
// buffering (a key goes to the box the moment it is typed), no signal
// characters (Ctrl-C belongs to the program in the box), and no output
// translation (the box's terminal already ends its lines with \r\n).
//
// The terminal belongs to the person at the keyboard, so the way back is
// as important as the way there.
func rawTerminal(in io.Reader) (func(), error) {
	f, isFile := in.(*os.File)
	if !isFile {
		return nil, errors.New("there is no terminal here")
	}
	fd := int(f.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	return func() { _ = term.Restore(fd, state) }, nil
}

// sendWindowSize tells the session how big the window is.
//
// The size the session was asked for can be out of date already: the
// terminal may have been resized while the handshake was going on. The
// window is told again, now that there is a session to tell.
func sendWindowSize(session *gossh.Session, in io.Reader) {
	f, isFile := in.(*os.File)
	if !isFile {
		return
	}
	width, height, err := term.GetSize(int(f.Fd()))
	if err != nil {
		return
	}
	_ = session.WindowChange(height, width)
}
