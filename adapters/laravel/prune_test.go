package laravelmedia_test

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"

	bridge "github.com/nicolasvlachos/nvl-media/adapters/laravel"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

func TestPruneCommand(t *testing.T) {
	store, e := storage.NewLocal(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	worker := media.Actor{Type: "system", ID: "test"}
	owner := media.OwnerRef{Type: "user", ID: "test"}
	// The command measures age with the real clock, so age the files instead.
	now := time.Now().Add(-40 * 24 * time.Hour)
	deny := false
	s, e := media.New(media.Config{
		Clock: func() time.Time { return now }, Repo: memory.New(),
		Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, _ media.Target) error {
			if a != worker || deny && op == media.DeleteAction {
				return media.ErrForbidden
			}
			return nil
		}),
		Owners:  media.OwnerResolverFunc(func(context.Context, media.OwnerRef) error { return nil }),
		Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }),
		Disks:   map[string]media.Disk{"private": {Store: store, AllowPrivate: true, PhysicallyPrivate: true}},
		Slots:   map[string][]media.Slot{"user": {{Name: "docs", Disk: "private", Visibility: media.Private, MaxFiles: 1, MaxBytes: 100, MIMEs: []string{"application/pdf"}}}},
	})
	must(e)
	boot := func(o bridge.Options) *laraveltest.Client {
		o.Service, o.WorkerActor = s, &worker
		return laraveltest.New(t, laravel.Options{Config: laraveltest.Config(), Packages: []laravel.Package{bridge.Configure(o)}})
	}
	off := boot(bridge.Options{ScheduleWorker: true})
	off.Command("schedule:list").AssertSuccessful().AssertOutputMissing("nvl:media:prune")
	off.Command("nvl:media:prune").AssertFailed().AssertErrorOutputContains("retention")
	on := boot(bridge.Options{ScheduleWorker: true, PruneUnusedAfter: 30 * 24 * time.Hour, PruneRevisionsAfter: 30 * 24 * time.Hour})
	on.Command("schedule:list").AssertSuccessful().AssertOutputContains("nvl:media:prune")

	ctx := on.Context()
	body := func(v string) io.Reader { return strings.NewReader("%PDF-1.7\n" + v) }
	upload := func(v string) media.UploadResult {
		t.Helper()
		r, e := s.UploadAndReplaceSingle(ctx, worker, media.UploadInput{Owner: owner, Slot: "docs", Filename: "a.pdf", Body: body(v)}, media.Placement{})
		must(e)
		return r
	}
	replaced := upload("one")
	kept := upload("two")
	_, e = s.ReplaceSource(ctx, worker, media.ReplaceInput{AssetID: kept.Asset.ID, ExpectedRevision: 1, Filename: "b.pdf", Body: body("three")})
	must(e)
	now = time.Now()
	stored := func(key string, want bool) {
		t.Helper()
		r, e := store.Open(ctx, key)
		if e == nil {
			must(r.Close())
		}
		if (e == nil) != want {
			t.Fatal("stored", want, e)
		}
	}

	off.Command("nvl:media:prune --unused=1000h --revisions=1000h --pretend").AssertSuccessful().AssertOutputContains("0 unused files and 0 old versions")
	on.Command("nvl:media:prune --pretend").AssertSuccessful().AssertOutputContains("Would remove 1 unused files and 1 old versions").AssertOutputContains(string(replaced.Asset.ID)).AssertOutputMissing(replaced.Asset.Key)
	stored(replaced.Asset.Key, true)
	deny = true
	on.Command("nvl:media:prune --revisions=0").AssertFailed().AssertOutputContains("1 denied")
	deny = false
	on.Command("nvl:media:prune").AssertSuccessful().AssertOutputContains("Removed 1 unused files and 1 old versions; 0 denied")
	on.Command("nvl:media:drain").AssertSuccessful()
	on.Command("nvl:media:reconcile").AssertSuccessful()
	stored(replaced.Asset.Key, false)
	stored(kept.Asset.Key, false)
	on.Command("nvl:media:prune").AssertSuccessful().AssertOutputContains("Removed 0 unused files and 0 old versions")
	on.Command("nvl:media:prune --unused=-1h").AssertFailed()

	for _, o := range []bridge.Options{{PruneUnusedAfter: -1}, {PruneRevisionsAfter: -1}, {PruneUnusedAfter: time.Hour}} {
		o.Service = s
		if o.PruneUnusedAfter < 0 || o.PruneRevisionsAfter < 0 {
			o.WorkerActor = &worker
		}
		if _, e := laravel.New(laravel.Options{Config: laraveltest.Config(), Packages: []laravel.Package{bridge.Configure(o)}}); e == nil {
			t.Error("accepted invalid retention", o.PruneUnusedAfter, o.PruneRevisionsAfter)
		}
	}
}
