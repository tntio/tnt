package main_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/cucumber/godog"
	"golang.org/x/term"

	"gitea.com/tnthub/tnt/internal/pty"
)

// scenarioTerminal is a terminal a scenario gave its command.
//
// A command that sits at a keyboard behaves differently from one that
// does not: it asks for a terminal, it changes the local one, and it is
// told when the window moves. A scenario can only see that with a
// terminal of its own.
type scenarioTerminal struct {
	mu     sync.Mutex
	master *os.File
	slave  *os.File
	// before is how the terminal was set up before the command ran, and
	// after is how the command left it.
	before *term.State
	after  *term.State
	// seen is what the terminal has shown.
	seen bytes.Buffer
}

// newScenarioTerminal opens a terminal for a scenario.
//
// The size is the one the scenario asks for: a command that is given a
// terminal copies it, and the box is told about it.
func newScenarioTerminal(rows, cols int) (*scenarioTerminal, error) {
	master, slave, err := pty.Open()
	if err != nil {
		return nil, err
	}
	if rows > 0 && cols > 0 {
		size := pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)}
		if err := pty.SetSize(master, size); err != nil {
			master.Close()
			slave.Close()
			return nil, err
		}
	}
	t := &scenarioTerminal{master: master, slave: slave}
	// Whatever the terminal shows is kept: the scenario asks about it
	// later.
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := master.Read(buf)
			if n > 0 {
				t.mu.Lock()
				t.seen.Write(buf[:n])
				t.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	return t, nil
}

// output is what the terminal has shown.
func (t *scenarioTerminal) output() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.seen.String()
}

// type writes what a person at the keyboard would type.
func (t *scenarioTerminal) typeText(text string) error {
	_, err := t.master.WriteString(text)
	return err
}

// resize makes the window another size.
//
// The kernel does not tell anybody about a window that moved on its
// own: the terminal's session is told, and here that is the process
// itself — the same way a terminal at the keyboard says so.
func (t *scenarioTerminal) resize(rows, cols int) error {
	size := pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)}
	if err := pty.SetSize(t.master, size); err != nil {
		return err
	}
	return raiseWindowChanged()
}

// snapshot remembers how the terminal is set up right now.
func (t *scenarioTerminal) snapshot() error {
	state, err := term.GetState(int(t.slave.Fd()))
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.after = state
	return nil
}

// rememberBefore remembers how the terminal was set up before the
// command ran.
func (t *scenarioTerminal) rememberBefore() error {
	state, err := term.GetState(int(t.slave.Fd()))
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.before = state
	return nil
}

// restored says whether the terminal is the way it was.
func (t *scenarioTerminal) restored() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.before == nil || t.after == nil {
		return false
	}
	return reflect.DeepEqual(t.before, t.after)
}

// close puts the terminal away.
func (t *scenarioTerminal) close() {
	t.master.Close()
	t.slave.Close()
}

// waitForOutput waits until the terminal has shown something.
//
// A command at a keyboard says something before it waits for the next
// thing to be typed: a scenario that types too early would type into a
// terminal that is not listening yet.
func (t *scenarioTerminal) waitForOutput(want string, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if bytes.Contains([]byte(t.output()), []byte(want)) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// terminalError says what is wrong with the scenario's terminal.
func terminalError(err error) error {
	return fmt.Errorf("the scenario's terminal: %w", err)
}

// scenarioTerminal is the terminal the scenario gave its command.
func (st *scenarioState) scenarioTerminal() *scenarioTerminal {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.terminal
}

// waitForOutput waits until the output says what the scenario is
// waiting for.
//
// A command at a keyboard says something before it waits for the next
// thing to be typed: a scenario that types too early would type into a
// session that is not listening yet.
func (st *scenarioState) waitForOutput(want string, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if strings.Contains(st.out(), want) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// runInTerminal runs a command at a keyboard.
//
// The command is given a terminal of the scenario's own: a command at a
// keyboard behaves differently — it asks for a terminal, it changes the
// local one, and it is told when the window moves — and a scenario can
// only see that with a terminal of its own.
//
// A command in the background is a session that is still open.
func runInTerminal(ctx context.Context, st *scenarioState, rows, cols int, cmd, apiURL string, gw *fakeGateway, gwTLS *tls.Config, background bool) (context.Context, error) {
	term, err := newScenarioTerminal(rows, cols)
	if err != nil {
		return ctx, fmt.Errorf("%w: %v", godog.ErrSkip, err)
	}
	st.mu.Lock()
	st.terminal = term
	st.mu.Unlock()
	if err := term.rememberBefore(); err != nil {
		return ctx, terminalError(err)
	}

	if background {
		return startBackground(ctx, st, cmd, apiURL, gw, gwTLS, "")
	}

	code := runCLI(ctx, st, cmd, apiURL, gw, gwTLS)
	if err := term.snapshot(); err != nil {
		return ctx, terminalError(err)
	}
	st.mu.Lock()
	st.exitCode = code
	st.done = true
	st.mu.Unlock()
	return ctx, nil
}
