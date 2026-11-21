package node

import (
	"os"
	"path/filepath"
	"strings"
)

// SharedDir says whether a directory is on a shared filesystem —
// JuiceFS — where another machine sees the same files.
//
// A fleet's boxes live in the machine's fleet directory: the rootfs
// template, and one directory per box with the box's own files in it.
// If two machines of one fleet keep their directories on their own
// disks, a box that moves from one machine to the other comes back
// without its files — the new machine copies the template again, and
// whatever the box had is gone.
//
// If the directories are on JuiceFS, the files are the same wherever
// the box goes: the box moves and keeps what it had. That is what
// makes a fleet of more than one machine possible at all, and it is
// why the platform asks every machine where its directory is.
//
// The answer comes from the kernel: /proc/self/mountinfo says what
// filesystem a path is on. A machine that cannot answer — not Linux,
// or a directory that is not there yet — is taken to be on its own
// disk, which is the safe answer: it keeps the fleet to one machine.
func SharedDir(path string) bool {
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	return dirIsShared(path, raw)
}

// dirIsShared says whether the path is on a JuiceFS mount, according to
// the mount table.
//
// The mount table is the one the kernel wrote: every mount, with the
// filesystem it is. The mount whose point is the longest prefix of the
// path is the one the path is on — a directory on a mounted disk is on
// that disk, whatever else is mounted further down.
func dirIsShared(path string, mountinfo []byte) bool {
	// The path is tried in the two ways it can be written: the one
	// the kernel knows — the links followed — and the one that was
	// written, the links as they are. The mount table names places
	// the kernel's way, and an operator writes the path they know.
	for _, target := range candidatePaths(path) {
		if target == "" {
			continue
		}
		if shared, found := sharedAt(target, mountinfo); found {
			return shared
		}
	}
	return false
}

// sharedAt says what filesystem the path is on, and whether the mount
// table has an answer at all.
func sharedAt(target string, mountinfo []byte) (shared bool, found bool) {
	point := ""
	for _, line := range strings.Split(string(mountinfo), "\n") {
		mount, fstype, ok := parseMountLine(line)
		if !ok {
			continue
		}
		if !underMount(target, mount) {
			continue
		}
		// The longest mount point wins: it is the one that decides
		// what the path is on.
		if len(mount) < len(point) {
			continue
		}
		point = mount
		shared = isJuiceFS(fstype)
	}
	return shared, point != ""
}

// candidatePaths are the ways a path can be written.
func candidatePaths(path string) []string {
	cleaned := absolute(path)
	resolved := resolve(path)
	if resolved == cleaned {
		return []string{cleaned}
	}
	return []string{resolved, cleaned}
}

// parseMountLine reads one line of the mount table.
//
// The line has two parts, separated by " - ": the mount itself, and the
// filesystem behind it. The mount point is the fifth field of the first
// part; the filesystem's type is the first field of the second.
func parseMountLine(line string) (mount, fstype string, ok bool) {
	parts := strings.SplitN(line, " - ", 2)
	if len(parts) != 2 {
		return "", "", false
	}

	left := strings.Fields(parts[0])
	right := strings.Fields(parts[1])
	if len(left) < 5 || len(right) < 1 {
		return "", "", false
	}
	return unescapeMount(left[4]), right[0], true
}

// underMount says whether a path is on a mount.
//
// The root is under every mount: everything is on the root filesystem.
func underMount(path, mount string) bool {
	if mount == "/" {
		return true
	}
	if path == mount {
		return true
	}
	return strings.HasPrefix(path, mount+"/")
}

// isJuiceFS says whether a filesystem type is JuiceFS.
//
// The kernel knows it as a FUSE filesystem: the type is fuse.juicefs,
// or juicefs on the kernels that name it directly.
func isJuiceFS(fstype string) bool {
	return strings.Contains(strings.ToLower(fstype), "juicefs")
}

// unescapeMount undoes the escaping the kernel does in the mount table.
//
// A space in a mount point is written as \040, a tab as \011, a newline
// as \012 and a backslash as \134. A path with a space in it is a path
// like any other, and it has to be compared as one.
func unescapeMount(s string) string {
	replacer := strings.NewReplacer(
		`\040`, " ",
		`\011`, "\t",
		`\012`, "\n",
		`\134`, `\`,
	)
	return replacer.Replace(s)
}

// resolve makes a path the way the kernel sees it: absolute, and with
// the links in it followed.
//
// The mount table names the places as the kernel knows them, and a path
// that goes through a link is not one of them: on many systems /mnt is
// a link to /var/mnt, and a JuiceFS mount under /mnt/jfs is really
// under /var/mnt/jfs.
//
// A path that is not there yet — a fleet directory that has not been
// made — is resolved as far as it goes: the links above it are
// followed, and the last piece is kept as it is.
func resolve(path string) string {
	cleaned := absolute(path)
	if cleaned == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return resolved
	}

	dir, base := filepath.Split(cleaned)
	dir = filepath.Clean(dir)
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return cleaned
	}
	return filepath.Join(resolved, base)
}

// absolute makes a path absolute, so it can be compared with the mount
// points.
//
// A relative path is relative to the working directory, and the mount
// table is in absolute terms. A path that cannot be made absolute is
// not on any mount the kernel knows about.
func absolute(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	if !filepath.IsAbs(trimmed) {
		abs, err := filepath.Abs(trimmed)
		if err != nil {
			return ""
		}
		trimmed = abs
	}
	return filepath.Clean(trimmed)
}
