//go:build linux

package blockwriter

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// How long a mount daemon gets to finish on its own after SIGTERM before it
// is killed. Its own cleanup budget is two minutes; thirty seconds is long
// enough for a final checkpoint that is already under way, and short enough
// that a wedged daemon does not hold the machine.
const (
	forceTermGrace    = 30 * time.Second
	forceKillGrace    = 5 * time.Second
	forceDeviceWait   = 2 * time.Second
	forcePoll         = 100 * time.Millisecond
	forceSocketWait   = 500 * time.Millisecond
	forceUnmountTries = 3
)

// UmountForce unmounts a block, and when the normal unmount cannot do it,
// does that same work by hand until the block can be mounted again.
//
// The normal path runs first and unchanged: when it works, --force does
// exactly what a plain umount does and says nothing extra. Only when it
// fails does the escalation run, and it does what the daemon would have
// done — stop, unmount the mountpoint, detach the NBD device, take away the
// files the mount left behind and give the block back to the platform — and
// nothing more. What a plain umount leaves, a forced one leaves too: the
// directories the mount created, the daemon's log, the shared block cache.
// It never unmounts or detaches anything that is not this mount's.
//
// Unpublished writes may be lost: the escalation stops at nothing to get the
// machine clean. A cancelled context is not a failure to escalate on — the
// person asked to stop, and the next run picks the mess up.
func UmountForce(ctx context.Context, mountpoint string) (*ForceReport, error) {
	if err := CheckHost(); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(strings.TrimSpace(mountpoint))
	if err != nil {
		return nil, err
	}
	rep := &ForceReport{Mountpoint: abs}
	if abs == "/" {
		return rep, fmt.Errorf("refusing to force-unmount /")
	}

	// The normal path, unchanged.
	if err := Umount(ctx, abs); err == nil {
		return rep, nil
	} else if ctx.Err() != nil {
		return rep, err
	} else {
		rep.Escalated = true
		rep.NormalError = err.Error()
	}

	// What is here: the state file the daemon wrote, the daemon itself, and
	// the kernel's mount table.
	st, err := readMountState(statePathFor(abs))
	if err != nil {
		st = nil
	}
	daemon := findMountDaemon(abs)
	if st != nil {
		rep.BlockID, rep.BlockName = st.BlockID, st.BlockName
		rep.Writer, rep.ReaderID, rep.ReadOnly = st.Writer, st.ReaderID, st.ReadOnly
	}
	if daemon != nil {
		if rep.BlockID == "" {
			rep.BlockID = daemon.blockID
		}
		if daemon.readOnly {
			rep.ReadOnly = true
		}
	}
	pid := 0
	if daemon != nil {
		pid = daemon.pid
	} else if st != nil {
		pid = st.PID
	}

	entries := mountsUnder(readMounts(), abs)
	// Ours says whether anything here is this mount's: a state file, a
	// daemon, or a mount from an NBD device. Without it there is nothing of
	// tnt's to clean up or to give back to the platform.
	for _, e := range entries {
		if mountIsOurs(e, st) {
			rep.Ours = true
			break
		}
	}
	rep.Ours = rep.Ours || st != nil || daemon != nil
	if st == nil && daemon == nil && len(entries) == 0 {
		// Nothing of tnt's is here and nothing is mounted at all: the
		// machine is already the way it was before any mount.
		rep.Nothing = true
		rep.Must("daemon", true, "no mount daemon is running")
		rep.Must("mount", true, "nothing is mounted at "+abs)
		rep.Must("nbd", true, "no nbd device is attached")
		tidyAfterMount(rep, abs, st, nil)
		return rep, forceErr(rep)
	}

	// 1. The daemon. SIGTERM first: it runs the same cleanup a plain umount
	// asks for, so a final checkpoint that is still going gets to finish.
	daemonNote := "no mount daemon was running"
	if pid > 0 && !processExists(pid) {
		daemonNote = fmt.Sprintf("pid %d is gone", pid)
	} else if pid > 0 && !daemonIsOurs(pid, abs) {
		daemonNote = fmt.Sprintf("pid %d is not this mountpoint's daemon; left alone", pid)
	} else if pid > 0 {
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			daemonNote = fmt.Sprintf("cannot signal pid %d: %v", pid, err)
		} else if waitDaemonGone(ctx, pid, abs, forceTermGrace) {
			daemonNote = fmt.Sprintf("stopped pid %d with SIGTERM", pid)
		} else if ctx.Err() != nil {
			return rep, ctx.Err()
		} else if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			daemonNote = fmt.Sprintf("cannot kill pid %d: %v", pid, err)
		} else if waitDaemonGone(ctx, pid, abs, forceKillGrace) {
			daemonNote = fmt.Sprintf("killed pid %d with SIGKILL after %s", pid, forceTermGrace)
		} else if ctx.Err() != nil {
			return rep, ctx.Err()
		} else {
			daemonNote = fmt.Sprintf("pid %d is still running", pid)
		}
	}
	if left := findMountDaemon(abs); left != nil {
		rep.Must("daemon", false, fmt.Sprintf("pid %d is still this mountpoint's daemon", left.pid))
	} else if socketLive(socketPathFor(abs)) {
		rep.Must("daemon", false, "something is still listening on the mount socket")
	} else {
		rep.Must("daemon", true, daemonNote)
	}

	// 2. The mount table. This is the one thing the daemon does — unmount
	// the mountpoint, lazily when it is busy — and nothing else: no child
	// mount is taken away on its own, and a mount that is not this mount's
	// is left alone.
	top, hasTop := mountAt(entries, abs)
	switch {
	case hasTop && !mountIsOurs(top, st):
		rep.Must("mount", false, fmt.Sprintf("%s is mounted by something that is not tnt; left alone", abs))
	case hasTop:
		var lastErr error
		for try := 0; try < forceUnmountTries; try++ {
			if _, still := mountAt(readMounts(), abs); !still {
				break
			}
			if err := unmountDir(abs); err != nil {
				lastErr = err
			}
		}
		if _, still := mountAt(readMounts(), abs); still {
			detail := fmt.Sprintf("%s is still mounted", abs)
			if lastErr != nil {
				detail += ": " + lastErr.Error()
			}
			rep.Must("mount", false, detail)
		} else {
			rep.Must("mount", true, "unmounted "+abs)
		}
	default:
		rep.Must("mount", true, "nothing was mounted at "+abs)
	}
	// What is left under the mountpoint is not something a plain umount
	// would take away either: say so, and leave it.
	for _, e := range mountsUnder(readMounts(), abs) {
		if e.mountpoint == abs {
			continue
		}
		if mountIsOurs(e, st) {
			rep.Must("mount", false, fmt.Sprintf("%s is still mounted", e.mountpoint))
			continue
		}
		rep.Nice("mount", false, fmt.Sprintf("%s is mounted by something that is not tnt; left alone", e.mountpoint))
	}

	// 3. The NBD devices this mount used. A device that is still mounted
	// somewhere, or held by a process that is not this mount's, is left
	// alone: it is not this mount's to take away.
	devices := mountDevices(st, daemon, entries)
	if len(devices) == 0 {
		rep.Must("nbd", true, "no nbd device is attached")
	}
	for _, dev := range devices {
		if at, busy := mountedAt(readMounts(), dev); busy {
			rep.Must("nbd", false, fmt.Sprintf("%s is still mounted at %s; left alone", dev, at))
			continue
		}
		holder := nbdPid(dev)
		switch {
		case holder == 0:
			rep.Must("nbd", true, dev+" is free")
		case processExists(holder) && (pid == 0 || holder != pid):
			rep.Must("nbd", false, fmt.Sprintf("%s is held by pid %d, which is not this mountpoint's daemon; left alone", dev, holder))
		default:
			if err := detachNBDDevice(dev); err != nil {
				rep.Must("nbd", false, fmt.Sprintf("%s: %v", dev, err))
				continue
			}
			if waitDeviceFree(dev, forceDeviceWait) {
				rep.Must("nbd", true, "detached "+dev)
			} else {
				rep.Must("nbd", false, dev+" is still attached")
			}
		}
	}

	// 4. What the mount left behind on disk: the control socket, the state
	// file and the writer's local write layers — the same files a plain
	// umount takes away. The directories the mount created, the daemon's log
	// and the shared block cache are not here: a plain umount leaves them.
	tidyAfterMount(rep, abs, st, daemonLayers(st, daemon))
	return rep, forceErr(rep)
}

// forceErr is the error of a report that did not get the machine clean.
func forceErr(rep *ForceReport) error {
	if rep.Clean() {
		return nil
	}
	return fmt.Errorf("%s is not ready to be mounted again: %s", rep.Mountpoint, strings.Join(rep.Left, "; "))
}

// mountAt is the mount at a path, if there is one.
func mountAt(entries []mountEntry, target string) (mountEntry, bool) {
	for _, e := range entries {
		if e.mountpoint == target {
			return e, true
		}
	}
	return mountEntry{}, false
}

// mountIsOurs says whether a mount is this mount's: it comes from an NBD
// device, or it is the device the state file says this mount attached.
// Anything else is somebody's and is left alone.
func mountIsOurs(e mountEntry, st *mountState) bool {
	if strings.HasPrefix(e.source, "/dev/nbd") {
		return true
	}
	return st != nil && st.Device != "" && e.source == st.Device
}

// mountDevices lists the NBD devices a mount used, in a stable order.
func mountDevices(st *mountState, daemon *daemonInfo, entries []mountEntry) []string {
	seen := map[string]bool{}
	var out []string
	add := func(path string) {
		if path == "" || !strings.HasPrefix(path, "/dev/nbd") || seen[path] {
			return
		}
		seen[path] = true
		out = append(out, path)
	}
	if st != nil {
		add(st.Device)
	}
	if daemon != nil {
		for _, d := range daemon.devices {
			add(d)
		}
	}
	for _, e := range entries {
		if mountIsOurs(e, st) {
			add(e.source)
		}
	}
	return out
}

func daemonLayers(st *mountState, daemon *daemonInfo) []string {
	var out []string
	if st != nil {
		out = append(out, st.Layers...)
	}
	if daemon != nil {
		out = append(out, daemon.layers...)
	}
	return out
}

// tidyAfterMount takes away the files a mount left behind: the control
// socket, the state file and the writer's local write layers — what a plain
// umount takes away too. It never sweeps a directory by pattern: every path
// here is one the state file or the daemon's open files named.
func tidyAfterMount(rep *ForceReport, abs string, st *mountState, layers []string) {
	sock := socketPathFor(abs)
	switch err := os.Remove(sock); {
	case err == nil:
		rep.Nice("socket", true, "removed "+sock)
	case os.IsNotExist(err):
		rep.Nice("socket", true, "already gone")
	default:
		rep.Nice("socket", false, err.Error())
	}

	statePath := statePathFor(abs)
	switch err := os.Remove(statePath); {
	case err == nil:
		rep.Nice("state file", true, "removed "+statePath)
	case os.IsNotExist(err):
		rep.Nice("state file", true, "already gone")
	default:
		rep.Nice("state file", false, err.Error())
	}

	removed, failed := 0, 0
	var lastErr error
	seen := map[string]bool{}
	for _, path := range layers {
		if seen[path] || !isLayerTempFile(path) {
			continue
		}
		seen[path] = true
		switch err := os.Remove(path); {
		case err == nil, os.IsNotExist(err):
			removed++
		default:
			failed++
			lastErr = err
		}
	}
	switch {
	case removed == 0 && failed == 0:
		// Nothing to say: no write layer was left behind.
	case failed == 0:
		rep.Nice("write layers", true, fmt.Sprintf("removed %d local write layer(s)", removed))
	default:
		rep.Nice("write layers", false, fmt.Sprintf("kept %d local write layer(s): %v", failed, lastErr))
	}

	// Every layer a local mount makes lives in a directory the mount owns,
	// including layers rotated after the state file was written. Removing it
	// covers what a plain umount's cleanup would have taken away.
	if st != nil && st.LayerDir != "" {
		if !isLayerDir(st.LayerDir) {
			rep.Nice("write layer dir", false, fmt.Sprintf("kept %s: not a write layer directory", st.LayerDir))
		} else if err := os.RemoveAll(st.LayerDir); err != nil {
			rep.Nice("write layer dir", false, fmt.Sprintf("kept %s: %v", st.LayerDir, err))
		} else {
			rep.Nice("write layer dir", true, "removed "+st.LayerDir)
		}
	}
}

// daemonInfo is the mount daemon of one mountpoint, as /proc describes it.
type daemonInfo struct {
	pid      int
	blockID  string
	readOnly bool
	layers   []string
	devices  []string
}

// findMountDaemon looks for the mount daemon of a mountpoint. The daemon
// carries its mountpoint, block and mode in its environment, so /proc says
// who it is without trusting a pid file.
func findMountDaemon(abs string) *daemonInfo {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		env, err := readProcEnviron(pid)
		if err != nil {
			continue
		}
		if env[DaemonChildEnv] != "1" || env[DaemonMountEnv] != abs {
			continue
		}
		info := &daemonInfo{
			pid:      pid,
			blockID:  env[DaemonBlockEnv],
			readOnly: env[DaemonReadOnlyEnv] == "1",
		}
		info.layers, info.devices = daemonOpenFiles(pid)
		return info
	}
	return nil
}

// daemonIsOurs says whether a pid is still the mount daemon of a mountpoint.
// It is checked before every signal: a pid may have been reused by something
// that has nothing to do with this mount.
func daemonIsOurs(pid int, abs string) bool {
	env, err := readProcEnviron(pid)
	if err != nil {
		return false
	}
	return env[DaemonChildEnv] == "1" && env[DaemonMountEnv] == abs
}

func readProcEnviron(pid int) (map[string]string, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, kv := range strings.Split(string(raw), "\x00") {
		if i := strings.IndexByte(kv, '='); i > 0 {
			out[kv[:i]] = kv[i+1:]
		}
	}
	return out, nil
}

// daemonOpenFiles lists the local write layers and NBD devices a daemon has
// open, so that a forced unmount can take away exactly what this mount made.
func daemonOpenFiles(pid int) (layers, devices []string) {
	dir := fmt.Sprintf("/proc/%d/fd", pid)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil
	}
	for _, e := range entries {
		target, err := os.Readlink(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		target = strings.TrimSuffix(target, " (deleted)")
		switch {
		case isLayerTempFile(target):
			layers = append(layers, target)
		case strings.HasPrefix(target, "/dev/nbd"):
			devices = append(devices, target)
		}
	}
	return layers, devices
}

func processExists(pid int) bool {
	if pid <= 0 {
		return false
	}
	_, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
	return err == nil
}

// waitDaemonGone waits for a daemon to stop being this mountpoint's daemon.
func waitDaemonGone(ctx context.Context, pid int, abs string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if !daemonIsOurs(pid, abs) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(forcePoll):
		}
	}
}

func readMounts() []mountEntry {
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil
	}
	return parseMountInfo(raw)
}

// mountedAt says where a device is still mounted, if it is.
func mountedAt(entries []mountEntry, source string) (string, bool) {
	for _, e := range entries {
		if e.source == source {
			return e.mountpoint, true
		}
	}
	return "", false
}

// socketLive says whether something is listening on the mount's control
// socket. A socket file nobody listens on is stale and does not keep the
// block from being mounted again.
func socketLive(path string) bool {
	conn, err := net.DialTimeout("unix", path, forceSocketWait)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// nbdPid is the pid the kernel says holds an NBD device, 0 when it is free.
func nbdPid(path string) int {
	raw, err := os.ReadFile(filepath.Join("/sys/block", filepath.Base(path), "pid"))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return 0
	}
	return pid
}

// detachNBDDevice takes the kernel side of an NBD device down. The daemon
// that served it is already gone, so this is the same teardown it would have
// done, done from outside.
func detachNBDDevice(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	_ = ioctl(f.Fd(), nbdDisconnect, 0)
	_ = ioctl(f.Fd(), nbdClearQueue, 0)
	_ = ioctl(f.Fd(), nbdClearSock, 0)
	return nil
}

func waitDeviceFree(path string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if nbdPid(path) == 0 {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(forcePoll)
	}
}
