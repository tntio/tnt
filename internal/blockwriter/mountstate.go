package blockwriter

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// The mount registry holds one entry per local mount: the socket the mount
// daemon listens on for `tnt block umount`, the daemon's log, and the state
// file that tells `tnt block umount --force` what the mount left behind on
// this machine.
const mountRegistryDir = "/run/tnt/block-mounts"

// The environment the block mount daemon is recognised by. The CLI sets
// these on the daemon process; `tnt block umount --force` reads them back
// from /proc to find the daemon of one mountpoint.
const (
	DaemonChildEnv    = "TNT_BLOCK_DAEMON_CHILD"
	DaemonBlockEnv    = "TNT_BLOCK_DAEMON_BLOCK"
	DaemonMountEnv    = "TNT_BLOCK_DAEMON_MOUNT"
	DaemonReadOnlyEnv = "TNT_BLOCK_DAEMON_READ_ONLY"
)

// socketPathFor is the daemon's control socket for a mountpoint.
func socketPathFor(mountpoint string) string {
	abs, err := filepath.Abs(mountpoint)
	if err != nil {
		abs = mountpoint
	}
	sum := sha256.Sum256([]byte(abs))
	return filepath.Join(mountRegistryDir, hex.EncodeToString(sum[:12])+".sock")
}

// MountLogPath returns the log file of the background mount daemon for a
// mountpoint.
func MountLogPath(mountpoint string) string {
	return socketPathFor(mountpoint) + ".log"
}

// statePathFor is the state file the mount daemon writes for a mountpoint.
func statePathFor(mountpoint string) string {
	return socketPathFor(mountpoint) + ".json"
}

// mountState is what a mount daemon records about its mount, so that
// `tnt block umount --force` can put the machine back the way it was before
// the mount without guessing.
//
// It is written as soon as the daemon knows the answers and rewritten when
// it learns the NBD device; it is removed when the daemon finishes. A state
// file that is still there means a mount is in progress or was left behind.
//
// It does not record the directories the mount created: an unmount leaves
// them, and a forced unmount does the same.
type mountState struct {
	Mountpoint string   `json:"mountpoint"`
	BlockID    string   `json:"block_id"`
	BlockName  string   `json:"block_name"`
	FS         string   `json:"fs"`
	Size       string   `json:"size"`
	ReadOnly   bool     `json:"read_only"`
	Writer     string   `json:"writer,omitempty"`
	ReaderID   string   `json:"reader_id,omitempty"`
	PID        int      `json:"pid"`
	Device     string   `json:"device,omitempty"`
	LayerDir   string   `json:"layer_dir,omitempty"`
	Layers     []string `json:"layers,omitempty"`
	Socket     string   `json:"socket"`
	Log        string   `json:"log"`
	StartedAt  string   `json:"started_at"`
}

func writeMountState(path string, st mountState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode the mount state: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("write the mount state: %w", err)
	}
	name := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(name)
		return fmt.Errorf("write the mount state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return fmt.Errorf("write the mount state: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return fmt.Errorf("write the mount state: %w", err)
	}
	return nil
}

func readMountState(path string) (*mountState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st mountState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("read the mount state %s: %w", path, err)
	}
	return &st, nil
}

// mountEntry is one line of /proc/self/mountinfo.
type mountEntry struct {
	mountpoint string
	fstype     string
	source     string
}

// parseMountInfo reads the kernel's mount table.
//
// A line is `id parent major:minor root mountpoint options [optional…] -
// fstype source superoptions`, so the mountpoint is the fifth field and the
// filesystem type and source follow the lone `-`.
func parseMountInfo(raw []byte) []mountEntry {
	var out []mountEntry
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		sep := -1
		for i := 5; i < len(fields); i++ {
			if fields[i] == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || sep+2 >= len(fields) {
			continue
		}
		out = append(out, mountEntry{
			mountpoint: unescapeMountField(fields[4]),
			fstype:     fields[sep+1],
			source:     unescapeMountField(fields[sep+2]),
		})
	}
	return out
}

// unescapeMountField decodes the octal escapes the kernel writes for
// characters a mount table field cannot hold, like `\040` for a space.
func unescapeMountField(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// mountsUnder lists the mounts at a path and below it, deepest first, so
// that unmounting them in order never leaves a child behind its parent.
func mountsUnder(entries []mountEntry, target string) []mountEntry {
	var out []mountEntry
	prefix := strings.TrimSuffix(target, "/") + "/"
	for _, e := range entries {
		if e.mountpoint == target || strings.HasPrefix(e.mountpoint, prefix) {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return len(out[i].mountpoint) > len(out[j].mountpoint)
	})
	return out
}

// isLayerTempFile says whether a path is one of the writer's local write
// layers: a `tnt-block-*` file directly in the temporary directory.
//
// `tnt block umount --force` deletes only the paths it was told about, and
// only when they look like this — it never sweeps a directory by pattern.
func isLayerTempFile(path string) bool {
	if path == "" {
		return false
	}
	if !strings.HasPrefix(filepath.Base(path), "tnt-block-") {
		return false
	}
	dir := filepath.Clean(filepath.Dir(path))
	tmp := filepath.Clean(os.TempDir())
	return dir == tmp
}

// isLayerDir says whether a path is a per-mount write layer directory: a
// `tnt-block-*` directory directly in the temporary directory. Every layer
// a local mount makes lives inside it, including ones rotated after the
// mount wrote its state, which is why a forced unmount removes the whole
// directory — and only a directory that looks like this.
func isLayerDir(path string) bool {
	if path == "" {
		return false
	}
	if !strings.HasPrefix(filepath.Base(path), "tnt-block-") {
		return false
	}
	if filepath.Clean(filepath.Dir(path)) != filepath.Clean(os.TempDir()) {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// The tiers of a forced unmount. A must step is one the machine needs before
// the block can be mounted again; a nice step only tidies up after the
// mount and never keeps the mount from being clean.
const (
	ForceTierMust = "must"
	ForceTierNice = "nice"
)

// ForceStep is one thing a forced unmount did, or could not do.
type ForceStep struct {
	Name   string `json:"name"`
	Tier   string `json:"tier"`
	Done   bool   `json:"done"`
	Detail string `json:"detail,omitempty"`
}

// ForceReport is what `tnt block umount --force` found and did.
//
// Escalated is false when the normal unmount did the work: then the report
// is empty and the command behaves exactly like a plain `tnt block umount`.
type ForceReport struct {
	Mountpoint  string      `json:"mountpoint"`
	Escalated   bool        `json:"escalated"`
	Nothing     bool        `json:"nothing,omitempty"`
	Ours        bool        `json:"ours,omitempty"`
	NormalError string      `json:"normal_error,omitempty"`
	BlockID     string      `json:"block_id,omitempty"`
	BlockName   string      `json:"block_name,omitempty"`
	Writer      string      `json:"writer,omitempty"`
	ReaderID    string      `json:"reader_id,omitempty"`
	ReadOnly    bool        `json:"read_only,omitempty"`
	Steps       []ForceStep `json:"steps,omitempty"`
	Left        []string    `json:"left,omitempty"`
}

// Must records a step the machine needs before the block can be mounted
// again. A step that did not get done keeps the mount from being clean.
func (r *ForceReport) Must(name string, done bool, detail string) {
	r.Steps = append(r.Steps, ForceStep{Name: name, Tier: ForceTierMust, Done: done, Detail: detail})
	if !done {
		r.Left = append(r.Left, name+": "+detail)
	}
}

// Nice records a step that only tidies up after the mount. It never keeps
// the mount from being clean.
func (r *ForceReport) Nice(name string, done bool, detail string) {
	r.Steps = append(r.Steps, ForceStep{Name: name, Tier: ForceTierNice, Done: done, Detail: detail})
}

// Clean says whether the machine is ready for the block to be mounted again.
func (r *ForceReport) Clean() bool { return len(r.Left) == 0 }
