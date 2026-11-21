package store

import (
	"fmt"
	"os"
	"time"
)

// The state file is served by two processes: the platform and the gateway.
// They share it — one file, one truth — and each of them writes its own
// part of it: the platform writes the boxes, the fleets and the nodes, and
// the gateway writes the connections.
//
// Two processes writing one file is a race: whoever writes last wins, and
// the winner's copy was read before the loser wrote. So the file has a
// lock, and the write is done in one piece:
//
//   - the writer takes the lock,
//   - reads the file again, so it sees what the other one has written,
//   - changes its own part and leaves the other's alone,
//   - writes the file in one piece, so a reader never sees half of it,
//   - lets the lock go.
//
// The lock is a file of its own. A lock on the state file itself would
// have to be taken before the file is read, and reading it is what tells
// the writer whether there is a state file at all.
const (
	// lockWait is how long the writer waits between tries.
	lockWait = 20 * time.Millisecond
	// lockTimeout is how long a writer waits for the lock at all.
	//
	// A writer that cannot get the lock gives up rather than wait for
	// ever: the platform must answer its clients.
	lockTimeout = 5 * time.Second
	// lockStale is how long a lock may sit there before it is taken to
	// be nobody's.
	//
	// A process that died while holding the lock leaves it behind, and
	// the file would be locked for ever.
	lockStale = 30 * time.Second
)

// lockState takes the state file's lock.
//
// The returned function gives it back. It is safe to call more than once.
func lockState(path string) (func(), error) {
	lockPath := path + ".lock"
	deadline := time.Now().Add(lockTimeout)

	for {
		file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			file.Close()
			return func() { os.Remove(lockPath) }, nil
		}
		if !os.IsExist(err) {
			return nil, fmt.Errorf("lock the state file: %w", err)
		}

		// A lock that has been there for too long belongs to a process
		// that is not there any more.
		if info, statErr := os.Stat(lockPath); statErr == nil && time.Since(info.ModTime()) > lockStale {
			os.Remove(lockPath)
			continue
		}

		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the state file is locked by another process")
		}
		time.Sleep(lockWait)
	}
}
