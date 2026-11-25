package sandbox

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// checkInit refuses a rootfs that has no init.
//
// The box's first process is the rootfs's own /sbin/init. A rootfs
// without one is not a box: there is nothing to boot, and a container
// whose PID 1 is a sleep is a process pretending to be a machine.
//
// The check uses Lstat, not Stat: an init is usually a symlink into the
// guest (/sbin/init -> /bin/busybox), and Stat would resolve it against
// this machine's root.
func checkInit(rootfs string) error {
	if _, err := os.Lstat(filepath.Join(rootfs, initBinary)); err != nil {
		return fmt.Errorf("the rootfs %s has no %s — a box boots its own init as PID 1", rootfs, initBinary)
	}
	return nil
}

// systemdPoweroff is how a systemd box is told to power off.
//
// SIGTERM is not that: systemd treats it as "reexec myself" — it is what
// `systemctl daemon-reexec` does — so the box never powers off, and the
// machine kills it once the grace runs out. SIGRTMIN+4 is systemd's own
// poweroff.
const systemdPoweroff = "SIGRTMIN+4"

// StopSignal says how the box's init is asked to stop.
//
// The signal goes to the box's own first process, so it has to be one
// that init understands. systemd powers off on SIGRTMIN+4; the inits tnt
// has otherwise seen — OpenRC, busybox — shut down on SIGTERM.
func StopSignal(rootfs string) string {
	if initIsSystemd(rootfs) {
		return systemdPoweroff
	}
	return "SIGTERM"
}

// initIsSystemd says whether the rootfs boots systemd.
//
// What matters is what the box's /sbin/init is, not what this machine
// runs: the link is resolved inside the rootfs, the way checkInit and
// rootfsArch look at it.
func initIsSystemd(rootfs string) bool {
	init, err := resolveInRootfs(rootfs, initBinary)
	if err != nil {
		// A rootfs whose init does not resolve is one a box cannot
		// boot; there is nothing to be clever about.
		return false
	}
	return filepath.Base(init) == "systemd"
}

// checkArch refuses a rootfs built for another machine.
//
// A rootfs made for another architecture runs under emulation: it works,
// and it is slow enough to be useless. The machine says so here rather
// than let it be discovered through a tunnel that takes seconds to open.
func checkArch(rootfs string) error {
	arch, err := rootfsArch(rootfs)
	if err != nil {
		// A rootfs whose init cannot be read is caught by the init
		// check; there is nothing to say about its architecture.
		return nil
	}
	if arch == "" {
		return nil
	}
	if arch != hostArch() {
		return fmt.Errorf("the rootfs %s is built for %s, and this machine is %s — make a rootfs for this architecture", rootfs, arch, hostArch())
	}
	return nil
}

// rootfsArch returns the architecture the rootfs's init is built for.
//
// It reads the ELF header of the init binary, following the symlink
// inside the rootfs: /sbin/init -> /bin/busybox is a path in the guest,
// not on this machine.
//
// An empty string means the init is not an ELF binary — a script, most
// likely — and there is nothing to check.
func rootfsArch(rootfs string) (string, error) {
	path, err := resolveInRootfs(rootfs, initBinary)
	if err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()

	header := make([]byte, 20)
	n, err := file.Read(header)
	if err != nil && n < len(header) {
		// Too short to be an ELF binary: a script, most likely, and
		// there is no architecture to report.
		return "", nil
	}
	if !bytes.Equal(header[:4], []byte{0x7f, 'E', 'L', 'F'}) {
		return "", nil
	}

	switch binary.LittleEndian.Uint16(header[18:20]) {
	case 0x3e:
		return "amd64", nil
	case 0xb7:
		return "arm64", nil
	case 0x03:
		return "386", nil
	case 0x28:
		return "arm", nil
	}
	return "", nil
}

// resolveInRootfs follows a path inside a rootfs and returns the file it
// names.
//
// A symlink in a rootfs points at a path in the guest, so the walk stays
// inside the rootfs: /sbin/init -> /bin/busybox is /bin/busybox of the
// rootfs, not of this machine.
func resolveInRootfs(rootfs, path string) (string, error) {
	current := path
	for i := 0; i < 16; i++ {
		full := filepath.Join(rootfs, current)
		info, err := os.Lstat(full)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return full, nil
		}
		target, err := os.Readlink(full)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(current), target)
		}
		current = filepath.Clean(target)
	}
	return "", fmt.Errorf("the symlinks in %s do not end anywhere", path)
}

// materialize gives the box its own copy of the template rootfs.
//
// The copy is made once: a box's files are its own, and a template that
// changes afterwards does not reach into a box that is already running.
// The copy is staged and published with a rename, so an interrupted copy
// never leaves half a rootfs behind.
//
// The copy is labeled for the container runtime afterwards. A file the
// machine wrote carries the label of the machine's filesystem, and the
// runtime cannot use that: SELinux denies the box's own first process,
// and the error it gives says nothing about labels at all.
func materialize(template, dest string, logf func(string, ...any)) error {
	if _, err := os.Stat(dest); err == nil {
		return nil
	}

	staging := dest + ".tmp"
	if err := os.RemoveAll(staging); err != nil {
		return fmt.Errorf("clean the staging directory: %w", err)
	}
	if err := copyTree(template, staging); err != nil {
		os.RemoveAll(staging)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		os.RemoveAll(staging)
		return err
	}
	if err := os.Rename(staging, dest); err != nil {
		os.RemoveAll(staging)
		return fmt.Errorf("publish the rootfs: %w", err)
	}
	if err := labelForRuntime(dest, logf); err != nil {
		// The files are no good to the runtime as they are, so
		// they go away: the next attempt copies them again and
		// tries the labels once more.
		os.RemoveAll(dest)
		return err
	}
	return nil
}

// runtimeLabel is the SELinux type the container runtime wants on a
// box's files.
const runtimeLabel = "container_file_t"

// labelForRuntime labels a box's files for the container runtime.
//
// A rootfs that an operator untarred carries the labels of the machine
// it was untarred on — var_lib_t and the like. The runtime cannot use
// those: with SELinux enforcing, the container's own init is denied, and
// all the operator is told is "Permission denied".
//
// Nothing is done on a machine without SELinux: the files are already as
// the runtime wants them there.
//
// A filesystem that cannot hold labels is not a failure. JuiceFS — the
// shared filesystem a fleet of machines keeps its boxes in — has no
// place to put them, and the machine says so instead of refusing to
// make the box.
func labelForRuntime(dir string, logf func(string, ...any)) error {
	if !selinuxOn() {
		return nil
	}

	out, err := exec.Command("chcon", "-R", "-t", runtimeLabel, dir).CombinedOutput()
	if err == nil {
		return nil
	}
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Errorf("this machine has SELinux, but there is no chcon to label the box's files with — install policycoreutils, or label the fleet directory yourself: chcon -Rt %s %s", runtimeLabel, dir)
	}
	if labelsUnsupported(string(out)) {
		if logf != nil {
			logf("the filesystem of %s cannot hold SELinux labels — the box's files are left as they are", dir)
		}
		return nil
	}
	return fmt.Errorf("label the box's files for the container runtime: %w: %s", err, strings.TrimSpace(string(out)))
}

// labelsUnsupported says whether the failure is "this filesystem cannot
// hold labels".
func labelsUnsupported(out string) bool {
	lower := strings.ToLower(out)
	return strings.Contains(lower, "operation not supported") ||
		strings.Contains(lower, "function not implemented")
}

// selinuxOn says whether this machine has SELinux.
//
// The kernel's SELinux filesystem is what is asked about, not the
// distribution: a machine may have the tools and no policy.
func selinuxOn() bool {
	_, err := os.Stat("/sys/fs/selinux")
	return err == nil
}

// copyTree copies a rootfs.
//
// The symlinks and the modes are the rootfs's own: an init is a symlink
// into the guest, and the box's init has to be the same symlink pointing
// at the same busybox. Nothing is rewritten.
//
// What the machine cannot copy is skipped: a socket, a device or a pipe
// in the template is left out, because a container brings its own.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)

		info, err := entry.Info()
		if err != nil {
			return err
		}

		switch {
		case entry.IsDir():
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				return err
			}
			return os.Symlink(link, target)
		case info.Mode().IsRegular():
			return copyFile(path, target, info.Mode().Perm())
		default:
			return nil
		}
	})
}

// copyFile copies one file and keeps its mode.
//
// The mode is set again after the copy: a file written under a umask
// would come out without the execute bits, and a rootfs whose busybox
// lost them is a rootfs that cannot boot.
func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, mode)
}
