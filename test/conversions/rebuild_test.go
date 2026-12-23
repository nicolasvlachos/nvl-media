package conversions_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

func TestRebuildAppliesNewRecipes(t *testing.T) {
	f := newRebuild(t, true, recipe("thumb", 16), recipe("same", 20), recipe("old", 8))
	u := f.SeedLogo()
	_, e := f.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: u.Asset.ID})
	f.Must(e)
	before := f.Keys(u.Asset.ID)
	f.Configure(true, recipe("thumb", 32), recipe("same", 20), recipe("large", 48))
	if r := f.Rebuild(media.RebuildFilter{DryRun: true}); r != (media.RebuildReport{Examined: 1, Queued: 1}) {
		t.Fatal(r)
	}
	f.Settle()
	f.Expect(website, map[string]int{"thumb": 16, "same": 20, "old": 8})
	if r := f.Rebuild(media.RebuildFilter{}); r.Queued != 1 {
		t.Fatal(r)
	}
	// Existing thumbnails stay available until the job replaces them, and a
	// second run does not queue the same work twice.
	f.Expect(website, map[string]int{"thumb": 16, "same": 20, "old": 8})
	if r := f.Rebuild(media.RebuildFilter{}); r.Queued != 0 {
		t.Fatal(r)
	}
	f.Settle()
	want := map[string]int{"thumb": 32, "same": 20, "large": 48}
	f.Expect(website, want)
	f.Expect(invoice, want)
	after := f.Keys(u.Asset.ID)
	if after["same"] != before["same"] || after["thumb"] == before["thumb"] {
		t.Fatal("wrong recipes rendered")
	}
	// Pages and caches may still link to the old files, so they expire later.
	for _, wait := range []time.Duration{0, 24*time.Hour - time.Second} {
		f.Now = f.Now.Add(wait)
		f.Settle()
		for _, label := range []string{"thumb", "old"} {
			if !f.Stored(f.Pub, before[label]) {
				t.Fatal("replaced object removed early", label, wait)
			}
		}
	}
	f.Now = f.Now.Add(time.Second)
	f.Settle()
	for _, label := range []string{"thumb", "old"} {
		if f.Stored(f.Pub, before[label]) {
			t.Fatal("replaced object kept", label)
		}
	}
	for _, key := range after {
		if !f.Stored(f.Pub, key) {
			t.Fatal("missing", key)
		}
	}
	if r := f.Rebuild(media.RebuildFilter{}); r != (media.RebuildReport{Examined: 1}) {
		t.Fatal(r)
	}
	// The stored definitions now match, so the new recipes can be reused.
	again, e := f.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "logo.png", Body: picture(t), Deduplicate: true})
	if e != nil || again.ID != u.Asset.ID {
		t.Fatal(again.ID, e)
	}
	// Force renders everything again, for example after a processor upgrade.
	if r := f.Rebuild(media.RebuildFilter{Force: true}); r.Queued != 1 {
		t.Fatal(r)
	}
	f.Settle()
	if forced := f.Keys(u.Asset.ID); forced["same"] == after["same"] || len(forced) != 3 {
		t.Fatal(forced)
	}
}

func TestRebuildWithoutAutomaticConversions(t *testing.T) {
	f := newRebuild(t, false, recipe("thumb", 16), recipe("unused", 8))
	u := f.SeedLogo()
	_, e := f.Generate(ctx, actor, u.Asset.ID, "thumb", 1)
	f.Must(e)
	f.Configure(false, recipe("thumb", 32), recipe("unused", 12))
	f.Rebuild(media.RebuildFilter{})
	f.Settle()
	f.Expect(website, map[string]int{"thumb": 32})
	v, e := f.Generate(ctx, actor, u.Asset.ID, "unused", 1)
	if e != nil || v.Width != 12 {
		t.Fatal(v.Width, e)
	}
}

func TestRebuildAddsRecipesToExistingFiles(t *testing.T) {
	f := newRebuild(t, false)
	u := f.SeedLogo()
	_, e := f.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: u.Asset.ID, PinRevision: true})
	f.Must(e)
	f.Configure(true, recipe("thumb", 16))
	f.Rebuild(media.RebuildFilter{})
	f.Settle()
	f.Expect(website, map[string]int{"thumb": 16})
	f.Expect(invoice, map[string]int{"thumb": 16})
	// Repeating the pinned placement still works after its source is replaced.
	_, e = f.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: u.Asset.ID, ExpectedRevision: 1, Filename: "logo.png", Body: picture(t)})
	f.Must(e)
	_, e = f.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: u.Asset.ID, PinRevision: true})
	f.Must(e)
	f.Configure(true, recipe("thumb", 24))
	f.Rebuild(media.RebuildFilter{})
	f.Settle()
	// Rebuilding changes current sources only. Older pinned versions keep theirs.
	f.Expect(website, map[string]int{"thumb": 24})
	f.Expect(invoice, map[string]int{"thumb": 16})
}

func TestRebuildScopeAndPermissions(t *testing.T) {
	f := newRebuild(t, true, recipe("thumb", 16))
	first := f.SeedLogo()
	_, e := f.For(invoice).Slot("logo").Upload(ctx, actor, "second.png", strings.NewReader(picture(t).String()))
	f.Must(e)
	_, e = f.For(user).Slot("documents").Upload(ctx, actor, "file.pdf", strings.NewReader("%PDF-1.7"))
	f.Must(e)
	f.Settle()
	f.Configure(true, recipe("thumb", 32))
	for _, bad := range []media.RebuildFilter{{Limit: 101}, {Limit: -1}, {After: "x"}, {Slot: "logo"}, {OwnerType: "missing"}, {OwnerType: "website", Slot: "missing"}} {
		if _, e = f.RebuildConversions(ctx, actor, bad); !errors.Is(e, media.ErrInvalid) {
			t.Fatal(bad, e)
		}
	}
	if r := f.Rebuild(media.RebuildFilter{OwnerType: "website", Slot: "logo", DryRun: true}); r != (media.RebuildReport{Examined: 1, Queued: 1}) {
		t.Fatal(r)
	}
	examined, queued := 0, 0
	for filter := (media.RebuildFilter{Limit: 1, DryRun: true}); ; {
		r := f.Rebuild(filter)
		examined, queued = examined+r.Examined, queued+r.Queued
		if filter.After = r.Next; r.Next == "" {
			break
		}
	}
	if examined != 3 || queued != 2 {
		t.Fatal(examined, queued)
	}
	f.Denied[media.ConvertAction] = true
	if r := f.Rebuild(media.RebuildFilter{}); r.Denied != 2 || r.Queued != 0 {
		t.Fatal(r)
	}
	f.Denied[media.WorkerAction] = true
	if _, e = f.RebuildConversions(ctx, actor, media.RebuildFilter{}); !errors.Is(e, media.ErrForbidden) {
		t.Fatal(e)
	}
	clear(f.Denied)
	// A source replaced after queueing already uses the new recipes.
	f.Rebuild(media.RebuildFilter{})
	_, e = f.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: first.Asset.ID, ExpectedRevision: 1, Filename: "logo.png", Body: picture(t)})
	f.Must(e)
	f.Settle()
	f.Expect(website, map[string]int{"thumb": 32})
}

// hookedProcessor lets a test change the configuration during a render.
type hookedProcessor struct {
	media.Processor
	before func()
}

func (p hookedProcessor) Convert(c context.Context, r io.Reader, w io.Writer, v media.Conversion) (int, int, string, error) {
	if p.before != nil {
		p.before()
	}
	return p.Processor.Convert(c, r, w, v)
}

func TestGenerateRejectsRecipeChangedDuringRender(t *testing.T) {
	f := newRebuild(t, false, recipe("thumb", 16))
	u := f.SeedLogo()
	old := f.Config
	var once bool
	old.Processor = hookedProcessor{processor.Image{}, func() {
		if once {
			return
		}
		once = true
		f.Configure(false, recipe("thumb", 32))
		f.Rebuild(media.RebuildFilter{})
		f.Settle()
	}}
	f.Config.Processor = processor.Image{}
	logo := media.Slot{Name: "logo", Disk: "public", Folder: "logos", Visibility: media.Public, Reusable: true, MaxBytes: 1 << 20, MIMEs: []string{"image/png"}, Conversions: []media.Conversion{recipe("thumb", 16)}}
	old.Slots = map[string][]media.Slot{"website": {logo}}
	stale, e := media.New(old)
	f.Must(e)
	if _, e = stale.Generate(ctx, actor, u.Asset.ID, "thumb", 1); !errors.Is(e, media.ErrStale) {
		t.Fatal(e)
	}
	f.Expect(website, map[string]int{})
	v, e := f.Generate(ctx, actor, u.Asset.ID, "thumb", 1)
	if e != nil || v.Width != 32 {
		t.Fatal(v.Width, e)
	}
}

func TestRebuildKeepsRecipesOfOtherSlots(t *testing.T) {
	for _, pin := range []bool{false, true} {
		f := newRebuild(t, true, recipe("thumb", 16), recipe("large", 32))
		u := f.SeedLogo()
		placement := media.AttachInput{Owner: invoice, Slot: "logo", AssetID: u.Asset.ID, PinRevision: pin}
		_, e := f.Attach(ctx, actor, placement)
		f.Must(e)
		large, thumb := []media.Conversion{recipe("large", 32)}, []media.Conversion{recipe("thumb", 16)}
		f.Slots(nil, map[string]media.Slot{"website": {AutoConvert: true, Conversions: large}, "invoice": {AutoConvert: true, Conversions: thumb}})
		if r := f.Rebuild(media.RebuildFilter{}); r != (media.RebuildReport{Examined: 1, Conflicts: 1}) {
			t.Fatal(r)
		}
		f.Settle()
		f.Expect(invoice, map[string]int{"thumb": 16, "large": 32})
		// Once no other slot needs it, the same rebuild goes ahead.
		f.Slots(nil, map[string]media.Slot{"website": {AutoConvert: true, Conversions: large}, "invoice": {AutoConvert: true, Conversions: large}})
		if r := f.Rebuild(media.RebuildFilter{}); r != (media.RebuildReport{Examined: 1, Queued: 1}) {
			t.Fatal(r)
		}
		f.Settle()
		f.Expect(invoice, map[string]int{"large": 32})
	}
}

func TestRebuildRendersForAutomaticConsumers(t *testing.T) {
	f := newRebuild(t, false)
	set := func(recipes ...media.Conversion) {
		f.Slots(nil, map[string]media.Slot{"website": {Conversions: recipes}, "invoice": {AutoConvert: true, Conversions: recipes}})
	}
	set(recipe("thumb", 16))
	u := f.SeedLogo()
	_, e := f.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: u.Asset.ID})
	f.Must(e)
	f.Settle()
	set(recipe("thumb", 16), recipe("large", 32))
	f.Rebuild(media.RebuildFilter{})
	f.Settle()
	f.Expect(invoice, map[string]int{"thumb": 16, "large": 32})
}

type documentProcessor struct{ picture string }

func (documentProcessor) SupportsSource(mime string) bool { return mime == "application/pdf" }
func (p documentProcessor) Convert(c context.Context, _ io.Reader, w io.Writer, v media.Conversion) (int, int, string, error) {
	return processor.Image{}.Convert(c, strings.NewReader(p.picture), w, v)
}

// Losing a preview tool must not delete the previews it made.
func TestRebuildKeepsPreviewsWithoutTheirTool(t *testing.T) {
	f := newRebuild(t, false)
	set := func(p media.Processor, recipes ...media.Conversion) {
		f.Slots(p, map[string]media.Slot{"website": {AutoConvert: true, Conversions: recipes, MIMEs: []string{"application/pdf"}}})
	}
	tool := documentProcessor{picture(t).String()}
	set(tool, recipe("thumb", 16), recipe("old", 8))
	_, e := f.For(website).Slot("logo").Upload(ctx, actor, "a.pdf", strings.NewReader("%PDF-1.7"))
	f.Must(e)
	f.Settle()
	set(processor.Image{}, recipe("thumb", 24))
	if r := f.Rebuild(media.RebuildFilter{}); r != (media.RebuildReport{Examined: 1, Conflicts: 1}) {
		t.Fatal(r)
	}
	f.Settle()
	f.Expect(website, map[string]int{"thumb": 16, "old": 8})
	set(tool, recipe("thumb", 24))
	f.Rebuild(media.RebuildFilter{})
	f.Settle()
	f.Expect(website, map[string]int{"thumb": 24})
}

func TestRebuildConfirmedAfterLostStatus(t *testing.T) {
	f := newRebuild(t, true, recipe("thumb", 16))
	f.SeedLogo()
	var events []media.EventKind
	f.Config.OnEvent = func(_ context.Context, e media.Event) { events = append(events, e.Kind) }
	f.Configure(true, recipe("thumb", 32))
	f.Rebuild(media.RebuildFilter{})
	r, e := f.RunNext(ctx, actor)
	f.Must(e)
	// The last attempt committed, but its worker stopped before saying so.
	f.Must(f.Config.Repo.Update(ctx, func(tx media.WriteTx) error {
		j, e := tx.Job(r.Job.ID)
		if e != nil {
			return e
		}
		j.State, j.Attempts, j.LeaseToken, j.LeaseUntil = media.JobRunning, j.MaxAttempts, "x", f.Now.Add(-time.Second)
		return tx.SaveJob(j)
	}))
	r, e = f.RunNext(ctx, actor)
	f.Must(e)
	if r.Job.State != media.JobSucceeded || len(events) != 1 || events[0] != media.EventConverted {
		t.Fatal(r.Job.State, r.Job.FailureCode, events)
	}
}

func TestPendingJobForRemovedRecipeIsObsolete(t *testing.T) {
	f := newRebuild(t, false, recipe("thumb", 16), recipe("old", 8))
	u := f.SeedLogo()
	f.Configure(false, recipe("thumb", 16))
	f.Rebuild(media.RebuildFilter{})
	f.Now = f.Now.Add(time.Second)
	queued, e := f.QueueConversion(ctx, actor, u.Asset.ID, "old")
	f.Must(e)
	// The rebuild is due first and removes the recipe.
	f.Now = f.Now.Add(time.Second)
	f.Settle()
	j, e := f.ReadJob(ctx, actor, queued.ID)
	if e != nil || j.State != media.JobSucceeded || j.FailureCode != "obsolete" {
		t.Fatal(j, e)
	}
}
