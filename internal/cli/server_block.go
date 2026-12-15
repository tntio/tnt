package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"gitea.com/tnthub/tnt/internal/blockstore"
	"gitea.com/tnthub/tnt/internal/store"
)

// runServerBlock implements the local administrator commands for the
// block store. They open the server's database and object store directly
// with the administrator's local access; they are never exposed over the
// worker HTTP API.
func runServerBlock(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt server block: %v\n", err)
		return ExitUsage
	}
	if len(args) == 0 {
		fmt.Fprintln(env.Stderr, "tnt server block: expected a subcommand (fence, audit, recover)")
		return ExitUsage
	}
	sub := args[0]
	if len(args) > 1 {
		fmt.Fprintf(env.Stderr, "tnt server block %s: unexpected arguments\n", sub)
		return ExitUsage
	}
	statePath := g.state
	if statePath == "" {
		statePath = env.statePath()
	}
	repository := g.blockRepository
	if repository == "" {
		repository = strings.TrimSpace(os.Getenv("TNT_BLOCK_REPOSITORY"))
	}
	if repository == "" {
		fmt.Fprintln(env.Stderr, "tnt server block: --block-repository or TNT_BLOCK_REPOSITORY is required")
		return ExitUsage
	}
	cfg, err := blockstore.ParseRepository(repository)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt server block: %v\n", err)
		return ExitUsage
	}
	// Running the platform migrations before opening the block store keeps
	// a fresh database usable and matches what `tnt server` does.
	_ = store.NewStore(statePath)
	bs, err := blockstore.Open(statePath)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt server block: %v\n", err)
		return ExitError
	}
	defer bs.Close()
	objects := blockstore.NewS3(cfg)
	now := time.Now()

	switch sub {
	case "fence":
		epoch, err := blockstore.FenceBlockStore(ctx, bs, objects, now)
		if err != nil {
			fmt.Fprintf(env.Stderr, "tnt server block fence: %v\n", err)
			return ExitError
		}
		if g.output == "json" {
			return reportJSON(env, map[string]any{"epoch": epoch, "fenced": true})
		}
		fmt.Fprintf(env.Stdout, "Fenced block store at epoch %s\n", epoch)
		return ExitOK
	case "audit":
		report, err := blockstore.AuditBlockStore(ctx, bs, objects, now)
		if err != nil {
			fmt.Fprintf(env.Stderr, "tnt server block audit: %v\n", err)
			return ExitError
		}
		if g.output == "json" {
			code := ExitOK
			if !report.Clean {
				code = ExitError
			}
			if reportJSON(env, report) != ExitOK {
				return ExitError
			}
			return code
		}
		fmt.Fprintf(env.Stdout, "epoch: %s\nfenced: %t\nblocks: %d\nlive objects: %d\ns3 objects: %d\nmissing objects: %d\norphans: %d\nstaged: %d\nmultipart uploads: %d\ngc marked: %d\ngc deleting: %d\ngc deleted: %d\nretirements: %d (pending: %d)\n",
			report.Epoch, report.Fenced, report.Blocks, report.LiveObjects, report.S3Objects,
			len(report.Missing), len(report.Orphans), report.Staged, report.Multipart,
			report.MarkedGC, report.DeletingGC, report.DeletedGC, report.Retirements, report.PendingRetire)
		if report.Clean {
			fmt.Fprintln(env.Stdout, "audit: clean")
			return ExitOK
		}
		for _, issue := range report.Issues {
			fmt.Fprintf(env.Stdout, "issue: %s\n", issue)
		}
		return ExitError
	case "recover":
		epoch := strings.TrimSpace(g.epoch)
		if epoch == "" {
			fmt.Fprintln(env.Stderr, "tnt server block recover: --epoch is required")
			return ExitUsage
		}
		report, err := blockstore.RecoverBlockStore(ctx, bs, objects, epoch, now)
		if err != nil {
			fmt.Fprintf(env.Stderr, "tnt server block recover: %v\n", err)
			return ExitError
		}
		if g.output == "json" {
			return reportJSON(env, report)
		}
		fmt.Fprintf(env.Stdout, "Recovered block store at epoch %s (failed writers: %d, cleared readers: %d, dropped staged: %d, aborted uploads: %d)\n",
			report.Epoch, report.FailedWriters, report.ClearedReaders, report.DroppedStaged, report.AbortedUploads)
		return ExitOK
	default:
		fmt.Fprintf(env.Stderr, "tnt server block: unknown subcommand %q\n", sub)
		return ExitUsage
	}
}
