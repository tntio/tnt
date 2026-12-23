package cli

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockwriter"
)

// runBlock dispatches the block subcommands.
func runBlock(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) == 0 {
		fmt.Fprintln(env.Stderr, "tnt block: expected a subcommand (create, resize, fork, list, show, inspect, delete, public, mount, umount, recover, export, import, compact, cache)")
		return ExitUsage
	}
	if err := rejectServerFlags(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt block: %v\n", err)
		return ExitUsage
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "create":
		return blockCreate(ctx, g, rest, env)
	case "resize":
		return blockResize(ctx, g, rest, env)
	case "fork":
		return blockFork(ctx, g, rest, env)
	case "list", "ls":
		return blockList(ctx, g, rest, env)
	case "show":
		return blockShow(ctx, g, rest, env)
	case "inspect":
		return blockInspect(ctx, g, rest, env)
	case "delete", "rm":
		return blockDelete(ctx, g, rest, env)
	case "public":
		if !g.isSystem(ctx, env) {
			fmt.Fprintf(env.Stderr, "tnt block: unknown subcommand %q\n", sub)
			return ExitUsage
		}
		return blockPublic(ctx, g, rest, env)
	case "mount":
		return blockMount(ctx, g, rest, env)
	case "umount", "unmount":
		return blockUmount(ctx, g, rest, env)
	case "recover":
		return blockRecover(ctx, g, rest, env)
	case "export":
		return blockExport(ctx, g, rest, env)
	case "import":
		return blockImport(ctx, g, rest, env)
	case "compact":
		return blockCompact(ctx, g, rest, env)
	case "cache":
		return blockCache(ctx, g, rest, env)
	default:
		fmt.Fprintf(env.Stderr, "tnt block: unknown subcommand %q\n", sub)
		return ExitUsage
	}
}

func rejectBlockCommon(env *Env, command string, g *globals) bool {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "%s: %v\n", command, err)
		return false
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "%s: %v\n", command, err)
		return false
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "%s: %v\n", command, err)
		return false
	}
	return true
}

func blockCreate(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block create", g) {
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt block create: expected exactly one block name")
		return ExitUsage
	}
	size := ""
	if g.sizeSet {
		parsed, err := api.ParseBlockSize(g.size)
		if err != nil {
			fmt.Fprintf(env.Stderr, "tnt block create: %v\n", err)
			return ExitUsage
		}
		size = api.FormatBlockSize(parsed)
	}
	fs := ""
	if g.fsSet {
		fs = strings.TrimSpace(g.fs)
		if !api.ValidBlockFS(fs) {
			fmt.Fprintf(env.Stderr, "tnt block create: unsupported filesystem %q\n", fs)
			return ExitUsage
		}
	}

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt block create: %v\n", err)
		return ExitError
	}
	defer conn.close()

	block, err := conn.client.CreateBlock(ctx, args[0], size, fs)
	if err != nil {
		reportAPIError(env, "tnt block create", err)
		return ExitError
	}
	if g.output == "json" {
		return reportJSON(env, block)
	}
	fmt.Fprintf(env.Stdout, "Block %s created (id=%s, size=%s, fs=%s)\n",
		block.Name, block.ID, block.Size, block.FS)
	return ExitOK
}

func blockResize(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block resize", g) {
		return ExitUsage
	}
	if len(args) == 0 {
		fmt.Fprintln(env.Stderr, "tnt block resize: expected exactly one block name")
		return ExitUsage
	}
	if len(args) > 2 {
		fmt.Fprintln(env.Stderr, "tnt block resize: usage: tnt block resize <block> --size <size>")
		return ExitUsage
	}
	rawSize := ""
	switch {
	case len(args) == 2 && g.sizeSet:
		fmt.Fprintln(env.Stderr, "tnt block resize: give the new size once")
		return ExitUsage
	case len(args) == 2:
		rawSize = args[1]
	case g.sizeSet:
		rawSize = g.size
	default:
		fmt.Fprintln(env.Stderr, "tnt block resize: --size is required")
		return ExitUsage
	}
	parsed, err := api.ParseBlockSize(rawSize)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt block resize: %v\n", err)
		return ExitUsage
	}
	size := api.FormatBlockSize(parsed)

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt block resize: %v\n", err)
		return ExitError
	}
	defer conn.close()

	block, err := resolveBlock(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt block resize", err)
		return ExitError
	}
	updated, err := conn.client.ResizeBlock(ctx, block.ID, size)
	if err != nil {
		reportAPIError(env, "tnt block resize", err)
		return ExitError
	}
	if g.output == "json" {
		return reportJSON(env, updated)
	}
	fmt.Fprintf(env.Stdout, "Block %s resized (size=%s)\n", updated.Name, updated.Size)
	return ExitOK
}

func blockFork(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block fork", g) {
		return ExitUsage
	}
	if len(args) != 1 || !g.fromSet || strings.TrimSpace(g.from) == "" {
		fmt.Fprintln(env.Stderr, "tnt block fork: usage: tnt block fork <name> --from <block>")
		return ExitUsage
	}
	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt block fork: %v\n", err)
		return ExitError
	}
	defer conn.close()

	parent, err := resolveFromBlock(ctx, conn.client, g.from)
	if err != nil {
		reportAPIError(env, "tnt block fork", err)
		return ExitError
	}
	block, err := conn.client.ForkBlock(ctx, parent.ID, args[0])
	if err != nil {
		reportAPIError(env, "tnt block fork", err)
		return ExitError
	}
	if g.output == "json" {
		return reportJSON(env, block)
	}
	fmt.Fprintf(env.Stdout, "Block %s forked (id=%s, parent=%s)\n",
		block.Name, block.ID, block.Parent)
	return ExitOK
}

func blockList(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block list", g) {
		return ExitUsage
	}
	if len(args) != 0 {
		fmt.Fprintln(env.Stderr, "tnt block list: expected no arguments")
		return ExitUsage
	}
	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt block list: %v\n", err)
		return ExitError
	}
	defer conn.close()

	blocks, err := conn.client.ListBlocks(ctx)
	if err != nil {
		reportAPIError(env, "tnt block list", err)
		return ExitError
	}
	if blocks == nil {
		blocks = []api.Block{}
	}
	if g.output == "json" {
		return reportJSON(env, blocks)
	}
	if len(blocks) == 0 {
		fmt.Fprintln(env.Stdout, "No blocks found.")
		return ExitOK
	}
	w := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tID\tSIZE\tFS\tSTATE\tACCESS")
	for _, b := range blocks {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", b.Name, b.ID, b.Size, b.FS, b.State, b.Access)
	}
	if err := w.Flush(); err != nil {
		fmt.Fprintf(env.Stderr, "tnt block list: %v\n", err)
		return ExitError
	}
	return ExitOK
}

func blockShow(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block show", g) {
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt block show: expected exactly one block name")
		return ExitUsage
	}
	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt block show: %v\n", err)
		return ExitError
	}
	defer conn.close()
	block, err := resolveBlock(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt block show", err)
		return ExitError
	}
	if g.output == "json" {
		return reportJSON(env, block)
	}
	fmt.Fprintf(env.Stdout, "Name: %s\n", block.Name)
	fmt.Fprintf(env.Stdout, "ID: %s\n", block.ID)
	fmt.Fprintf(env.Stdout, "Size: %s\n", block.Size)
	fmt.Fprintf(env.Stdout, "FS: %s\n", block.FS)
	fmt.Fprintf(env.Stdout, "State: %s\n", block.State)
	fmt.Fprintf(env.Stdout, "Access: %s\n", block.Access)
	if block.Parent != "" {
		fmt.Fprintf(env.Stdout, "Parent: %s\n", block.Parent)
	}
	if block.Box != "" {
		fmt.Fprintf(env.Stdout, "Box: %s\n", block.Box)
	}
	return ExitOK
}

func blockInspect(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block inspect", g) {
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt block inspect: expected exactly one block name")
		return ExitUsage
	}
	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt block inspect: %v\n", err)
		return ExitError
	}
	defer conn.close()
	block, err := resolveBlock(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt block inspect", err)
		return ExitError
	}
	ins, err := conn.client.InspectBlock(ctx, block.ID)
	if err != nil {
		reportAPIError(env, "tnt block inspect", err)
		return ExitError
	}
	if g.output == "json" {
		return reportJSON(env, ins)
	}
	none := "(none)"
	parent := ins.Block.Parent
	if parent == "" {
		parent = none
	}
	box := ins.Block.Box
	if box == "" {
		box = none
	}
	head := ins.Head
	if head == "" {
		head = none
	}
	extents, packed := 0, 0
	if ins.Manifest != nil {
		extents = len(ins.Manifest.Extents)
		packed = extents - ins.ZeroExtents
	}
	var liveBytes int64
	for _, pack := range ins.Packs {
		liveBytes += pack.LiveBytes
	}
	writer := ins.Writer
	if writer == "" {
		writer = none
	}
	fmt.Fprintf(env.Stdout, "Name:        %s\n", ins.Block.Name)
	fmt.Fprintf(env.Stdout, "ID:          %s\n", ins.Block.ID)
	fmt.Fprintf(env.Stdout, "Size:        %s\n", ins.Block.Size)
	fmt.Fprintf(env.Stdout, "FS:          %s\n", ins.Block.FS)
	fmt.Fprintf(env.Stdout, "State:       %s\n", ins.Block.State)
	fmt.Fprintf(env.Stdout, "Access:      %s\n", ins.Block.Access)
	fmt.Fprintf(env.Stdout, "Parent:      %s\n", parent)
	fmt.Fprintf(env.Stdout, "Box:         %s\n", box)
	fmt.Fprintf(env.Stdout, "Head:        %s\n", head)
	fmt.Fprintf(env.Stdout, "Head size:   %d bytes\n", ins.HeadSize)
	fmt.Fprintf(env.Stdout, "Extents:     %d (%d zero, %d packed)\n", extents, ins.ZeroExtents, packed)
	fmt.Fprintf(env.Stdout, "Live packs:  %d (%s)\n", len(ins.Packs), formatByteCount(liveBytes))
	integrity := "ok"
	if ins.Head == "" {
		integrity = "ok (no published head)"
	} else if !ins.Integrity.OK {
		integrity = "incomplete"
		if ins.Integrity.Problem != "" {
			integrity += ": " + ins.Integrity.Problem
		}
	}
	fmt.Fprintf(env.Stdout, "Integrity:   %s\n", integrity)
	fmt.Fprintf(env.Stdout, "Writer:      %s\n", writer)
	if ins.Writer != "" && ins.LeaseExpiresAt != "" {
		fmt.Fprintf(env.Stdout, "Lease expires: %s\n", ins.LeaseExpiresAt)
	}
	if ins.LeaseEpoch > 0 {
		fmt.Fprintf(env.Stdout, "Lease epoch: %d\n", ins.LeaseEpoch)
	}
	if ins.FailedWriter != "" {
		fmt.Fprintf(env.Stdout, "Failed writer: %s at %s (%s)\n", ins.FailedWriter, ins.FailedAt, ins.FailedReason)
	}
	if ins.Readers > 0 {
		fmt.Fprintf(env.Stdout, "Readers:     %d\n", ins.Readers)
	}
	fmt.Fprintf(env.Stdout, "Staged:      %d objects\n", len(ins.Staged))
	return ExitOK
}

func formatByteCount(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%dB", n)
	}
	value := float64(n)
	unit := "B"
	for _, u := range []string{"K", "M", "G", "T"} {
		if value < 1024 {
			break
		}
		value /= 1024
		unit = u
	}
	return fmt.Sprintf("%.1f%s", value, unit)
}

func blockDelete(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block delete", g) {
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt block delete: expected exactly one block name")
		return ExitUsage
	}
	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt block delete: %v\n", err)
		return ExitError
	}
	defer conn.close()
	block, err := resolveBlock(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt block delete", err)
		return ExitError
	}
	if err := conn.client.DeleteBlock(ctx, block.ID); err != nil {
		reportAPIError(env, "tnt block delete", err)
		return ExitError
	}
	if g.output == "json" {
		return reportJSON(env, map[string]any{"deleted": block.ID, "name": block.Name})
	}
	fmt.Fprintf(env.Stdout, "Block %s deleted\n", block.Name)
	return ExitOK
}

func blockPublic(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block public", g) {
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt block public: expected exactly one block name")
		return ExitUsage
	}
	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt block public: %v\n", err)
		return ExitError
	}
	defer conn.close()
	block, err := resolveBlock(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt block public", err)
		return ExitError
	}
	updated, err := conn.client.SetBlockPublic(ctx, block.ID, true)
	if err != nil {
		reportAPIError(env, "tnt block public", err)
		return ExitError
	}
	if g.output == "json" {
		return reportJSON(env, updated)
	}
	fmt.Fprintf(env.Stdout, "Block %s is public\n", updated.Name)
	return ExitOK
}

func blockRecover(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block recover", g) {
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt block recover: expected exactly one block name")
		return ExitUsage
	}
	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt block recover: %v\n", err)
		return ExitError
	}
	defer conn.close()
	block, err := resolveBlock(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt block recover", err)
		return ExitError
	}
	res, err := conn.client.RecoverBlock(ctx, block.ID, g.force)
	if err != nil {
		reportAPIError(env, "tnt block recover", err)
		return ExitError
	}
	if g.output == "json" {
		return reportJSON(env, res)
	}
	if !res.Recovered {
		fmt.Fprintf(env.Stdout, "Block %s has no writer to recover.\n", block.Name)
		return ExitOK
	}
	fmt.Fprintf(env.Stdout, "Recovered %s (released writer %s, dropped %d staged objects)\n",
		block.Name, res.ReleasedWriter, res.DroppedStaged)
	return ExitOK
}

func blockExport(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block export", g) {
		return ExitUsage
	}
	if len(args) != 2 {
		fmt.Fprintln(env.Stderr, "tnt block export: usage: tnt block export <block> <file>")
		return ExitUsage
	}
	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt block export: %v\n", err)
		return ExitError
	}
	defer conn.close()
	block, err := resolveBlock(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt block export", err)
		return ExitError
	}
	res, err := blockwriter.Export(ctx, conn.client, block, args[1], g.force)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt block export: %v\n", err)
		return ExitError
	}
	if g.output == "json" {
		return reportJSON(env, map[string]any{
			"block":   block.Name,
			"file":    args[1],
			"size":    res.Size,
			"written": res.Written,
		})
	}
	fmt.Fprintf(env.Stdout, "Exported %s to %s (%s virtual, %s written)\n",
		block.Name, args[1], api.FormatBlockSize(res.Size), formatByteCount(res.Written))
	return ExitOK
}

func blockImport(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block import", g) {
		return ExitUsage
	}
	if len(args) != 2 {
		fmt.Fprintln(env.Stderr, "tnt block import: usage: tnt block import <block> <file> [--force]")
		return ExitUsage
	}
	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt block import: %v\n", err)
		return ExitError
	}
	defer conn.close()
	block, err := resolveBlock(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt block import", err)
		return ExitError
	}
	res, err := blockwriter.Import(ctx, conn.client, block, args[1], g.force)
	if err != nil {
		reportAPIError(env, "tnt block import", err)
		return ExitError
	}
	if g.output == "json" {
		return reportJSON(env, map[string]any{
			"block":   block.Name,
			"file":    args[1],
			"size":    res.Size,
			"written": res.Written,
		})
	}
	fmt.Fprintf(env.Stdout, "Imported %s into %s (%s virtual, %s written)\n",
		args[1], block.Name, api.FormatBlockSize(res.Size), formatByteCount(res.Written))
	return ExitOK
}

func blockCompact(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block compact", g) {
		return ExitUsage
	}
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt block compact: expected exactly one block name")
		return ExitUsage
	}
	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt block compact: %v\n", err)
		return ExitError
	}
	defer conn.close()
	block, err := resolveBlock(ctx, conn.client, args[0])
	if err != nil {
		reportAPIError(env, "tnt block compact", err)
		return ExitError
	}
	res, err := blockwriter.Compact(ctx, conn.client, block)
	if err != nil {
		reportAPIError(env, "tnt block compact", err)
		return ExitError
	}
	if g.output == "json" {
		return reportJSON(env, map[string]any{
			"block":        block.Name,
			"packs_before": res.PacksBefore,
			"packs_after":  res.PacksAfter,
			"live_bytes":   res.LiveBytes,
			"changed":      res.Changed,
		})
	}
	fmt.Fprintf(env.Stdout, "Compacted %s (packs: %d -> %d, live bytes: %d)\n",
		block.Name, res.PacksBefore, res.PacksAfter, res.LiveBytes)
	return ExitOK
}

func blockCache(ctx context.Context, g *globals, args []string, env *Env) int {
	if !rejectBlockCommon(env, "tnt block cache", g) {
		return ExitUsage
	}
	if len(args) == 0 {
		fmt.Fprintln(env.Stderr, "tnt block cache: expected status, clear or prewarm")
		return ExitUsage
	}
	switch args[0] {
	case "status":
		if len(args) != 1 {
			fmt.Fprintln(env.Stderr, "tnt block cache status: expected no arguments")
			return ExitUsage
		}
		info, err := blockwriter.BlockCacheStatus()
		if err != nil {
			fmt.Fprintf(env.Stderr, "tnt block cache status: %v\n", err)
			return ExitError
		}
		if g.output == "json" {
			return reportJSON(env, info)
		}
		fmt.Fprintf(env.Stdout, "Cache: %s\nEntries: %d\nSize: %s\n",
			info.Dir, info.Entries, formatByteCount(info.Bytes))
		return ExitOK
	case "clear":
		if len(args) != 1 {
			fmt.Fprintln(env.Stderr, "tnt block cache clear: expected no arguments")
			return ExitUsage
		}
		info, err := blockwriter.ClearBlockCache()
		if err != nil {
			fmt.Fprintf(env.Stderr, "tnt block cache clear: %v\n", err)
			return ExitError
		}
		if g.output == "json" {
			return reportJSON(env, info)
		}
		fmt.Fprintf(env.Stdout, "Cleared %d entries (%s) from %s\n",
			info.Entries, formatByteCount(info.Bytes), info.Dir)
		return ExitOK
	case "prewarm":
		if len(args) != 2 {
			fmt.Fprintln(env.Stderr, "tnt block cache prewarm: usage: tnt block cache prewarm <block>")
			return ExitUsage
		}
		conn, err := g.connect(ctx, env)
		if err != nil {
			fmt.Fprintf(env.Stderr, "tnt block cache prewarm: %v\n", err)
			return ExitError
		}
		defer conn.close()
		block, err := resolveBlock(ctx, conn.client, args[1])
		if err != nil {
			reportAPIError(env, "tnt block cache prewarm", err)
			return ExitError
		}
		res, err := blockwriter.Prewarm(ctx, conn.client, block)
		if err != nil {
			reportAPIError(env, "tnt block cache prewarm", err)
			return ExitError
		}
		if g.output == "json" {
			return reportJSON(env, map[string]any{
				"block":   block.Name,
				"packs":   res.Packs,
				"bytes":   res.Bytes,
				"extents": res.Extents,
			})
		}
		fmt.Fprintf(env.Stdout, "Prewarmed %s (%d packs, %s cached)\n",
			block.Name, res.Packs, formatByteCount(res.Bytes))
		return ExitOK
	default:
		fmt.Fprintf(env.Stderr, "tnt block cache: unknown subcommand %q\n", args[0])
		return ExitUsage
	}
}
