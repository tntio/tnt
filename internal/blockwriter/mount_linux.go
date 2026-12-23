//go:build linux

package blockwriter

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"gitea.com/tnthub/tnt/internal/api"
)

// NBD ioctls (linux/nbd.h).
const (
	nbdSetSock       = 0xab00
	nbdSetBlkSize    = 0xab01
	nbdSetSize       = 0xab02
	nbdDoIt          = 0xab03
	nbdClearSock     = 0xab04
	nbdClearQueue    = 0xab05
	nbdSetSizeBlocks = 0xab07
	nbdDisconnect    = 0xab08
	nbdSetTimeout    = 0xab09
	nbdSetFlags      = 0xab0a

	nbdFlagHasFlags       = 1 << 0
	nbdFlagReadOnly       = 1 << 1
	nbdFlagSendFlush      = 1 << 2
	nbdFlagSendTrim       = 1 << 5
	nbdFlagSendWriteZeros = 1 << 6

	nbdRequestMagic = 0x25609513
	nbdReplyMagic   = 0x67446698

	nbdCmdRead        = 0
	nbdCmdWrite       = 1
	nbdCmdDisc        = 2
	nbdCmdFlush       = 3
	nbdCmdTrim        = 4
	nbdCmdWriteZeroes = 6
)

// CheckHost verifies this is a Linux machine running as root.
func CheckHost() error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("mounting a block needs root")
	}
	return nil
}

// nbdDevice is one attached kernel NBD device serving a Writer.
type nbdDevice struct {
	path       string
	file       *os.File
	peer       *os.File
	kernelSock int
	writer     *Writer
	server     sync.WaitGroup
	doItErr    chan error
	once       sync.Once
}

func ioctl(fd uintptr, cmd uintptr, arg uintptr) error {
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, fd, cmd, arg)
	if errno != 0 {
		return errno
	}
	return nil
}

func nbdBusy(path string) bool {
	name := filepath.Base(path)
	raw, err := os.ReadFile(filepath.Join("/sys/block", name, "pid"))
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(raw)) != ""
}

func attachNBD(w *Writer) (*nbdDevice, error) {
	// The nbd module may not be loaded yet.
	_ = exec.Command("modprobe", "nbd").Run()

	var dev *nbdDevice
	for i := 0; i < 16; i++ {
		path := fmt.Sprintf("/dev/nbd%d", i)
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			continue
		}
		// One writer per device, across processes and goroutines: a
		// device whose previous mount is still finishing its cleanup
		// must be skipped, not reconfigured underneath it.
		if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			f.Close()
			continue
		}
		if nbdBusy(path) {
			f.Close()
			continue
		}
		pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("make the nbd socket: %w", err)
		}
		kernelSock := pair[0]
		userSock := pair[1]
		if err := ioctl(f.Fd(), nbdSetSock, uintptr(kernelSock)); err != nil {
			unix.Close(kernelSock)
			unix.Close(userSock)
			f.Close()
			continue // busy or unusable device; try the next
		}
		fail := func(err error) (*nbdDevice, error) {
			_ = ioctl(f.Fd(), nbdDisconnect, 0)
			_ = ioctl(f.Fd(), nbdClearQueue, 0)
			_ = ioctl(f.Fd(), nbdClearSock, 0)
			unix.Close(kernelSock)
			unix.Close(userSock)
			f.Close()
			return nil, err
		}
		if err := ioctl(f.Fd(), nbdSetBlkSize, uintptr(pageSize)); err != nil {
			fail(err)
			return nil, fmt.Errorf("set the nbd block size: %w", err)
		}
		blocks := uint64(w.size / pageSize)
		if err := ioctl(f.Fd(), nbdSetSizeBlocks, uintptr(blocks)); err != nil {
			fail(err)
			return nil, fmt.Errorf("set the nbd size: %w", err)
		}
		flags := uintptr(nbdFlagHasFlags | nbdFlagSendFlush | nbdFlagSendTrim | nbdFlagSendWriteZeros)
		if w.readOnly && !w.localWrites {
			flags = uintptr(nbdFlagHasFlags | nbdFlagReadOnly)
		}
		_ = ioctl(f.Fd(), nbdSetFlags, flags)
		// Object-store checkpoints can take well over 30 seconds when a large
		// pack is uploaded slowly. NBD FLUSH waits for the checkpoint, so a
		// short kernel timeout would kill the connection and shut down the
		// mounted filesystem mid-upload.
		_ = ioctl(f.Fd(), nbdSetTimeout, 600)

		peer := os.NewFile(uintptr(userSock), "nbd-user")
		dev = &nbdDevice{
			path:       path,
			file:       f,
			peer:       peer,
			kernelSock: kernelSock,
			writer:     w,
			doItErr:    make(chan error, 1),
		}
		dev.server.Add(1)
		go func() {
			defer dev.server.Done()
			serveNBD(peer, w)
		}()
		go func() {
			err := ioctl(f.Fd(), nbdDoIt, 0)
			dev.doItErr <- err
		}()

		// NBD_DO_IT is what actually claims the device (and sets
		// /sys/block/nbdX/pid). Wait until it is running, or failed
		// because somebody else claimed the device in the meantime.
		ready := false
		startErr := error(fmt.Errorf("the nbd device %s did not come up", path))
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			select {
			case err := <-dev.doItErr:
				if err == nil {
					err = fmt.Errorf("the nbd device %s stopped before it started", path)
				}
				startErr = err
				goto failed
			default:
			}
			if nbdBusy(path) {
				ready = true
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if !ready {
			goto failed
		}
		break

	failed:
		_ = ioctl(f.Fd(), nbdDisconnect, 0)
		_ = ioctl(f.Fd(), nbdClearQueue, 0)
		peer.Close()
		select {
		case <-dev.doItErr:
		case <-time.After(time.Second):
		}
		_ = ioctl(f.Fd(), nbdClearSock, 0)
		if dev.kernelSock >= 0 {
			unix.Close(dev.kernelSock)
		}
		f.Close()
		dev.server.Wait()
		dev = nil
		_ = startErr
		// Try the next device.
	}
	if dev == nil {
		return nil, fmt.Errorf("no free /dev/nbd device — is the kernel nbd module available?")
	}
	return dev, nil
}

func (d *nbdDevice) close() {
	d.once.Do(func() {
		_ = ioctl(d.file.Fd(), nbdDisconnect, 0)
		_ = ioctl(d.file.Fd(), nbdClearQueue, 0)
		d.peer.Close()
		select {
		case <-d.doItErr:
		case <-time.After(2 * time.Second):
		}
		_ = ioctl(d.file.Fd(), nbdClearSock, 0)
		if d.kernelSock >= 0 {
			unix.Close(d.kernelSock)
		}
		d.file.Close()
		d.server.Wait()
	})
}

func nbdErrno(err error) uint32 {
	switch {
	case errors.Is(err, syscall.ENOSPC):
		return 28 // ENOSPC
	case errors.Is(err, syscall.EROFS):
		return 30 // EROFS
	case errors.Is(err, ErrLeaseLost):
		return 5 // EIO
	default:
		return 5 // EIO
	}
}

func serveNBD(conn *os.File, w *Writer) {
	var replyMu sync.Mutex
	sendReply := func(errno uint32, handle []byte, data []byte) {
		replyMu.Lock()
		replyNBD(conn, errno, handle, data)
		replyMu.Unlock()
	}
	type pendingOps struct {
		mu    sync.Mutex
		cond  *sync.Cond
		items map[int64]bool
	}
	pending := &pendingOps{items: map[int64]bool{}}
	pending.cond = sync.NewCond(&pending.mu)
	finish := func(seq int64) {
		pending.mu.Lock()
		delete(pending.items, seq)
		pending.cond.Broadcast()
		pending.mu.Unlock()
	}
	waitBefore := func(seq int64) {
		pending.mu.Lock()
		defer pending.mu.Unlock()
		for {
			found := false
			for s := range pending.items {
				if s < seq {
					found = true
					break
				}
			}
			if !found {
				return
			}
			pending.cond.Wait()
		}
	}

	var wg sync.WaitGroup
	var seq int64
	header := make([]byte, 28)
	for {
		if _, err := io.ReadFull(conn, header); err != nil {
			break
		}
		magic := binary.BigEndian.Uint32(header[0:4])
		if magic != nbdRequestMagic {
			break
		}
		typ := binary.BigEndian.Uint32(header[4:8])
		handle := append([]byte(nil), header[8:16]...)
		from := int64(binary.BigEndian.Uint64(header[16:24]))
		length := int64(binary.BigEndian.Uint32(header[24:28]))
		cmd := typ & 0xffff
		if cmd == nbdCmdDisc {
			sendReply(0, handle, nil)
			break
		}
		var payload []byte
		if cmd == nbdCmdWrite {
			payload = make([]byte, length)
			if _, err := io.ReadFull(conn, payload); err != nil {
				break
			}
		}
		seq++
		cur := seq
		pending.mu.Lock()
		pending.items[cur] = true
		pending.mu.Unlock()
		wg.Add(1)
		go func(cur int64, cmd uint32, handle []byte, from, length int64, payload []byte) {
			defer wg.Done()
			var errno uint32
			var readData []byte
			switch cmd {
			case nbdCmdRead:
				readData = make([]byte, length)
				if _, err := w.ReadAt(readData, from); err != nil && err != io.EOF {
					fmt.Fprintf(os.Stderr, "tnt block: read %s: %v\n", w.block.Name, err)
					errno = nbdErrno(err)
					readData = nil
				}
			case nbdCmdWrite:
				if _, err := w.WriteAt(payload, from); err != nil {
					fmt.Fprintf(os.Stderr, "tnt block: write %s: %v\n", w.block.Name, err)
					errno = nbdErrno(err)
				}
			case nbdCmdFlush:
				waitBefore(cur)
				if err := w.Flush(context.Background()); err != nil {
					fmt.Fprintf(os.Stderr, "tnt block: flush %s: %v\n", w.block.Name, err)
					errno = nbdErrno(err)
				}
			case nbdCmdTrim:
				waitBefore(cur)
				if err := w.WriteZeroesAt(from, length); err != nil {
					fmt.Fprintf(os.Stderr, "tnt block: discard %s: %v\n", w.block.Name, err)
					errno = nbdErrno(err)
				}
			case nbdCmdWriteZeroes:
				waitBefore(cur)
				if err := w.WriteZeroesAt(from, length); err != nil {
					fmt.Fprintf(os.Stderr, "tnt block: write zeroes %s: %v\n", w.block.Name, err)
					errno = nbdErrno(err)
				}
			default:
				errno = 22 // EINVAL
			}
			if errno == 0 && cmd == nbdCmdRead {
				sendReply(0, handle, readData)
			} else {
				sendReply(errno, handle, nil)
			}
			finish(cur)
		}(cur, cmd, handle, from, length, payload)
	}
	wg.Wait()
}

func replyNBD(conn *os.File, errno uint32, handle []byte, data []byte) {
	reply := make([]byte, 16)
	binary.BigEndian.PutUint32(reply[0:4], nbdReplyMagic)
	binary.BigEndian.PutUint32(reply[4:8], errno)
	copy(reply[8:16], handle)
	_, _ = conn.Write(reply)
	if data != nil {
		_, _ = conn.Write(data)
	}
}

func ensureMountedDir(mountpoint string) error {
	if err := os.MkdirAll(mountpoint, 0o755); err != nil {
		return fmt.Errorf("make the mountpoint: %w", err)
	}
	return nil
}

func formatDevice(ctx context.Context, device, fs string) error {
	var cmd *exec.Cmd
	switch fs {
	case api.BlockFSExt4:
		cmd = exec.CommandContext(ctx, "mkfs.ext4", "-q", "-F", device)
	case api.BlockFSXFS:
		cmd = exec.CommandContext(ctx, "mkfs.xfs", "-f", device)
	default:
		return fmt.Errorf("unsupported filesystem %q", fs)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("format %s as %s: %w: %s", device, fs, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// growFilesystem grows a mounted filesystem to fill its block device. It is
// only called when the block was resized and its published filesystem is
// still smaller than the device; a filesystem that already spans the whole
// device is left alone, so an ordinary mount never pays for it.
func growFilesystem(ctx context.Context, device, fs, mountpoint string) error {
	var cmd *exec.Cmd
	switch fs {
	case api.BlockFSExt4:
		cmd = exec.CommandContext(ctx, "resize2fs", device)
	case api.BlockFSXFS:
		cmd = exec.CommandContext(ctx, "xfs_growfs", mountpoint)
	default:
		return fmt.Errorf("unsupported filesystem %q", fs)
	}
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	text := strings.TrimSpace(string(out))
	lowered := strings.ToLower(text + " " + err.Error())
	if strings.Contains(lowered, "nothing to do") || strings.Contains(lowered, "data size unchanged") {
		return nil
	}
	return fmt.Errorf("grow the %s filesystem on %s: %w: %s", fs, device, err, text)
}

func mountDevice(ctx context.Context, device, fs, mountpoint string, readOnly bool) error {
	var attempts [][]string
	if readOnly {
		// The read-only mount has a temporary local overlay, so the backing
		// NBD device is writable for journal replay. The filesystem itself is
		// mounted read-only; replay writes land only in the discarded overlay.
		// If a filesystem still refuses, fall back to skipping the journal.
		opts := []string{"ro"}
		switch fs {
		case api.BlockFSExt4:
			opts = append(opts, "ro,noload")
		case api.BlockFSXFS:
			opts = append(opts, "ro,norecovery")
		}
		for _, o := range opts {
			attempts = append(attempts, []string{"-t", fs, "-o", o, device, mountpoint})
		}
	} else {
		attempts = append(attempts, []string{"-t", fs, device, mountpoint})
	}
	var lastErr error
	for _, args := range attempts {
		cmd := exec.CommandContext(ctx, "mount", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			lastErr = fmt.Errorf("mount %s at %s: %w: %s", device, mountpoint, err, strings.TrimSpace(string(out)))
			continue
		}
		return nil
	}
	return lastErr
}

func unmountDir(mountpoint string) error {
	cmd := exec.Command("umount", mountpoint)
	if out, err := cmd.CombinedOutput(); err != nil {
		// Fall back to the lazy unmount: a busy mountpoint must not keep
		// the block attached forever, and the disk data is already safe
		// once the checkpoint commits.
		if out2, err2 := exec.Command("umount", "-l", mountpoint).CombinedOutput(); err2 != nil {
			return fmt.Errorf("unmount %s: %w: %s / %s", mountpoint, err, strings.TrimSpace(string(out)), strings.TrimSpace(string(out2)))
		}
	}
	return nil
}

// Mount mounts a block on this machine and stays until ctx is cancelled
// or `tnt block umount` asks it to stop. The CLI runs this in a detached
// daemon process; the command that started it returns once the mount is up.
func Mount(ctx context.Context, client *api.Client, block api.Block, mountpoint string, out io.Writer) error {
	return mountBlock(ctx, client, block, mountpoint, out, false)
}

// MountReadOnly mounts a block's published head read-only without taking
// its writer lease.
func MountReadOnly(ctx context.Context, client *api.Client, block api.Block, mountpoint string, out io.Writer) error {
	return mountBlock(ctx, client, block, mountpoint, out, true)
}

func mountBlock(ctx context.Context, client *api.Client, block api.Block, mountpoint string, out io.Writer, readOnly bool) error {
	if err := CheckHost(); err != nil {
		return err
	}
	abs, err := filepath.Abs(mountpoint)
	if err != nil {
		return err
	}
	mountpoint = abs
	if err := ensureMountedDir(mountpoint); err != nil {
		return err
	}
	sockPath := socketPathFor(mountpoint)
	if _, err := os.Stat(sockPath); err == nil {
		if conn, derr := net.DialTimeout("unix", sockPath, 500*time.Millisecond); derr == nil {
			conn.Close()
			return fmt.Errorf("a block is already mounted at %s", mountpoint)
		}
		os.Remove(sockPath)
	}
	// A state file without a live daemon describes a mount that is gone.
	statePath := statePathFor(mountpoint)
	os.Remove(statePath)
	if err := os.MkdirAll(mountRegistryDir, 0o755); err != nil {
		return fmt.Errorf("make the mount registry: %w", err)
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("listen for umount: %w", err)
	}
	stop := make(chan struct{})
	var stopOnce sync.Once
	triggerStop := func() { stopOnce.Do(func() { close(stop) }) }
	var acceptWG sync.WaitGroup
	acceptWG.Add(1)
	go func() {
		defer acceptWG.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 64)
			n, _ := conn.Read(buf)
			if strings.TrimSpace(string(buf[:n])) == "umount" {
				triggerStop()
			}
			conn.Close()
		}
	}()
	// Every write layer this mount makes lives in a directory of its own, so
	// that a forced unmount can take all of them away — including layers
	// rotated after the state file was written. The directory is removed
	// when the mount ends, like the layers themselves.
	layerDir, err := os.MkdirTemp("", "tnt-block-")
	if err != nil {
		ln.Close()
		os.Remove(sockPath)
		acceptWG.Wait()
		return fmt.Errorf("make the write layer directory: %w", err)
	}
	cleanupRegistry := func() {
		ln.Close()
		os.Remove(sockPath)
		os.Remove(statePath)
		os.RemoveAll(layerDir)
		acceptWG.Wait()
	}

	var w *Writer
	if readOnly {
		w, err = ForReadMountDir(ctx, client, block, layerDir)
	} else {
		w, err = ForLocalDir(ctx, client, block, layerDir)
	}
	if err != nil {
		cleanupRegistry()
		return err
	}
	if readOnly && w.Empty() {
		w.Abort(context.Background())
		cleanupRegistry()
		return fmt.Errorf("block %q has no published filesystem to mount read-only", block.Name)
	}
	wasEmpty := w.Empty()
	needsGrow := !readOnly && !wasEmpty && w.NeedsGrow()
	if needsGrow {
		// Do not let mount or grow flushes publish a manifest with the new
		// size before resize2fs/xfs_growfs has actually succeeded.
		w.DeferPublish()
	}
	// The state file is what `tnt block umount --force` reads to put this
	// machine back the way it was. Write it before the device exists, and
	// again once it does: a mount that cannot say what it left behind is
	// worse than a mount that did not happen.
	state := mountState{
		Mountpoint: mountpoint,
		BlockID:    block.ID,
		BlockName:  block.Name,
		FS:         block.FS,
		Size:       block.Size,
		ReadOnly:   readOnly,
		Writer:     w.WriterID(),
		ReaderID:   w.ReaderID(),
		PID:        os.Getpid(),
		LayerDir:   layerDir,
		Layers:     w.LocalFiles(),
		Socket:     sockPath,
		Log:        MountLogPath(mountpoint),
		StartedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	if err := writeMountState(statePath, state); err != nil {
		w.Abort(context.Background())
		cleanupRegistry()
		return err
	}
	// Start checkpoints before formatting/mounting: mkfs and the filesystem
	// can dirty tens of megabytes before the mountpoint is ready, and the
	// writer must be able to publish them instead of hitting the
	// unpublished-write limit.
	w.StartMaintenance(ctx)
	dev, err := attachNBD(w)
	if err != nil {
		w.Abort(context.Background())
		cleanupRegistry()
		return err
	}
	state.Device = dev.path
	state.Layers = w.LocalFiles()
	if err := writeMountState(statePath, state); err != nil {
		dev.close()
		w.Abort(context.Background())
		cleanupRegistry()
		return err
	}
	if !readOnly && wasEmpty {
		if err := formatDevice(ctx, dev.path, w.fs); err != nil {
			dev.close()
			w.Abort(context.Background())
			cleanupRegistry()
			return err
		}
	}
	if err := mountDevice(ctx, dev.path, w.fs, mountpoint, readOnly); err != nil {
		dev.close()
		w.Abort(context.Background())
		cleanupRegistry()
		return err
	}
	if needsGrow {
		if err := growFilesystem(ctx, dev.path, w.fs, mountpoint); err != nil {
			_ = unmountDir(mountpoint)
			dev.close()
			w.Abort(context.Background())
			cleanupRegistry()
			return err
		}
		w.AllowPublish()
		if err := w.PublishSize(ctx); err != nil {
			_ = unmountDir(mountpoint)
			dev.close()
			w.Abort(context.Background())
			cleanupRegistry()
			return fmt.Errorf("publish the resized filesystem: %w", err)
		}
	}
	if f, ok := out.(interface{ Sync() error }); ok {
		_ = f.Sync()
	}
	fmt.Fprintf(out, "Mounted %s at %s\n", block.Name, mountpoint)

	select {
	case <-ctx.Done():
	case <-stop:
	}

	cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// Unmounting issues many flush barriers; keep them local and let Final
	// publish the last checkpoint once.
	w.beginClose()
	var firstErr error
	if err := unmountDir(mountpoint); err != nil {
		firstErr = err
	}
	dev.close()
	if err := w.Final(cleanupCtx); err != nil && firstErr == nil {
		firstErr = err
	}
	// The writer deletes its temporary write layer in Final/Abort.
	cleanupRegistry()
	return firstErr
}

// Umount asks the background mount daemon of a mountpoint to unmount
// and finish its final checkpoint.
func Umount(ctx context.Context, mountpoint string) error {
	if err := CheckHost(); err != nil {
		return err
	}
	abs, err := filepath.Abs(mountpoint)
	if err != nil {
		return err
	}
	sockPath := socketPathFor(abs)
	conn, err := net.DialTimeout("unix", sockPath, time.Second)
	if err != nil {
		os.Remove(sockPath)
		return fmt.Errorf("no block is mounted at %s", abs)
	}
	_, _ = conn.Write([]byte("umount\n"))
	conn.Close()
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sockPath); os.IsNotExist(err) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return fmt.Errorf("the mount of %s did not finish in time", abs)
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
	dev    *nbdDevice
	writer *Writer
	cancel context.CancelFunc
	once   sync.Once
}

// Rootfs returns the directory the block is mounted at.
func (h *Handle) Rootfs() string { return h.rootfs }

// Close unmounts the root block, publishes the final checkpoint and
// releases the writer.
func (h *Handle) Close(ctx context.Context) error {
	var err error
	h.once.Do(func() {
		// Unmounting issues many flush barriers; keep them local and let
		// Final publish the last checkpoint once.
		h.writer.beginClose()
		var firstErr error
		if e := unmountDir(h.rootfs); e != nil {
			firstErr = e
		}
		h.dev.close()
		if e := h.writer.Final(ctx); e != nil && firstErr == nil {
			firstErr = e
		}
		if h.cancel != nil {
			h.cancel()
		}
		err = firstErr
	})
	return err
}

// MountRoot mounts a block as a box root on a Linux node.
func MountRoot(ctx context.Context, client *api.Client, mountpoint string, spec MountSpec) (*Handle, error) {
	if err := CheckHost(); err != nil {
		return nil, err
	}
	if err := ensureMountedDir(mountpoint); err != nil {
		return nil, err
	}
	block := api.Block{
		ID: spec.BlockID, Name: spec.BlockName, FS: spec.FS,
		Size: api.FormatBlockSize(spec.Size),
	}
	w, err := ForBox(ctx, client, block, spec.Writer, spec.Ticket)
	if err != nil {
		return nil, err
	}
	wasEmpty := w.Empty()
	needsGrow := !wasEmpty && w.NeedsGrow()
	if needsGrow {
		// Do not let mount or grow flushes publish a manifest with the new
		// size before resize2fs/xfs_growfs has actually succeeded.
		w.DeferPublish()
	}
	// The caller's context only covers the mount handshake. The heartbeat
	// and background checkpoints must keep running while formatting and
	// mounting, and for as long as the box is up, until Close stops the
	// writer.
	maintCtx, cancelMaint := context.WithCancel(context.Background())
	w.StartMaintenance(maintCtx)
	dev, err := attachNBD(w)
	if err != nil {
		cancelMaint()
		w.Abort(context.Background())
		return nil, err
	}
	if wasEmpty {
		if err := formatDevice(ctx, dev.path, w.fs); err != nil {
			dev.close()
			cancelMaint()
			w.Abort(context.Background())
			return nil, err
		}
	}
	if err := mountDevice(ctx, dev.path, w.fs, mountpoint, false); err != nil {
		dev.close()
		cancelMaint()
		w.Abort(context.Background())
		return nil, err
	}
	if needsGrow {
		if err := growFilesystem(ctx, dev.path, w.fs, mountpoint); err != nil {
			_ = unmountDir(mountpoint)
			dev.close()
			cancelMaint()
			w.Abort(context.Background())
			return nil, err
		}
		w.AllowPublish()
		if err := w.PublishSize(ctx); err != nil {
			_ = unmountDir(mountpoint)
			dev.close()
			cancelMaint()
			w.Abort(context.Background())
			return nil, fmt.Errorf("publish the resized filesystem: %w", err)
		}
	}
	if _, err := os.Lstat(filepath.Join(mountpoint, "sbin", "init")); err != nil {
		_ = unmountDir(mountpoint)
		dev.close()
		cancelMaint()
		w.Abort(context.Background())
		return nil, fmt.Errorf("the rootfs has no /sbin/init — a box boots its own init as PID 1")
	}
	return &Handle{rootfs: mountpoint, dev: dev, writer: w, cancel: cancelMaint}, nil
}

var _ = errors.New
