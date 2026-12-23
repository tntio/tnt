//go:build !linux

package blockwriter

import (
	"context"
	"fmt"
	"io"
	"runtime"

	"gitea.com/tnthub/tnt/internal/api"
)

// CheckHost refuses a host where NBD and ext4/xfs mounts are not available.
func CheckHost() error {
	return fmt.Errorf("mounting a block needs Linux and root — this is %s", runtime.GOOS)
}

// Mount is not available outside Linux.
func Mount(ctx context.Context, client *api.Client, block api.Block, mountpoint string, out io.Writer) error {
	return CheckHost()
}

// MountReadOnly is not available outside Linux.
func MountReadOnly(ctx context.Context, client *api.Client, block api.Block, mountpoint string, out io.Writer) error {
	return CheckHost()
}

// Umount is not available outside Linux.
func Umount(ctx context.Context, mountpoint string) error {
	return CheckHost()
}

// UmountForce is not available outside Linux.
func UmountForce(ctx context.Context, mountpoint string) (*ForceReport, error) {
	return nil, CheckHost()
}

// MountSpec is what a node knows about the root block a box starts with.
type MountSpec struct {
	BlockID   string
	BlockName string
	FS        string
	Size      int64
	Writer    string
	Ticket    string
}

// Handle is a mounted root block.
type Handle struct {
	rootfs string
}

// Rootfs returns the mountpoint.
func (h *Handle) Rootfs() string { return h.rootfs }

// Close is not available outside Linux.
func (h *Handle) Close(ctx context.Context) error { return CheckHost() }

// MountRoot is not available outside Linux.
func MountRoot(ctx context.Context, client *api.Client, mountpoint string, spec MountSpec) (*Handle, error) {
	return nil, CheckHost()
}
