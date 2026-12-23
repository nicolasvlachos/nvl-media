package service_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

func TestEvents(t *testing.T) {
	var events []media.Event
	f := newRebuild(t, true, recipe("thumb", 16))
	broken := false
	f.Config.Processor = failing{&broken}
	f.Config.OnEvent = func(c context.Context, e media.Event) {
		if c.Err() != nil || e.At.IsZero() || e.Actor != actor {
			t.Error("incomplete event", e)
		}
		// The change is already committed and readable inside the handler.
		if e.Kind != media.EventDeleted {
			if a, err := f.ReadAsset(c, actor, e.Asset.ID); err != nil || a.ID != e.Asset.ID {
				t.Error(e.Kind, err)
			}
		}
		events = append(events, e)
		panic("handler failure")
	}
	f.Configure(true, recipe("thumb", 16))
	expect := func(want ...string) {
		t.Helper()
		var got []string
		for _, e := range events {
			got = append(got, fmt.Sprintf("%s %d %s", e.Kind, e.Asset.Revision, e.Label))
		}
		if !slices.Equal(got, want) {
			t.Fatal(got, want)
		}
		events = nil
	}
	u, e := f.For(website).Slot("logo").Upload(ctx, actor, "logo.png", picture(t))
	f.Must(e)
	if first := events[0]; first.Attachment != u.Attachment.ID || first.Owner != website || first.Slot != "logo" || first.Reused {
		t.Fatal(first)
	}
	expect("asset.added 1 ")
	f.Settle()
	expect("conversion.ready 1 thumb")
	// A cached result is not a new conversion.
	_, e = f.Generate(ctx, actor, u.Asset.ID, "thumb", 1)
	f.Must(e)
	expect()
	_, e = f.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "logo.png", Body: picture(t), Deduplicate: true})
	f.Must(e)
	if !events[0].Reused {
		t.Fatal(events)
	}
	expect("asset.added 1 ")
	_, e = f.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: u.Asset.ID, ExpectedRevision: 1, Filename: "logo.png", Body: picture(t)})
	f.Must(e)
	expect("asset.replaced 2 ")
	broken = true
	r, e := f.RunNext(ctx, actor)
	if e != nil || r.Job.State != media.JobFailed {
		t.Fatal(r.Job.State, e)
	}
	expect("conversion.failed 2 thumb")
	broken = false
	f.Configure(true, recipe("thumb", 24), recipe("wide", 32))
	f.Rebuild(media.RebuildFilter{})
	f.Settle()
	expect("conversion.ready 2 thumb", "conversion.ready 2 wide")
	// Rejected operations report nothing.
	if e = f.DeleteUnused(ctx, actor, u.Asset.ID); !errors.Is(e, media.ErrInUse) {
		t.Fatal(e)
	}
	expect()
	f.Must(f.For(website).Slot("logo").Detach(ctx, actor, u.Attachment.ID))
	f.Must(f.DeleteUnused(ctx, actor, u.Asset.ID))
	f.Must(f.DeleteUnused(ctx, actor, u.Asset.ID))
	expect("asset.deleted 2 ")
}

// failing rejects every render while broken is set.
type failing struct{ broken *bool }

func (p failing) Convert(c context.Context, r io.Reader, w io.Writer, v media.Conversion) (int, int, string, error) {
	if *p.broken {
		return 0, 0, "", media.ErrInvalid
	}
	return processor.Image{}.Convert(c, r, w, v)
}

func TestFallbacks(t *testing.T) {
	configure := func(fallbacks map[string]string) media.Config {
		var c media.Config
		_, _, _ = setup(t, nil, nil, func(v *media.Config) { c = *v })
		slot := c.Slots["website"][0]
		slot.Fallbacks = fallbacks
		c.Slots = map[string][]media.Slot{"website": {slot}}
		return c
	}
	for _, bad := range []map[string]string{{"other": "/a.png"}, {"": "javascript:alert(1)"}, {"": "http://example.com/a.png"}, {"": "//example.com/a.png"}, {"": "a.png"}, {"": ""}, {"": `/a"b.png`}, {"": "https://u:p@example.com/a"}} {
		if configure(bad).Validate() == nil {
			t.Error("accepted", bad)
		}
	}
	s, e := media.New(configure(map[string]string{"": "/images/none.png", "thumb": "https://cdn.example.com/thumb.png"}))
	if e != nil {
		t.Fatal(e)
	}
	slot := s.For(website).Slot("logo")
	link := func(_ context.Context, _ media.Actor, r media.DownloadRequest) (string, error) {
		return "/media/" + string(r.AttachmentID) + "/" + r.Label, nil
	}
	expect := func(label, want string) {
		t.Helper()
		if got, e := slot.URL(ctx, actor, label, link); e != nil || got != want {
			t.Fatal(label, got, e)
		}
	}
	expect("", "/images/none.png")
	expect("thumb", "https://cdn.example.com/thumb.png")
	expect("unknown", "/images/none.png")
	d, e := slot.Describe(ctx, actor)
	if e != nil || len(d.FallbackURLs) != 2 {
		t.Fatal(d, e)
	}
	d.FallbackURLs[""] = "changed"
	expect("", "/images/none.png")
	u, e := slot.Upload(ctx, actor, "logo.png", picture(t))
	if e != nil {
		t.Fatal(e)
	}
	expect("", "/media/"+string(u.Attachment.ID)+"/")
	expect("thumb", "https://cdn.example.com/thumb.png")
	if _, e = s.Generate(ctx, actor, u.Asset.ID, "thumb", 1); e != nil {
		t.Fatal(e)
	}
	expect("thumb", "/media/"+string(u.Attachment.ID)+"/thumb")
	if _, e = slot.URL(ctx, media.Actor{Type: "user", ID: "stranger"}, "", link); !errors.Is(e, media.ErrForbidden) {
		t.Fatal(e)
	}
	if _, e = slot.URL(ctx, actor, "", nil); !errors.Is(e, media.ErrInvalid) {
		t.Fatal(e)
	}
	bare, _, _ := setup(t, nil, nil)
	if _, e = bare.For(website).Slot("logo").URL(ctx, actor, "", link); !errors.Is(e, media.ErrNotFound) {
		t.Fatal(e)
	}
}

type formats struct {
	processor.Image
	seen *[]media.ImageFormat
}

func (f formats) CheckFormat(_ context.Context, v media.ImageFormat) error {
	*f.seen = append(*f.seen, v)
	return nil
}

// A placeholder is a JPEG even when no recipe produces one.
func TestDoctorChecksPlaceholderFormat(t *testing.T) {
	var seen []media.ImageFormat
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		c.Processor = formats{seen: &seen}
		slot := c.Slots["website"][0]
		slot.MIMEs, slot.Conversions = []string{"image/png"}, media.Responsive("hero", media.PNG, 80, 16)
		c.Slots = map[string][]media.Slot{"website": {slot}}
	})
	if _, e := s.Doctor(ctx, actor); e != nil || !slices.Contains(seen, media.JPEG) {
		t.Fatal(seen, e)
	}
}
