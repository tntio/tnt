//go:build linux

package cli

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockwriter"
	"gitea.com/tnthub/tnt/internal/sign"
)

const (
	blockDaemonChildEnv    = "TNT_BLOCK_DAEMON_CHILD"
	blockDaemonBlockEnv    = "TNT_BLOCK_DAEMON_BLOCK"
	blockDaemonMountEnv    = "TNT_BLOCK_DAEMON_MOUNT"
	blockDaemonReadOnlyEnv = "TNT_BLOCK_DAEMON_READ_ONLY"
	blockDaemonReadyFD     = 3
	blockDaemonReadyLine   = "\t"
)

// The mount daemon is the same executable started again with a marker in
// the environment. It runs before the CLI's main, because the Go test
// binary and the release binary both import this package and the child
// must not fall through to the test runner or the command dispatcher.
func init() {
	if os.Getenv(blockDaemonChildEnv) != "1" {
		return
	}
	os.Exit(runBlockMountDaemon())
}

// startBlockMountDaemon starts the detached mount daemon and waits for it
// to finish mounting (or report why it could not). Once it is mounted the
// daemon stays in the background, like juicefs mount.
func startBlockMountDaemon(ctx context.Context, conn *platformConn, block api.Block, mountpoint string, readOnly bool, env *Env) error {
	abs, err := filepath.Abs(mountpoint)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find the tnt executable: %w", err)
	}

	logPath := blockwriter.MountLogPath(abs)
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return fmt.Errorf("make the mount log directory: %w", err)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("open the mount log: %w", err)
	}
	defer logFile.Close()

	readyR, readyW, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("make the daemon readiness pipe: %w", err)
	}
	defer readyR.Close()

	seed := base64.RawURLEncoding.EncodeToString(conn.credential.Key.Seed())
	overrides := map[string]string{
		blockDaemonChildEnv: "1",
		blockDaemonBlockEnv: block.ID,
		blockDaemonMountEnv: abs,
		"TNT_BASE_URL":      conn.client.Endpoint,
		"TNT_PROJECT_ID":    conn.credential.ID,
		"TNT_PROJECT_KEY":   seed,
	}
	if readOnly {
		overrides[blockDaemonReadOnlyEnv] = "1"
	}
	childEnv := envWith(os.Environ(), overrides)

	cmd := exec.Command(exe)
	// Keep the original command line in argv so ps shows
	// "tnt block mount <block> <mountpoint>" instead of a bare binary
	// name. The child is still recognized by the environment marker and
	// runs the daemon before main.
	cmd.Args = []string{exe, "block", "mount", block.Name, abs}
	if readOnly {
		cmd.Args = append(cmd.Args, "--read-only")
	}
	cmd.Env = childEnv
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.ExtraFiles = []*os.File{readyW}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		readyW.Close()
		return fmt.Errorf("start the block mount daemon: %w", err)
	}
	readyW.Close()

	type readyResult struct {
		line string
		err  error
	}
	ready := make(chan readyResult, 1)
	go func() {
		line, err := bufio.NewReader(readyR).ReadString('\n')
		ready <- readyResult{line: line, err: err}
	}()

	select {
	case <-ctx.Done():
		_ = cmd.Process.Signal(syscall.SIGTERM)
		go func() { _ = cmd.Wait() }()
		return ctx.Err()
	case res := <-ready:
		if res.err != nil {
			_ = cmd.Wait()
			return fmt.Errorf("the block mount daemon exited before the mount was ready (log: %s)", logPath)
		}
		line := strings.TrimRight(res.line, "\r\n")
		switch {
		case strings.HasPrefix(line, "ok"+blockDaemonReadyLine):
			go func() { _ = cmd.Wait() }()
			fmt.Fprintln(env.Stdout, strings.TrimPrefix(line, "ok"+blockDaemonReadyLine))
			return nil
		case strings.HasPrefix(line, "err"+blockDaemonReadyLine):
			_ = cmd.Wait()
			return fmt.Errorf("%s", strings.TrimPrefix(line, "err"+blockDaemonReadyLine))
		default:
			_ = cmd.Wait()
			return fmt.Errorf("the block mount daemon sent an unexpected reply: %q", line)
		}
	}
}

func envWith(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if _, replaced := overrides[key]; replaced {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

type daemonReadyWriter struct {
	mu   sync.Mutex
	f    *os.File
	sent bool
}

func (w *daemonReadyWriter) Write(p []byte) (int, error) {
	line := strings.TrimSpace(string(p))
	w.mu.Lock()
	if !w.sent {
		w.sent = true
		_, _ = fmt.Fprintf(w.f, "ok%s%s\n", blockDaemonReadyLine, line)
		_ = w.f.Close()
	}
	w.mu.Unlock()
	return os.Stdout.Write(p)
}

func (w *daemonReadyWriter) fail(err error) {
	msg := strings.ReplaceAll(err.Error(), "\n", " ")
	w.mu.Lock()
	if !w.sent {
		w.sent = true
		_, _ = fmt.Fprintf(w.f, "err%s%s\n", blockDaemonReadyLine, msg)
		_ = w.f.Close()
	}
	w.mu.Unlock()
}

func runBlockMountDaemon() int {
	ready := os.NewFile(blockDaemonReadyFD, "tnt-block-ready")
	if ready == nil {
		return 1
	}
	out := &daemonReadyWriter{f: ready}
	if err := runBlockMountDaemonErr(out); err != nil {
		out.fail(err)
		fmt.Fprintln(os.Stderr, "tnt block mount:", err)
		return 1
	}
	return 0
}

func runBlockMountDaemonErr(out *daemonReadyWriter) error {
	endpoint := strings.TrimSpace(os.Getenv("TNT_BASE_URL"))
	projectID := strings.TrimSpace(os.Getenv("TNT_PROJECT_ID"))
	keyText := strings.TrimSpace(os.Getenv("TNT_PROJECT_KEY"))
	blockID := strings.TrimSpace(os.Getenv(blockDaemonBlockEnv))
	mountpoint := strings.TrimSpace(os.Getenv(blockDaemonMountEnv))
	if endpoint == "" || keyText == "" || blockID == "" || mountpoint == "" {
		return fmt.Errorf("the block mount daemon is missing its environment")
	}
	seed, err := base64.RawURLEncoding.DecodeString(keyText)
	if err != nil {
		return fmt.Errorf("the block mount daemon key is not base64url: %w", err)
	}
	if len(seed) != 32 {
		return fmt.Errorf("the block mount daemon key is %d bytes, a key is 32", len(seed))
	}
	key := sign.FromSeed(seed)
	if projectID == "" {
		projectID = key.ID()
	}
	client := &api.Client{Endpoint: endpoint, Project: projectID, Key: &key}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	block, err := resolveBlock(ctx, client, blockID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(os.Getenv(blockDaemonReadOnlyEnv)) == "1" {
		return blockwriter.MountReadOnly(ctx, client, block, mountpoint, out)
	}
	return blockwriter.Mount(ctx, client, block, mountpoint, out)
}
