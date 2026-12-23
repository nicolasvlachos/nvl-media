package laravelmedia_test

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"

	bridge "github.com/nicolasvlachos/nvl-media/adapters/laravel"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

func TestRebuildCommand(t *testing.T) {
	store, e := storage.NewLocal(t.TempDir())
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	must(e)
	defer store.Close()
	worker, owner := media.Actor{Type: "system", ID: "test"}, media.OwnerRef{Type: "user", ID: "test"}
	repo, deny := memory.New(), false
	boot := func(size int) (*media.Service, *laraveltest.Client) {
		s, e := media.New(media.Config{
			Repo: repo, Owners: media.AnyOwner(), Scanner: media.NoScanning(), Processor: processor.Image{},
			Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, _ media.Target) error {
				if a != worker || deny && op == media.ConvertAction {
					return media.ErrForbidden
				}
				return nil
			}),
			Disks: map[string]media.Disk{"disk": {Store: store, AllowPublic: true}},
			Slots: map[string][]media.Slot{"user": {{Name: "photo", Disk: "disk", Visibility: media.Public, MaxBytes: 1 << 20, MIMEs: []string{"image/png"}, AutoConvert: true,
				Conversions: []media.Conversion{{Label: "thumb", MaxWidth: size, MaxHeight: size, Format: media.PNG, Quality: 80}}}}},
		})
		must(e)
		return s, laraveltest.New(t, laravel.Options{Config: laraveltest.Config(), Packages: []laravel.Package{bridge.Configure(bridge.Options{Service: s, WorkerActor: &worker})}})
	}
	old, client := boot(16)
	// More files than one page holds.
	const files = 103
	var b bytes.Buffer
	must(png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 64, 32))))
	for range files {
		_, e = old.For(owner).Slot("photo").Upload(client.Context(), worker, "a.png", bytes.NewReader(b.Bytes()))
		must(e)
	}
	drain := func(s *media.Service) {
		t.Helper()
		for {
			r, e := s.RunNext(client.Context(), worker)
			must(e)
			if !r.Found {
				return
			}
		}
	}
	drain(old)
	client.Command("nvl:media:rebuild").AssertSuccessful().AssertOutputContains("Queued 0 of 103 files; 0 denied, 0 in conflict")

	next, client := boot(24)
	client.Command("nvl:media:rebuild --pretend").AssertSuccessful().AssertOutputContains("Would queue 103 of 103 files; 0 denied, 0 in conflict")
	deny = true
	client.Command("nvl:media:rebuild").AssertFailed().AssertOutputContains("Queued 0 of 103 files; 103 denied")
	deny = false
	client.Command("nvl:media:rebuild --slot=user/photo").AssertSuccessful().AssertOutputContains("Queued 103 of 103 files; 0 denied, 0 in conflict")
	client.Command("nvl:media:rebuild").AssertSuccessful().AssertOutputContains("Queued 0 of 103 files; 0 denied, 0 in conflict")
	drain(next)
	rows, e := next.For(owner).Slot("photo").List(client.Context(), worker)
	must(e)
	for _, v := range rows {
		if len(v.Variations) != 1 || v.Variations[0].Width != 24 {
			t.Fatal(v.Variations)
		}
	}
	client.Command("nvl:media:rebuild").AssertSuccessful().AssertOutputContains("Queued 0 of 103 files")
	client.Command("nvl:media:rebuild --force --pretend").AssertSuccessful().AssertOutputContains("Would queue 103 of 103 files")
	for _, slot := range []string{"photo", "user/", "/photo", "user/none", "a/b/c"} {
		client.Command("nvl:media:rebuild --slot=" + slot).AssertFailed()
	}
}
