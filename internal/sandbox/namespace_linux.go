//go:build linux

package sandbox

import (
	"fmt"
	"net"
	"os"
	"runtime"
	"time"

	"golang.org/x/sys/unix"
)

// dialInNamespace opens a connection to an address, from inside a network
// namespace.
//
// The namespace is the box's: the connection is made as if it came from
// the box itself, so the box's own loopback is the box's own loopback. The
// machine cannot reach it any other way — the box has a network of its
// own, and what is on its loopback is not on the machine's.
//
// It is how containerd forwards a port into a pod, and how Kubernetes'
// port-forward reaches a service that listens on 127.0.0.1 inside a pod.
//
// The thread is held while the namespace is entered: a network namespace
// belongs to a thread, and Go moves goroutines between threads. The thread
// goes back to where it was before it is let go — it belongs to the
// machine, and it will carry other work.
//
// The address is one the caller has already resolved: the machine's own
// resolver is not reachable from inside the box.
func dialInNamespace(path string, address string, timeout time.Duration) (net.Conn, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	own, err := os.Open("/proc/self/ns/net")
	if err != nil {
		return nil, fmt.Errorf("the machine's own network namespace: %w", err)
	}
	defer own.Close()

	box, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("the box's network namespace %q: %w", path, err)
	}
	defer box.Close()

	if err := unix.Setns(int(box.Fd()), unix.CLONE_NEWNET); err != nil {
		return nil, fmt.Errorf("enter the box's network namespace: %w", err)
	}
	defer unix.Setns(int(own.Fd()), unix.CLONE_NEWNET)

	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.Dial("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("the box cannot be reached at %s: %w", address, err)
	}
	return conn, nil
}
