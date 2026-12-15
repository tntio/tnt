//go:build linux

package blockwriter

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
)

// Import extracts a tar archive into a block as its filesystem contents.
//
// The block must be detached. A newly created empty block is formatted first;
// an existing block keeps its filesystem and the archive is extracted over it,
// which requires force. All writes stay in the writer's COW layer until the
// archive has been extracted and the filesystem has been unmounted cleanly, so
// a failed import leaves the previous published head untouched.
func Import(ctx context.Context, client *api.Client, block api.Block, archive string, force bool) (ImportResult, error) {
	if err := CheckHost(); err != nil {
		return ImportResult{}, err
	}
	archive = strings.TrimSpace(archive)
	if archive == "" {
		return ImportResult{}, fmt.Errorf("the import archive is empty")
	}
	abs, err := filepath.Abs(archive)
	if err != nil {
		return ImportResult{}, fmt.Errorf("resolve the import archive: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return ImportResult{}, fmt.Errorf("open the import archive: %w", err)
	}
	if !info.Mode().IsRegular() {
		return ImportResult{}, fmt.Errorf("the import archive %s is not a regular file", abs)
	}
	if _, err := exec.LookPath("tar"); err != nil {
		return ImportResult{}, fmt.Errorf("importing a tar archive needs tar: %w", err)
	}
	if !force {
		inspect, err := client.InspectBlock(ctx, block.ID)
		if err != nil {
			return ImportResult{}, err
		}
		if inspect.Head != "" || inspect.Manifest != nil {
			return ImportResult{}, fmt.Errorf("block %q already has a published filesystem; pass --force to import into it", block.Name)
		}
	}

	mountpoint, err := os.MkdirTemp("", "tnt-block-import-*")
	if err != nil {
		return ImportResult{}, fmt.Errorf("make the import mountpoint: %w", err)
	}
	defer os.RemoveAll(mountpoint)

	w, err := ForLocal(ctx, client, block)
	if err != nil {
		return ImportResult{}, err
	}
	if !force && !w.Empty() {
		abortCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		w.Abort(abortCtx)
		return ImportResult{}, fmt.Errorf("block %q already has a published filesystem; pass --force to import into it", block.Name)
	}

	dev, err := attachNBD(w)
	if err != nil {
		abortCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		w.Abort(abortCtx)
		return ImportResult{}, err
	}
	mounted := false
	cleanupFailed := func(cause error) (ImportResult, error) {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if mounted {
			_ = unmountDir(mountpoint)
		}
		dev.close()
		w.Abort(cleanCtx)
		return ImportResult{}, cause
	}

	if w.Empty() {
		if err := formatDevice(dev.path, w.fs); err != nil {
			return cleanupFailed(err)
		}
	}
	if err := mountDevice(dev.path, w.fs, mountpoint, false); err != nil {
		return cleanupFailed(err)
	}
	mounted = true
	w.StartMaintenance(ctx)

	args := []string{
		"--numeric-owner",
		"--xattrs",
		"--xattrs-include=*",
		"--acls",
		"--selinux",
		"-xpf", abs,
		"-C", mountpoint,
	}
	if output, err := exec.CommandContext(ctx, "tar", args...).CombinedOutput(); err != nil {
		return cleanupFailed(fmt.Errorf("import %s into %s: %w: %s", archive, block.Name, err, strings.TrimSpace(string(output))))
	}

	cleanCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := unmountDir(mountpoint); err != nil {
		dev.close()
		w.Abort(cleanCtx)
		return ImportResult{}, err
	}
	mounted = false
	dev.close()
	if err := w.Final(cleanCtx); err != nil {
		return ImportResult{}, err
	}
	return ImportResult{Size: w.size, ArchiveBytes: info.Size()}, nil
}
