//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package pty

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Open opens a terminal and returns its two ends.
//
// The master is the end the owner holds: it is what is read from and
// written to, and what the size is set on. The slave is the end the
// program inside the terminal holds.
func Open() (*os.File, *os.File, error) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open the terminal: %w", err)
	}
	// The slave is locked until it is granted and unlocked. A terminal
	// that is granted already says so here, and the answer is dropped.
	_ = ioctl(master, unix.TIOCPTYGRANT, 0)
	unlock := 0
	if err := ioctl(master, unix.TIOCPTYUNLK, uintptr(unsafe.Pointer(&unlock))); err != nil {
		master.Close()
		return nil, nil, fmt.Errorf("unlock the terminal: %w", err)
	}
	var name [128]byte
	if err := ioctl(master, unix.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name[0]))); err != nil {
		master.Close()
		return nil, nil, fmt.Errorf("ask which terminal it is: %w", err)
	}
	slave, err := os.OpenFile(strings.TrimRight(string(name[:]), "\x00"), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		master.Close()
		return nil, nil, fmt.Errorf("open the terminal's other end: %w", err)
	}
	return master, slave, nil
}

// ioctl says something to the terminal.
//
// Some of the terminal's questions are answered with a string, and no
// helper in the standard library asks them that way.
func ioctl(f *os.File, request uintptr, arg uintptr) error {
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), request, arg); errno != 0 {
		return errno
	}
	return nil
}

// SetSize sets the size of the terminal.
//
// The kernel tells the terminal's session about it: the command inside
// hears a SIGWINCH, the way a program at a keyboard does when the
// window is pulled.
func SetSize(f *os.File, size Winsize) error {
	return unix.IoctlSetWinsize(int(f.Fd()), unix.TIOCSWINSZ, &unix.Winsize{
		Row: size.Rows,
		Col: size.Cols,
	})
}

// Size returns the size of the terminal.
func Size(f *os.File) (Winsize, error) {
	ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		return Winsize{}, err
	}
	return Winsize{Rows: uint16(ws.Row), Cols: uint16(ws.Col)}, nil
}

// attach makes the command the leader of the terminal's session.
func attach(cmd *exec.Cmd, slave *os.File) {
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:  true,
		Setctty: true,
	}
}
