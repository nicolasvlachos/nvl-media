package laravelmedia

import (
	"context"
	"flag"
	"fmt"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"go.laravel.com/console"
)

type pruneCommand struct {
	unused, revisions time.Duration
	pretend           bool
}

func (*pruneCommand) Name() string { return "nvl:media:prune" }
func (*pruneCommand) Description() string {
	return "Delete unused media and old source versions past their retention period"
}
func (p *pruneCommand) Flags(flags *flag.FlagSet) {
	flags.DurationVar(&p.unused, "unused", p.unused, "Delete files unused for this `period`, such as 720h. Zero keeps them")
	flags.DurationVar(&p.revisions, "revisions", p.revisions, "Remove versions replaced this `period` ago. Zero keeps them")
	flags.BoolVar(&p.pretend, "pretend", false, "Show what would be removed without removing it")
}

// Run leaves reusable library files alone. Use PruneUnused directly to
// include them. Purge jobs and Reconcile remove the stored bytes.
func (p *pruneCommand) Run(ctx context.Context, c *console.Console) error {
	if p.unused < 0 || p.revisions < 0 || p.unused == 0 && p.revisions == 0 {
		return fmt.Errorf("nvl media: set a positive retention period")
	}
	s, a, e := worker(ctx)
	if e != nil {
		return e
	}
	now := time.Now()
	files, versions, denied := 0, 0, 0
	unused := media.UnusedFilter{Before: now.Add(-p.unused)}
	for p.unused > 0 {
		var next media.AssetID
		if p.pretend {
			page, e := s.UnusedAssets(ctx, a, unused)
			if e != nil {
				return e
			}
			for _, v := range page.Assets {
				c.Linef("%s %s %d bytes", v.Asset.ID, v.Slot, v.Asset.Size)
			}
			files, denied, next = files+len(page.Assets), denied+page.Denied, page.Next
		} else {
			report, e := s.PruneUnused(ctx, a, unused)
			if e != nil {
				return e
			}
			files, denied, next = files+report.Pruned, denied+report.Denied, report.Next
		}
		if unused.After = next; next == "" {
			break
		}
	}
	old := media.RevisionFilter{Before: now.Add(-p.revisions), DryRun: p.pretend}
	for p.revisions > 0 {
		report, e := s.PruneRevisions(ctx, a, old)
		if e != nil {
			return e
		}
		versions, denied = versions+report.Pruned, denied+report.Denied
		if old.After = report.Next; report.Next == "" {
			break
		}
	}
	verb := "Removed"
	if p.pretend {
		verb = "Would remove"
	}
	c.Linef("%s %d unused files and %d old versions; %d denied", verb, files, versions, denied)
	if denied > 0 {
		return fmt.Errorf("nvl media: worker lacks permission to prune some assets")
	}
	return nil
}
