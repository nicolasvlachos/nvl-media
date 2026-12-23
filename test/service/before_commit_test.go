package service_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
)

type hookFixture struct {
	*rebuildFixture
	seen   []media.Event
	refuse error
	repo   *memory.Repository
}

func newHook(t *testing.T) *hookFixture {
	t.Helper()
	f := &hookFixture{rebuildFixture: newRebuild(t, false, recipe("thumb", 16)), repo: memory.New()}
	f.Config.Repo = f.repo
	f.Config.BeforeCommit = func(_ context.Context, e media.Event) error {
		if e.At.IsZero() || e.Actor != actor {
			t.Error("incomplete event", e)
		}
		f.seen = append(f.seen, e)
		return f.refuse
	}
	f.Configure(false, recipe("thumb", 16))
	return f
}

func (f *hookFixture) expect(want ...string) {
	f.T.Helper()
	var got []string
	for _, e := range f.seen {
		got = append(got, fmt.Sprintf("%s %s/%s %d placed=%t reused=%t", e.Kind, e.Owner.Type, e.Slot, e.Asset.Revision, e.Attachment != "", e.Reused))
	}
	f.seen = nil
	if !slices.Equal(got, want) {
		f.T.Fatalf("got  %q\nwant %q", got, want)
	}
}

// both runs a change with a refusing hook, which must leave nothing behind,
// and then with a hook that accepts it.
func (f *hookFixture) both(change func() error, want ...string) {
	f.T.Helper()
	refused := errors.New("refused")
	before := f.snapshot()
	f.refuse = refused
	if e := change(); !errors.Is(e, refused) {
		f.T.Fatal("not refused:", e)
	}
	if after := f.snapshot(); after != before {
		f.T.Fatalf("refused change was kept\nbefore %s\nafter  %s", before, after)
	}
	f.seen, f.refuse = nil, nil
	f.Must(change())
	f.expect(want...)
}

func (f *hookFixture) snapshot() (out string) {
	f.T.Helper()
	f.Must(f.repo.Read(ctx, func(tx media.ReadTx) error {
		rows, e := tx.Catalog("", 100)
		if e != nil {
			return e
		}
		for _, a := range rows {
			uses, e := tx.Usages(a.ID)
			if e != nil {
				return e
			}
			out += fmt.Sprintf("%s r%d deleted=%t %s %v;", a.ID, a.Revision, a.Deleted, a.UpdatedAt, uses)
		}
		return nil
	}))
	return out
}

func TestBeforeCommit(t *testing.T) {
	f := newHook(t)
	logo, bill := f.For(website).Slot("logo"), media.OwnerRef{Type: "invoice", ID: invoice.ID}
	var first media.Asset
	f.both(func() (e error) {
		first, e = f.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "a.png", Body: picture(t)})
		return e
	}, "asset.added website/logo 1 placed=false reused=false")
	f.both(func() error {
		_, e := logo.Upload(ctx, actor, "b.png", picture(t))
		return e
	}, "asset.added website/logo 1 placed=true reused=false")
	f.both(func() error {
		_, e := f.UploadAndAttach(ctx, actor, media.UploadInput{Owner: bill, Slot: "logo", Filename: "a.png", Body: picture(t), Deduplicate: true}, media.Placement{})
		return e
	}, "asset.added invoice/logo 1 placed=true reused=true")
	f.both(func() error {
		_, e := f.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: first.ID, ExpectedRevision: 1, Filename: "c.png", Body: picture(t)})
		return e
	}, "asset.replaced website/logo 2 placed=false reused=false")

	in := media.AttachInput{Owner: website, Slot: "logo", AssetID: first.ID}
	var u media.Attachment
	attach := func() (e error) { u, e = f.Attach(ctx, actor, in); return e }
	f.both(attach, "asset.attached website/logo 2 placed=true reused=false")
	// Attaching again changes nothing, and neither do reordering and thumbnails.
	f.Must(attach())
	rows, e := logo.List(ctx, actor)
	f.Must(e)
	var order []media.AttachmentID
	for _, r := range rows {
		order = append(order, r.Attachment.ID)
	}
	slices.Reverse(order)
	f.Must(f.Reorder(ctx, actor, website, "logo", order))
	_, e = f.Generate(ctx, actor, first.ID, "thumb", 2)
	f.Must(e)
	f.expect()
	f.both(func() error { return f.Detach(ctx, actor, website, "logo", u.ID) }, "asset.detached website/logo 2 placed=true reused=false")
	f.both(func() error {
		_, e := f.Sync(ctx, actor, website, "logo", []media.AttachInput{in})
		return e
	}, "asset.detached website/logo 1 placed=true reused=false", "asset.attached website/logo 2 placed=true reused=false")
	f.both(func() error { return f.ClearSlot(ctx, actor, website, "logo") }, "asset.detached website/logo 2 placed=true reused=false")
	rows, e = f.For(bill).Slot("logo").List(ctx, actor)
	f.Must(e)
	f.both(func() error { return f.DetachOwner(ctx, actor, bill) }, "asset.detached invoice/logo "+fmt.Sprint(rows[0].Asset.Revision)+" placed=true reused=false")

	f.both(func() error { return f.DeleteUnused(ctx, actor, first.ID) }, "asset.deleted website/logo 2 placed=false reused=false")
	f.Must(f.DeleteUnused(ctx, actor, first.ID))
	f.expect()
	f.Now = f.Now.Add(48 * time.Hour)
	f.both(func() error {
		_, e := f.PruneUnused(ctx, actor, media.UnusedFilter{Before: f.Now.Add(-time.Hour), IncludeLibrary: true, Limit: 10})
		return e
	}, "asset.deleted website/logo 1 placed=false reused=false")
}

// A single-file slot reports the file it loses before the one it gains, and an
// upload into it is still one event.
func TestBeforeCommitReplacingPlacements(t *testing.T) {
	var kinds []media.EventKind
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		c.BeforeCommit = func(_ context.Context, e media.Event) error { kinds = append(kinds, e.Kind); return nil }
	})
	in := media.UploadInput{Owner: website, Slot: "logo", Filename: "a.png"}
	in.Body = picture(t)
	first, e := s.UploadAndReplaceSingle(ctx, actor, in, media.Placement{})
	if e != nil {
		t.Fatal(e)
	}
	in.Body = picture(t)
	if _, e = s.UploadAndReplaceSingle(ctx, actor, in, media.Placement{}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.ReplaceSingle(ctx, actor, media.AttachInput{Owner: website, Slot: "logo", AssetID: first.Asset.ID}); e != nil {
		t.Fatal(e)
	}
	want := []media.EventKind{media.EventAdded, media.EventDetached, media.EventAdded, media.EventDetached, media.EventAttached}
	if !slices.Equal(kinds, want) {
		t.Fatal(kinds)
	}
}

func TestBeforeCommitCannotCallTheService(t *testing.T) {
	var s *media.Service
	var hook, after []error
	var later context.Context
	calls := func(c context.Context) (out []error) {
		c, cancel := context.WithTimeout(c, 5*time.Second)
		defer cancel()
		_, read := s.Catalog(c, actor, "", 1)
		_, upload := s.Upload(c, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "b.png", Body: picture(t)})
		return []error{read, upload, s.ClearSlot(c, actor, website, "logo")}
	}
	s, _, _ = setup(t, nil, nil, func(c *media.Config) {
		c.Observe = func(media.Observation) {}
		c.BeforeCommit = func(c context.Context, _ media.Event) error {
			if hook == nil {
				hook, later = calls(c), c
			}
			return nil
		}
	})
	if _, e := s.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "a.png", Body: picture(t)}); e != nil {
		t.Fatal(e)
	}
	// Work that the hook deferred until after the commit is ordinary work.
	after = calls(later)
	for i := range hook {
		if !errors.Is(hook[i], media.ErrConflict) || after[i] != nil {
			t.Error(i, hook[i], after[i])
		}
	}
}

func TestBeforeCommitPanicAndOnEvent(t *testing.T) {
	f := newHook(t)
	announced := 0
	f.Config.OnEvent = func(context.Context, media.Event) { announced++ }
	next := f.Config.BeforeCommit
	explode := true
	f.Config.BeforeCommit = func(c context.Context, e media.Event) error {
		if explode {
			panic("hook")
		}
		return next(c, e)
	}
	f.Configure(false, recipe("thumb", 16))
	upload := func() error {
		_, e := f.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "a.png", Body: picture(t)})
		return e
	}
	func() {
		defer func() {
			if recover() != "hook" {
				t.Error("the panic was hidden")
			}
		}()
		_ = upload()
	}()
	explode, f.refuse = false, errors.New("refused")
	if upload() == nil || f.snapshot() != "" || announced != 0 {
		t.Fatal(f.snapshot(), announced)
	}
	f.refuse = nil
	f.Must(upload())
	if announced != 1 {
		t.Fatal(announced)
	}
}

func TestBeforeCommitNeedsSupport(t *testing.T) {
	var c media.Config
	setup(t, nil, nil, func(v *media.Config) { c = *v })
	c.Repo = struct{ media.Repository }{c.Repo}
	if e := c.Validate(); e != nil {
		t.Fatal(e)
	}
	c.BeforeCommit = func(context.Context, media.Event) error { return nil }
	if e := c.Validate(); !errors.Is(e, media.ErrInvalid) {
		t.Fatal(e)
	}
}
