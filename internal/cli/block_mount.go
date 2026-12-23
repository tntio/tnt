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
//
// --force runs that same path first and says nothing extra when it works.
// Only when it cannot does the command put the machine back the way it was
// before the mount by hand, and then tells the platform to let go of the
// block as well.
func blockUmount(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block umount", g) {
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt block umount: expected exactly one mountpoint")
		return ExitUsage
	}
	mountpoint := strings.TrimSpace(args[0])
	if !g.force {
		if err := blockwriter.Umount(ctx, mountpoint); err != nil {
			fmt.Fprintf(env.Stderr, "tnt block umount: %v\n", err)
			return ExitError
		}
		if g.output == "json" {
			return reportJSON(env, map[string]any{"unmounted": args[0]})
		}
		fmt.Fprintln(env.Stdout, "Unmounted")
		return ExitOK
	}

	rep, err := blockwriter.UmountForce(ctx, mountpoint)
	if rep == nil || !rep.Escalated {
		// Either the host cannot mount at all, the normal path did the
		// work, or the person cancelled before anything was escalated.
		if err != nil {
			fmt.Fprintf(env.Stderr, "tnt block umount: %v\n", err)
			return ExitError
		}
		if g.output == "json" {
			return reportJSON(env, map[string]any{"unmounted": args[0]})
		}
		fmt.Fprintln(env.Stdout, "Unmounted")
		return ExitOK
	}
	if ctx.Err() == nil {
		// The machine is clean; the block may still be held on the platform.
		releaseMountLease(ctx, g, rep, env)
	}
	if g.output == "json" {
		if err := printJSON(env.Stdout, rep); err != nil {
			fmt.Fprintf(env.Stderr, "tnt block umount: %v\n", err)
			return ExitError
		}
	} else {
		printForceReport(env, rep)
	}
	if ctx.Err() != nil {
		fmt.Fprintf(env.Stderr, "tnt block umount: %v\n", err)
		return ExitError
	}
	if !rep.Clean() {
		fmt.Fprintf(env.Stderr, "tnt block umount: %s is not ready to be mounted again: %s\n",
			rep.Mountpoint, strings.Join(rep.Left, "; "))
		return ExitError
	}
	return ExitOK
}

// releaseMountLease gives the block back to the platform after a forced
// unmount: a writer lease that outlived its daemon keeps the block attached,
// and an attached block cannot be mounted again.
//
// It only ever touches what this mount left: the writer the state file
// recorded, and the reader pin it recorded. A lease it cannot attribute to
// this mount is left exactly as it is — a plain umount does not touch
// anybody else's lease either.
func releaseMountLease(ctx context.Context, g *globals, rep *blockwriter.ForceReport, env *Env) {
	if rep.Nothing || !rep.Ours {
		// Nothing of tnt's was mounted here, so there is no lease of this
		// mount's to give back.
		return
	}
	if rep.BlockID == "" {
		rep.Must("writer lease", false,
			"the mount did not say which block it held; run tnt block recover <block> --force")
		return
	}
	conn, err := g.connect(ctx, env)
	if err != nil {
		rep.Must("writer lease", false, fmt.Sprintf(
			"cannot reach the platform (%v); run tnt block recover %s --force", err, rep.BlockID))
		return
	}
	defer conn.close()
	ins, err := conn.client.InspectBlock(ctx, rep.BlockID)
	if err != nil {
		rep.Must("writer lease", false, fmt.Sprintf(
			"cannot read block %s (%v); run tnt block recover %s --force", rep.BlockID, err, rep.BlockID))
		return
	}
	if rep.ReadOnly && rep.ReaderID != "" {
		if err := conn.client.ReleaseReader(ctx, rep.BlockID, rep.ReaderID); err != nil {
			rep.Nice("reader pin", false, err.Error())
		} else {
			rep.Nice("reader pin", true, "released")
		}
	}
	if ins.Writer == "" {
		rep.Must("writer lease", true, "the block has no writer")
		return
	}
	if rep.Writer == "" {
		rep.Must("writer lease", false, fmt.Sprintf(
			"writer %s holds the block and the mount did not say it was this mount's; left alone", ins.Writer))
		return
	}
	if ins.Writer != rep.Writer {
		rep.Must("writer lease", false, fmt.Sprintf(
			"writer %s holds the block, not this mount's %s; left alone", ins.Writer, rep.Writer))
		return
	}
	res, err := conn.client.RecoverBlock(ctx, rep.BlockID, true)
	if err != nil {
		rep.Must("writer lease", false, fmt.Sprintf(
			"writer %s still holds the block (%v); run tnt block recover %s --force", ins.Writer, err, rep.BlockID))
		return
	}
	if !res.Recovered {
		rep.Must("writer lease", false, fmt.Sprintf(
			"writer %s still holds the block; run tnt block recover %s --force", ins.Writer, rep.BlockID))
		return
	}
	rep.Must("writer lease", true, fmt.Sprintf("released writer %s, dropped %d staged object(s)",
		res.ReleasedWriter, res.DroppedStaged))
}

// printForceReport says what a forced unmount found and did. A step that
// had to be left is what keeps the block from being mounted again; a step
// that only warns is a leftover that does not.
func printForceReport(env *Env, rep *blockwriter.ForceReport) {
	switch {
	case rep.Nothing:
		fmt.Fprintf(env.Stdout, "Nothing mounted at %s\n", rep.Mountpoint)
	case rep.Clean():
		fmt.Fprintf(env.Stdout, "Unmounted %s (forced)\n", rep.Mountpoint)
	default:
		fmt.Fprintf(env.Stdout, "Could not unmount %s (forced)\n", rep.Mountpoint)
	}
	for _, step := range rep.Steps {
		mark := "ok"
		if !step.Done {
			mark = "warn"
			if step.Tier == blockwriter.ForceTierMust {
				mark = "left"
			}
		}
		fmt.Fprintf(env.Stdout, "  %-20s %-4s %s\n", step.Name, mark, step.Detail)
	}
}
