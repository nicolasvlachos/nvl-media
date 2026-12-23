package laravelmedia

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/nicolasvlachos/nvl-media/media"
	"go.laravel.com/console"
)

type rebuildCommand struct {
	slot           string
	force, pretend bool
}

func (*rebuildCommand) Name() string { return "nvl:media:rebuild" }
func (*rebuildCommand) Description() string {
	return "Queue files whose thumbnails do not match the current configuration"
}
func (r *rebuildCommand) Flags(flags *flag.FlagSet) {
	flags.StringVar(&r.slot, "slot", "", "Limit to one `owner-type/slot`, such as user/avatar")
	flags.BoolVar(&r.force, "force", false, "Render every thumbnail again, even if it is current")
	flags.BoolVar(&r.pretend, "pretend", false, "Count the files without queueing them")
}

// Run only queues jobs. nvl:media:drain or a worker renders them.
func (r *rebuildCommand) Run(ctx context.Context, c *console.Console) error {
	f := media.RebuildFilter{Force: r.force, DryRun: r.pretend}
	if r.slot != "" {
		var ok bool
		if f.OwnerType, f.Slot, ok = strings.Cut(r.slot, "/"); !ok || f.OwnerType == "" || f.Slot == "" {
			return fmt.Errorf("nvl media: use --slot=owner-type/slot")
		}
	}
	s, a, e := worker(ctx)
	if e != nil {
		return e
	}
	examined, queued, denied, conflicts := 0, 0, 0, 0
	for {
		report, e := s.RebuildConversions(ctx, a, f)
		if e != nil {
			return e
		}
		examined, queued, denied = examined+report.Examined, queued+report.Queued, denied+report.Denied
		conflicts += report.Conflicts
		if f.After = report.Next; report.Next == "" {
			break
		}
	}
	verb := "Queued"
	if r.pretend {
		verb = "Would queue"
	}
	c.Linef("%s %d of %d files; %d denied, %d in conflict", verb, queued, examined, denied, conflicts)
	if denied > 0 {
		return fmt.Errorf("nvl media: worker lacks permission to convert some assets")
	}
	if conflicts > 0 {
		return fmt.Errorf("nvl media: %d files kept their thumbnails, because another slot still needs them or the processor cannot read the file", conflicts)
	}
	return nil
}
