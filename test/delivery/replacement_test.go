package delivery_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestPublicationTime(t *testing.T) {
	for _, op := range []string{"replace", "relocate"} {
		for _, when := range []string{"before", "staged"} {
			t.Run(op+"/"+when, func(t *testing.T) {
				var d hookStore
				now := time.Now()
				s, _, _ := setup(t, nil, nil, d.Install, func(c *media.Config) { c.Clock = func() time.Time { return now } })
				a := uploadLogo(t, s)
				now = now.Add(time.Minute)
				var edit media.Summary
				change := func() error {
					now = now.Add(time.Minute)
					tags := []string{"approved"}
					var err error
					edit, err = s.UpdateMetadata(ctx, actor, a.ID, media.MetadataPatch{Tags: &tags})
					return err
				}
				if when == "before" {
					if err := change(); err != nil {
						t.Fatal(err)
					}
				} else {
					d.Hook = change
				}
				var res media.Asset
				var err error
				if op == "replace" {
					res, err = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Body: picture(t), Filename: "new.png"})
				} else {
					res, err = s.Relocate(ctx, actor, media.RelocateInput{AssetID: a.ID, ExpectedRevision: 1, Owner: invoice, Slot: "logo"})
				}
				if err != nil {
					t.Fatal(err)
				}
				cur, err := s.ReadAsset(ctx, actor, a.ID)
				if err != nil || !edit.ID.Valid() || cur.Revision != 2 || len(cur.Presentation.Tags) != 1 || cur.Presentation.Tags[0] != "approved" {
					t.Fatalf("metadata lost: %v", err)
				}
				t.Logf("updated_at minus concurrent edit: %s", cur.UpdatedAt.Sub(edit.UpdatedAt))
				if cur.UpdatedAt.Before(edit.UpdatedAt) || !res.UpdatedAt.Equal(cur.UpdatedAt) {
					t.Fatal("publication moved modification time backwards")
				}
			})
		}
	}
}

func TestHistoricalDelivery(t *testing.T) {
	for _, mode := range []string{"ok", "missing", "truncated", "same-length-change"} {
		for _, reuse := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/reuse-%t", mode, reuse), func(t *testing.T) {
				var d readInterceptor
				s, _, _ := setup(t, nil, nil, d.Install("public"))
				a := uploadLogo(t, s)
				pin, err := s.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID, PinRevision: true})
				if err != nil {
					t.Fatal(err)
				}
				_, err = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Body: picture(t), Filename: "rev2.png"})
				if err != nil {
					t.Fatal(err)
				}
				original := picture(t).Bytes()
				d.Read = func(c context.Context, k string) (io.ReadCloser, error) {
					if k != a.Key || mode == "ok" {
						return d.Store.Open(c, k)
					}
					if mode == "missing" {
						return nil, media.ErrNotFound
					}
					buf := bytes.Clone(original)
					if mode == "truncated" {
						buf = buf[:len(buf)-1]
					} else {
						buf[len(buf)-1] ^= 1
					}
					return io.NopCloser(bytes.NewReader(buf)), nil
				}
				r, err := s.UploadAndReplaceSingle(ctx, actor, media.UploadInput{Owner: invoice, Slot: "logo", Body: picture(t), Filename: "again.png", Deduplicate: reuse}, media.Placement{PinRevision: true})
				if err != nil {
					if !reuse || mode == "ok" || (!errors.Is(err, media.ErrConflict) && !errors.Is(err, media.ErrNotFound)) {
						t.Fatal(err)
					}
					rows, e := s.ListSlot(ctx, actor, invoice, "logo")
					if e != nil || len(rows) != 1 || rows[0].ID != pin.ID {
						t.Fatal("rejected operation changed pin")
					}
					return
				}
				t.Logf("success, returned revision=%d, serves revision=%d, original placement=%t", r.Asset.Revision, r.Attachment.PinnedRevision, r.Attachment.ID == pin.ID)
				body, e := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: invoice, Slot: "logo", AttachmentID: r.Attachment.ID})
				if e != nil {
					t.Fatalf("successful replacement returned unavailable placement: %v", e)
				}
				defer body.Body.Close()
				actual, e := io.ReadAll(body.Body)
				if e != nil || !bytes.Equal(actual, original) {
					t.Fatalf("success but download differs (%d vs %d bytes)", len(actual), len(original))
				}
			})
		}
	}
}

func TestAutoConvertReuse(t *testing.T) {
	for _, prior := range []string{"new", "skipped", "existing", "queued"} {
		for _, skip := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/skip-%v", prior, skip), func(t *testing.T) {
				s, _, _ := setup(t, nil, nil, func(c *media.Config) {
					c.Slots["invoice"][0].AutoConvert = true
					c.Slots["website"][0].AutoConvert = true
				})
				var a media.Asset
				var err error
				if prior != "new" {
					a, err = s.Upload(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "file.png", Body: picture(t), SkipConversions: prior != "queued"})
					if err != nil {
						t.Fatal(err)
					}
					if prior == "existing" {
						if _, err = s.Generate(ctx, actor, a.ID, "thumb", 1); err != nil {
							t.Fatal(err)
						}
					}
				}
				r, err := s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: invoice, Slot: "logo", Body: picture(t), Filename: "again.png", Deduplicate: true, SkipConversions: skip}, media.Placement{})
				if err != nil || prior != "new" && r.Asset.ID != a.ID {
					t.Fatalf("unexpected reuse: %v", err)
				}
				jobs := 0
				for jobs < 3 {
					v, e := s.RunNext(ctx, actor)
					if e != nil {
						t.Fatal(e)
					}
					if !v.Found {
						break
					}
					jobs++
				}
				rows, e := s.ListSlotMedia(ctx, actor, invoice, "logo")
				if e != nil || len(rows) != 1 {
					t.Fatalf("placement missing: %v", e)
				}
				want := !skip || prior == "queued" || prior == "existing"
				t.Logf("jobs=%d variations=%d expected thumbnail=%v", jobs, len(rows[0].Variations), want)
				if jobs > 1 || want != (len(rows[0].Variations) == 1) {
					t.Fatal("unexpected AutoConvert outcome")
				}
			})
		}
	}
}

func TestClockRegression(t *testing.T) {
	now := time.Now()
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.Clock = func() time.Time { return now } })
	a := uploadLogo(t, s)
	now = now.Add(-time.Minute)
	tags := []string{"approved"}
	edit, err := s.UpdateMetadata(ctx, actor, a.ID, media.MetadataPatch{Tags: &tags})
	if err != nil || edit.UpdatedAt.Before(a.UpdatedAt) {
		t.Fatalf("older edit %v", err)
	}
	next, err := s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Body: picture(t), Filename: "r2.png"})
	if err != nil || next.UpdatedAt.Before(edit.UpdatedAt) {
		t.Fatalf("older replacement %v", err)
	}
}

func TestRecheckPinAfterRead(t *testing.T) {
	var d readInterceptor
	s, _, _ := setup(t, nil, nil, d.Install("public"))
	a := uploadLogo(t, s)
	u, err := s.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID, PinRevision: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Body: picture(t), Filename: "r2.png"}); err != nil {
		t.Fatal(err)
	}
	changed := false
	d.Read = func(c context.Context, k string) (io.ReadCloser, error) {
		if k == a.Key {
			changed = true
			if e := s.Detach(c, actor, invoice, "logo", u.ID); e != nil {
				return nil, e
			}
		}
		return d.Store.Open(c, k)
	}
	_, err = s.UploadAndReplaceSingle(ctx, actor, media.UploadInput{Owner: invoice, Slot: "logo", Body: picture(t), Deduplicate: true, Filename: "r3.png"}, media.Placement{PinRevision: true})
	if !changed || !errors.Is(err, media.ErrStale) {
		t.Fatalf("placement changed during read: %v", err)
	}
	rows, err := s.ListSlot(ctx, actor, invoice, "logo")
	if err != nil || len(rows) != 0 {
		t.Fatal("detached pin was recreated")
	}
}
