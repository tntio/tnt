package cli

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"

	"gitea.com/tnthub/tnt/internal/api"
)

// runBlock dispatches the block subcommands.
func runBlock(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) == 0 {
		fmt.Fprintln(env.Stderr, "tnt block: expected a subcommand (create, fork, list, show, delete, public, mount, umount)")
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
	case "fork":
		return blockFork(ctx, g, rest, env)
	case "list", "ls":
		return blockList(ctx, g, rest, env)
	case "show":
		return blockShow(ctx, g, rest, env)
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

	parent, err := resolveBlock(ctx, conn.client, g.from)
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
