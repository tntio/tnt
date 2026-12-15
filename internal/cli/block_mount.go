package cli

import (
	"context"
	"fmt"
	"strings"

	"gitea.com/tnthub/tnt/internal/blockwriter"
)

// blockMount mounts a block on this Linux machine.
//
// The command starts a detached mount daemon, waits until the disk is
// formatted and mounted, prints where it was mounted, and returns. The
// daemon keeps serving the kernel NBD device and publishing checkpoints
// until `tnt block umount` stops it.
func blockMount(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block mount", g) {
		return ExitUsage
	}
	if len(args) != 2 {
		fmt.Fprintln(env.Stderr, "tnt block mount: usage: tnt block mount <block> <mountpoint>")
		return ExitUsage
	}
	if err := blockwriter.CheckHost(); err != nil {
		fmt.Fprintf(env.Stderr, "tnt block mount: %v\n", err)
		return ExitError
	}
	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt block mount: %v\n", err)
		return ExitError
	}
	defer conn.close()
	block, err := resolveBlock(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt block mount", err)
		return ExitError
	}
	if err := startBlockMountDaemon(ctx, conn, block, args[1], g.readOnly, env); err != nil {
		reportAPIError(env, "tnt block mount", err)
		return ExitError
	}
	return ExitOK
}

// blockUmount asks the background mount daemon of a mountpoint to
// unmount the block, publish its final checkpoint and release the writer.
func blockUmount(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block umount", g) {
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt block umount: expected exactly one mountpoint")
		return ExitUsage
	}
	if err := blockwriter.CheckHost(); err != nil {
		fmt.Fprintf(env.Stderr, "tnt block umount: %v\n", err)
		return ExitError
	}
	if err := blockwriter.Umount(ctx, strings.TrimSpace(args[0])); err != nil {
		fmt.Fprintf(env.Stderr, "tnt block umount: %v\n", err)
		return ExitError
	}
	if g.output == "json" {
		return reportJSON(env, map[string]any{"unmounted": args[0]})
	}
	fmt.Fprintln(env.Stdout, "Unmounted")
	return ExitOK
}
