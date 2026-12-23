package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestOwnerHandle(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	slot := s.For(website).Slot("logo")
	a, err := slot.Upload(ctx, actor, "a.png", picture(t))
	if err != nil {
		t.Fatal(err)
	}
	b, err := slot.Replace(ctx, actor, "b.png", picture(t))
	if err != nil || b.Asset.ID == a.Asset.ID {
		t.Fatal(err)
	}
	if _, err = s.ReadAsset(ctx, actor, a.Asset.ID); err != nil {
		t.Fatal(err)
	}
	link := s.For(invoice).Slot("logo")
	pin, err := link.Attach(ctx, actor, a.Asset.ID, media.Placement{PinRevision: true})
	if err != nil || pin.PinnedRevision != 1 {
		t.Fatal(err)
	}
	rows, err := link.List(ctx, actor)
	if err != nil || len(rows) != 1 || rows[0].Asset.ID != a.Asset.ID {
		t.Fatal(err)
	}
	if err = link.Detach(ctx, actor, pin.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = slot.List(ctx, media.Actor{}); !errors.Is(err, media.ErrForbidden) {
		t.Fatal(err)
	}
	var empty *media.OwnerRef
	if _, err = s.For(empty).Slot("logo").List(ctx, actor); !errors.Is(err, media.ErrInvalid) {
		t.Fatal(err)
	}
}

func TestScopedLibrary(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	origins := []media.OwnerRef{website}
	a, err := s.For(website).Slot("logo").Upload(ctx, actor, "Logo.png", picture(t))
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.For(invoice).Slot("logo").Upload(ctx, actor, "Logo.png", picture(t))
	if err != nil {
		t.Fatal(err)
	}
	tags := []string{"brand"}
	if _, err = s.UpdateMetadata(ctx, actor, a.Asset.ID, media.MetadataPatch{Tags: &tags}); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		f media.LibraryFilter
		n int
	}{
		{media.LibraryFilter{}, 1}, {media.LibraryFilter{Text: "log", MIME: "image/png", Tag: "brand", Order: "name"}, 1},
		{media.LibraryFilter{Text: "%"}, 0}, {media.LibraryFilter{Tag: "other"}, 0}, {media.LibraryFilter{Unused: true}, 0},
		{media.LibraryFilter{Before: time.Unix(1, 0)}, 0}, {media.LibraryFilter{Order: media.LibraryNewest}, 1},
	} {
		t.Run(string(rune('A'+i)), func(t *testing.T) {
			r, e := s.SearchLibrary(ctx, actor, origins, tc.f)
			if e != nil || len(r.Items) != tc.n || tc.n == 1 && r.Items[0].Asset.ID != a.Asset.ID {
				t.Fatal(r, e)
			}
		})
	}
	for _, f := range []media.LibraryFilter{{Order: "bogus"}, {Limit: 101}, {After: "bad"}, {From: time.Now(), Before: time.Now().Add(-time.Hour)}} {
		if _, e := s.SearchLibrary(ctx, actor, origins, f); !errors.Is(e, media.ErrInvalid) {
			t.Fatal(f, e)
		}
	}
	if _, e := s.SearchLibrary(ctx, actor, nil, media.LibraryFilter{}); !errors.Is(e, media.ErrForbidden) {
		t.Fatal(e)
	}
}
func TestConversionVisibility(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	slot := s.For(website).Slot("logo")
	a, err := slot.Upload(ctx, actor, "logo.png", picture(t))
	if err != nil {
		t.Fatal(err)
	}
	job, err := s.QueueConversion(ctx, actor, a.Asset.ID, "thumb")
	if err != nil {
		t.Fatal(err)
	}
	read := func(want media.ConversionState) {
		t.Helper()
		info, e := slot.Conversion(ctx, actor, a.Attachment.ID, job.ID)
		if e != nil || info.State != want || info.Label != "thumb" {
			t.Fatal(info, e)
		}
	}
	read(media.ConversionPending)
	if _, e := s.For(invoice).Slot("logo").Conversion(ctx, actor, a.Attachment.ID, job.ID); !errors.Is(e, media.ErrNotFound) {
		t.Fatal(e)
	}
	if _, e := s.RunNext(ctx, actor); e != nil {
		t.Fatal(e)
	}
	read(media.ConversionReady)
	if _, e := s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.Asset.ID, ExpectedRevision: 1, Filename: "r2.png", Body: picture(t)}); e != nil {
		t.Fatal(e)
	}
	read(media.ConversionObsolete)
}
func TestLibraryAdmission(t *testing.T) {
	for _, block := range []media.Action{media.LibraryAction, media.ViewAction, media.UsagesAction} {
		t.Run(string(block), func(t *testing.T) {
			s, _, _ := setup(t, media.AuthorizerFunc(func(_ context.Context, _ media.Actor, op media.Action, _ media.Target) error {
				if op == block {
					return media.ErrForbidden
				}
				return nil
			}), nil)
			if _, e := s.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "a.png", Body: picture(t)}); e != nil {
				t.Fatal(e)
			}
			r, e := s.SearchLibrary(ctx, actor, []media.OwnerRef{website}, media.LibraryFilter{Unused: true})
			if !errors.Is(e, media.ErrForbidden) || len(r.Items) != 0 {
				t.Fatal(e, r)
			}
		})
	}
}
func TestConversionProgressPolicy(t *testing.T) {
	var repo media.Repository
	deny := false
	s, _, _ := setup(t, media.AuthorizerFunc(func(_ context.Context, _ media.Actor, op media.Action, scope media.Target) error {
		if op == media.WorkerAction || deny && op == media.ViewAction && scope.Asset != nil {
			return media.ErrForbidden
		}
		return nil
	}), nil, func(c *media.Config) { repo = c.Repo })
	slot := s.For(website).Slot("logo")
	one, err := slot.Upload(ctx, actor, "hero.png", picture(t))
	if err != nil {
		t.Fatal(err)
	}
	job, err := s.QueueConversion(ctx, actor, one.Asset.ID, "thumb")
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		state media.JobState
		label media.ConversionState
		want  error
	}{
		{media.JobRunning, media.ConversionProcessing, nil}, {media.JobFailed, media.ConversionFailed, nil}, {media.JobSucceeded, "", media.ErrConflict},
	} {
		t.Run(string(step.state), func(t *testing.T) {
			job.State = step.state
			if e := repo.Update(ctx, func(tx media.WriteTx) error { return tx.SaveJob(job) }); e != nil {
				t.Fatal(e)
			}
			result, e := slot.Conversion(ctx, actor, one.Attachment.ID, job.ID)
			if !errors.Is(e, step.want) || result.State != step.label {
				t.Fatal(result, e)
			}
		})
	}
	deny = true
	if _, e := slot.Conversion(ctx, actor, one.Attachment.ID, job.ID); !errors.Is(e, media.ErrForbidden) {
		t.Fatal(e)
	}
	deny = false
	second, e := s.For(invoice).Slot("logo").Upload(ctx, actor, "other.png", picture(t))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.For(invoice).Slot("logo").Conversion(ctx, actor, second.Attachment.ID, job.ID); !errors.Is(e, media.ErrNotFound) {
		t.Fatal(e)
	}
}

func TestLibraryBoundaries(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	for i, o := range []media.OwnerRef{website, website, invoice} {
		if _, e := s.Upload(ctx, actor, media.UploadInput{Owner: o, Slot: "logo", Filename: []string{"z.png", "b.png", "a.png"}[i], Body: picture(t)}); e != nil {
			t.Fatal(e)
		}
	}
	search := func(o []media.OwnerRef, after media.LibraryCursor) (media.LibraryPage, error) {
		return s.SearchLibrary(ctx, actor, o, media.LibraryFilter{Order: media.LibraryByName, Limit: 1, After: after})
	}
	origins := []media.OwnerRef{website}
	a, e := search(origins, "")
	if e != nil || len(a.Items) != 1 || a.Items[0].Asset.Filename != "b.png" || a.Next == "" {
		t.Fatal(a, e)
	}
	b, e := search(origins, a.Next)
	if e != nil || len(b.Items) != 1 || b.Items[0].Asset.Filename != "z.png" || b.Next != "" {
		t.Fatal(b, e)
	}
	// The position holds no asset from another tenant, only this scope's rows.
	if c, e := search([]media.OwnerRef{invoice}, a.Next); e != nil || len(c.Items) != 0 {
		t.Fatal(c, e)
	}
	if _, e = search(make([]media.OwnerRef, 257), ""); !errors.Is(e, media.ErrInvalid) {
		t.Fatal(e)
	}
	if _, e = search([]media.OwnerRef{{Type: "team", ID: "unknown"}}, ""); !errors.Is(e, media.ErrNotFound) {
		t.Fatal(e)
	}
	if _, e = search([]media.OwnerRef{{}}, ""); !errors.Is(e, media.ErrInvalid) {
		t.Fatal(e)
	}
}
