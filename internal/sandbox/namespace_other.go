//go:build !linux

package sandbox

import (
	"fmt"
	"net"
	"time"
)

// dialInNamespace opens a connection to an address, from inside a network
// namespace.
//
// There is no such thing here: a network namespace is a Linux thing, and a
// fleet node only runs on Linux. The machine that asks for one gets the
// answer that says so.
func dialInNamespace(path string, address string, timeout time.Duration) (net.Conn, error) {
	return nil, fmt.Errorf("a network namespace is a Linux thing, and this machine is not Linux")
}
