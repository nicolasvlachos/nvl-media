package library_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func newPrune(t *testing.T) *pruneFixture {
	t.Helper()
	f := &pruneFixture{T: t, Now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Denied: map[media.Action]bool{}}
	auth := media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, target media.Target) error {
		// Deny per asset only, so the global grant is tested separately.
		if a != actor || f.Denied[op] && (target.Asset != nil || op == media.ReconcileAction) {
			return media.ErrForbidden
		}
		return nil
	})
	s, pub, priv := setup(t, auth, nil, func(c *media.Config) { c.Clock = func() time.Time { return f.Now } })
	f.Service, f.Pub, f.Priv = s, pub, priv
	return f
}

func TestPruneUnusedPrivateFiles(t *testing.T) {
	f := newPrune(t)
	old := f.Document(user, "one")
	f.Now = f.Now.Add(100 * 24 * time.Hour)
	current := f.Document(user, "two")
	detached := f.Now
	f.Now = f.Now.Add(time.Hour)

	// Uploaded long ago but replaced within the grace period.
	page, e := f.UnusedAssets(ctx, actor, media.UnusedFilter{Before: detached})
	f.Must(e)
	if len(page.Assets) != 0 {
		t.Fatal("grace period starts at upload, not detachment")
	}
	filter := media.UnusedFilter{Before: detached.Add(time.Second)}
	page, e = f.UnusedAssets(ctx, actor, filter)
	f.Must(e)
	if len(page.Assets) != 1 || page.Next != "" || page.Assets[0].Asset.ID != old.ID || page.Assets[0].Origin != user || page.Assets[0].Slot != "documents" || page.Assets[0].Asset.Visibility != media.Private {
		t.Fatalf("%+v", page)
	}
	if !f.Stored(f.Priv, old.Key) {
		t.Fatal("listing removed a file")
	}
	report, e := f.PruneUnused(ctx, actor, filter)
	f.Must(e)
	if report != (media.PruneReport{Examined: 1, Pruned: 1}) {
		t.Fatalf("%+v", report)
	}
	f.Settle()
	if f.Stored(f.Priv, old.Key) || !f.Stored(f.Priv, current.Key) {
		t.Fatal("wrong file removed")
	}
	if _, e = f.ReadAsset(ctx, actor, old.ID); !errors.Is(e, media.ErrNotFound) {
		t.Fatal(e)
	}
	if report, e = f.PruneUnused(ctx, actor, filter); e != nil || report != (media.PruneReport{}) {
		t.Fatal("not repeatable", report, e)
	}
}

func TestPruneUnusedForOneOwner(t *testing.T) {
	f := newPrune(t)
	mine, theirs := f.Document(user, "mine"), f.Document(other, "theirs")
	f.Must(f.DetachOwner(ctx, actor, user))
	f.Must(f.DetachOwner(ctx, actor, other))
	f.Now = f.Now.Add(time.Second)
	report, e := f.PruneUnused(ctx, actor, media.UnusedFilter{Owner: user, Before: f.Now})
	f.Must(e)
	f.Settle()
	if report.Pruned != 1 || f.Stored(f.Priv, mine.Key) || !f.Stored(f.Priv, theirs.Key) {
		t.Fatal("owner filter ignored", report)
	}
}

func TestPruneUnusedKeepsLibraryByDefault(t *testing.T) {
	f := newPrune(t)
	a := uploadLogo(t, f.Service)
	f.Now = f.Now.Add(time.Hour)
	for _, library := range []bool{false, true} {
		report, e := f.PruneUnused(ctx, actor, media.UnusedFilter{Before: f.Now, IncludeLibrary: library})
		f.Must(e)
		f.Settle()
		if f.Stored(f.Pub, a.Key) == library || (report.Pruned == 1) != library {
			t.Fatal(library, report)
		}
	}
}

func TestPruneUnusedPagesPastDeniedAssets(t *testing.T) {
	f := newPrune(t)
	for range 3 {
		f.Document(user, "private")
	}
	f.Must(f.DetachOwner(ctx, actor, user))
	f.Now = f.Now.Add(time.Hour)
	f.Denied[media.DeleteAction] = true
	seen := 0
	filter := media.UnusedFilter{Before: f.Now, Limit: 1}
	for range 4 {
		page, e := f.UnusedAssets(ctx, actor, filter)
		f.Must(e)
		report, e := f.PruneUnused(ctx, actor, filter)
		f.Must(e)
		if len(page.Assets) != 0 || page.Denied != 1 || report.Denied != 1 || report.Pruned != 0 || report.Next != page.Next {
			t.Fatalf("%+v %+v", page, report)
		}
		seen++
		if filter.After = report.Next; filter.After == "" {
			break
		}
	}
	if seen != 3 {
		t.Fatal("pages", seen)
	}
}

func TestPruneRevisions(t *testing.T) {
	f := newPrune(t)
	a := uploadLogo(t, f.Service)
	pin, e := f.Attach(ctx, actor, media.AttachInput{Owner: website, Slot: "logo", AssetID: a.ID, PinRevision: true})
	f.Must(e)
	attach(t, f.Service, invoice, "logo", a.ID)
	revisions := []media.Asset{a}
	var thumbs []string
	generate := func(rev media.Revision) {
		v, e := f.Generate(ctx, actor, a.ID, "thumb", rev)
		f.Must(e)
		thumbs = append(thumbs, v.Key)
	}
	generate(1)
	for rev := media.Revision(1); rev < 4; rev++ {
		f.Now = f.Now.Add(time.Hour)
		next, e := f.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: rev, Filename: "next.png", Body: picture(t)})
		f.Must(e)
		revisions = append(revisions, next)
		generate(rev + 1)
	}
	check := func(want ...bool) {
		t.Helper()
		f.Settle()
		for i, w := range want {
			if f.Stored(f.Pub, revisions[i].Key) != w || f.Stored(f.Pub, thumbs[i]) != w {
				t.Fatalf("revision %d original %t thumbnail %t, want %t", i+1, f.Stored(f.Pub, revisions[i].Key), f.Stored(f.Pub, thumbs[i]), w)
			}
		}
	}
	check(true, true, true, true)
	// Revision 2 was replaced before the bound, revision 3 exactly at it.
	filter := media.RevisionFilter{Before: f.Now, DryRun: true}
	report, e := f.PruneRevisions(ctx, actor, filter)
	f.Must(e)
	if report != (media.PruneReport{Examined: 1, Pruned: 1}) {
		t.Fatalf("%+v", report)
	}
	check(true, true, true, true)
	filter.DryRun = false
	report, e = f.PruneRevisions(ctx, actor, filter)
	f.Must(e)
	if report != (media.PruneReport{Examined: 1, Pruned: 1}) {
		t.Fatalf("%+v", report)
	}
	check(true, false, true, true)
	// The pinned placement still serves its original source and thumbnail.
	for _, label := range []string{"", "thumb"} {
		d, e := f.OpenDownload(ctx, actor, media.DownloadRequest{Owner: website, Slot: "logo", AttachmentID: pin.ID, Label: label})
		f.Must(e)
		f.Must(d.Body.Close())
	}
	f.Must(f.Detach(ctx, actor, website, "logo", pin.ID))
	f.Now = f.Now.Add(time.Hour)
	filter.Before = f.Now
	report, e = f.PruneRevisions(ctx, actor, filter)
	f.Must(e)
	if report.Pruned != 2 {
		t.Fatalf("%+v", report)
	}
	check(false, false, false, true)
	if report, e = f.PruneRevisions(ctx, actor, filter); e != nil || report != (media.PruneReport{}) {
		t.Fatal("not repeatable", report, e)
	}
	// Later deletion still accounts for the retired history.
	f.Must(f.DetachOwner(ctx, actor, invoice))
	f.Must(f.DeleteUnused(ctx, actor, a.ID))
	check(false, false, false, false)
}

func TestPruneRevisionsFilters(t *testing.T) {
	f := newPrune(t)
	var first []media.Asset
	for _, o := range []media.OwnerRef{user, other} {
		a := f.Document(o, "one")
		_, e := f.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Filename: "two.pdf", Body: strings.NewReader("%PDF-1.7\ntwo")})
		f.Must(e)
		first = append(first, a)
	}
	f.Now = f.Now.Add(time.Hour)
	f.Denied[media.PurgeAction] = true
	report, e := f.PruneRevisions(ctx, actor, media.RevisionFilter{Before: f.Now, Limit: 1})
	f.Must(e)
	if report.Denied != 1 || report.Pruned != 0 || report.Next == "" {
		t.Fatalf("%+v", report)
	}
	delete(f.Denied, media.PurgeAction)
	report, e = f.PruneRevisions(ctx, actor, media.RevisionFilter{Owner: user, Before: f.Now})
	f.Must(e)
	f.Settle()
	if report.Pruned != 1 || f.Stored(f.Priv, first[0].Key) || !f.Stored(f.Priv, first[1].Key) {
		t.Fatal("owner filter ignored", report)
	}
}

func TestMaintenanceGuards(t *testing.T) {
	f := newPrune(t)
	valid := f.Now
	run := func(o media.OwnerRef, before time.Time, after media.AssetID, limit int) []error {
		_, a := f.UnusedAssets(ctx, actor, media.UnusedFilter{Owner: o, Before: before, After: after, Limit: limit})
		_, b := f.PruneUnused(ctx, actor, media.UnusedFilter{Owner: o, Before: before, After: after, Limit: limit})
		_, c := f.PruneRevisions(ctx, actor, media.RevisionFilter{Owner: o, Before: before, After: after, Limit: limit})
		return []error{a, b, c}
	}
	expect := func(name string, errs []error, want error) {
		t.Helper()
		for i, e := range errs {
			if !errors.Is(e, want) {
				t.Error(name, i, e)
			}
		}
	}
	expect("valid", run(media.OwnerRef{}, valid, "", 0), nil)
	expect("missing cutoff", run(media.OwnerRef{}, time.Time{}, "", 0), media.ErrInvalid)
	// A half-empty owner must never widen the scope to every owner.
	expect("partial owner", run(media.OwnerRef{Type: "user"}, valid, "", 0), media.ErrInvalid)
	expect("cursor", run(media.OwnerRef{}, valid, "bad", 0), media.ErrInvalid)
	expect("limit", run(media.OwnerRef{}, valid, "", 101), media.ErrInvalid)
	expect("negative", run(media.OwnerRef{}, valid, "", -1), media.ErrInvalid)
	f.Denied[media.ReconcileAction] = true
	expect("grant", run(media.OwnerRef{}, valid, "", 0), media.ErrForbidden)
}

type changingRepo struct {
	media.Repository
	change func()
}

func (r *changingRepo) Read(c context.Context, fn func(media.ReadTx) error) error {
	e := r.Repository.Read(c, fn)
	if change := r.change; change != nil {
		r.change = nil
		change()
	}
	return e
}

// Selection happens before the mutation lock. Later changes must still count.
func TestPruneRechecksSelection(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	repo := &changingRepo{}
	s, _, priv := setup(t, nil, nil, func(c *media.Config) {
		c.Clock = func() time.Time { return now }
		repo.Repository = c.Repo
		c.Repo = repo
	})
	a := uploadPDF(t, s)
	cutoff := now.Add(time.Second)
	filter := media.UnusedFilter{Before: cutoff}
	for name, change := range map[string]func(){
		"attached": func() { attach(t, s, user, "documents", a.ID) },
		"detached": func() { now = cutoff; attach(t, s, user, "documents", a.ID); _ = s.DetachOwner(ctx, actor, user) },
		"relocated": func() {
			_ = repo.Update(ctx, func(tx media.WriteTx) error { b := a.Clone(); b.Origin = other; return tx.SaveAsset(b) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			now = cutoff.Add(-time.Second)
			if e := s.DetachOwner(ctx, actor, user); e != nil {
				t.Fatal(e)
			}
			if e := repo.Update(ctx, func(tx media.WriteTx) error { return tx.SaveAsset(a) }); e != nil {
				t.Fatal(e)
			}
			filter.Owner = user
			repo.change = change
			if r, e := s.PruneUnused(ctx, actor, filter); e != nil || r.Examined != 1 || r.Pruned != 0 {
				t.Fatal(r, e)
			}
		})
	}
	r, e := priv.Open(ctx, a.Key)
	if e != nil {
		t.Fatal(e)
	}
	r.Close()
}
