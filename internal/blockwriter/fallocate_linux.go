//go:build linux

package blockwriter

import (
	"os"

	"golang.org/x/sys/unix"
)

// reserveFile allocates backing blocks for a page before data is written, so
// a full scratch disk reports ENOSPC before an existing page is modified.
func reserveFile(f *os.File, off, length int64) error {
	if f == nil || length <= 0 {
		return nil
	}
	return unix.Fallocate(int(f.Fd()), unix.FALLOC_FL_KEEP_SIZE, off, length)
}
