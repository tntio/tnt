package pty

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestOpen_TheTerminalHasTwoEnds is what a terminal is: two ends, and
// what is written to one comes out of the other.
func TestOpen_TheTerminalHasTwoEnds(t *testing.T) {
	master, slave, err := Open()
	if err != nil {
		t.Fatalf("open a terminal: %v", err)
	}
	defer master.Close()
	defer slave.Close()

	if _, err := master.Write([]byte("hello\n")); err != nil {
		t.Fatalf("write to the terminal: %v", err)
	}
	buf := make([]byte, 16)
	n, err := slave.Read(buf)
	if err != nil {
		t.Fatalf("read from the terminal: %v", err)
	}
	if got := string(buf[:n]); got != "hello\n" {
		t.Errorf("the terminal said %q, want %q", got, "hello\n")
	}
}

// TestSetSize_TheSizeIsTheSizeOfTheTerminal is the whole point of
// holding the master: the size of the terminal can be changed by the
// one who holds it.
func TestSetSize_TheSizeIsTheSizeOfTheTerminal(t *testing.T) {
	master, slave, err := Open()
	if err != nil {
		t.Fatalf("open a terminal: %v", err)
	}
	defer master.Close()
	defer slave.Close()

	if err := SetSize(master, Winsize{Rows: 31, Cols: 97}); err != nil {
		t.Fatalf("set the size: %v", err)
	}
	got, err := Size(slave)
	if err != nil {
		t.Fatalf("ask the size: %v", err)
	}
	if got.Rows != 31 || got.Cols != 97 {
		t.Errorf("the terminal is %d rows by %d columns, want 31 by 97", got.Rows, got.Cols)
	}
}

// TestAttach_TheCommandHearsTheWindow is what the master is for: the
// command inside the terminal is told when the size changes.
func TestAttach_TheCommandHearsTheWindow(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skipf("no shell to run: %v", err)
	}

	master, slave, err := Open()
	if err != nil {
		t.Fatalf("open a terminal: %v", err)
	}
	defer master.Close()

	if err := SetSize(master, Winsize{Rows: 24, Cols: 80}); err != nil {
		t.Fatalf("set the size: %v", err)
	}

	cmd := exec.Command("/bin/sh", "-c", "stty size; sleep 5")
	Attach(cmd, slave)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the command: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	// The command holds the other end now.
	slave.Close()

	out := make(chan string, 1)
	go func() {
		buf := make([]byte, 256)
		n, _ := master.Read(buf)
		out <- string(buf[:n])
	}()

	select {
	case got := <-out:
		if !strings.Contains(got, "24 80") {
			t.Fatalf("the command said %q about its terminal, want it to say %q", got, "24 80")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("the command did not answer")
	}
}
