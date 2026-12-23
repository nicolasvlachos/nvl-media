package placements_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

func editLogo(t *testing.T, s *media.Service, id media.AssetID, name string) media.Summary {
	t.Helper()
	tags := []string{name}
	data := map[string]string{"label": name}
	titles := map[string]media.Translation{"en": {Title: name}}
	filename := name + ".png"
	v, e := s.UpdateMetadata(ctx, actor, id, media.MetadataPatch{Filename: &filename, Tags: &tags, Metadata: &data, Translations: &titles})
	if e != nil {
		t.Fatal(e)
	}
	return v
}

func replaceLogo(t *testing.T, s *media.Service, a media.Asset) {
	t.Helper()
	var b bytes.Buffer
	if e := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 20, 20))); e != nil {
		t.Fatal(e)
	}
	if _, e := s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: a.Revision, Filename: "new.png", Body: &b}); e != nil {
		t.Fatal(e)
	}
}

func TestPinCapturesPresentationAtIssue(t *testing.T) {
	for _, method := range []string{"new", "attach", "replace", "sync"} {
		t.Run(method, func(t *testing.T) {
			s, _, _ := setup(t, nil, nil)
			a := uploadLogo(t, s)
			attach(t, s, website, "logo", a.ID)
			var prior media.Attachment
			if method != "new" {
				prior = attach(t, s, invoice, "logo", a.ID)
			}
			approved := editLogo(t, s, a.ID, "approved")
			in := media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID, PinRevision: true}
			var pin media.Attachment
			var err error
			switch method {
			case "sync":
				rows, e := s.Sync(ctx, actor, invoice, "logo", []media.AttachInput{in})
				if e != nil || len(rows) != 1 {
					t.Fatalf("sync %v %v", rows, e)
				}
				pin = rows[0]
			case "replace":
				pin, err = s.ReplaceSingle(ctx, actor, in)
			default:
				pin, err = s.Attach(ctx, actor, in)
			}
			if err != nil || pin.PinnedRevision != 1 || prior.ID != "" && pin.ID != prior.ID {
				t.Fatalf("pin %+v %v", pin, err)
			}
			editLogo(t, s, a.ID, "summer")
			for i := 0; i < 2; i++ {
				if i == 1 {
					replaceLogo(t, s, a)
				}
				again, e := s.Attach(ctx, actor, in)
				if e != nil || again.ID != pin.ID || again.PinnedRevision != 1 {
					t.Fatalf("replay %+v %v", again, e)
				}
				m, e := s.ListSlotMedia(ctx, actor, invoice, "logo")
				if e != nil || len(m) != 1 {
					t.Fatalf("list %v %v", m, e)
				}
				v := m[0].Asset
				if v.Filename != "approved.png" || v.Revision != 1 || !v.UpdatedAt.Equal(approved.UpdatedAt) || len(v.Presentation.Tags) != 1 || v.Presentation.Tags[0] != "approved" || v.Presentation.Translations["en"].Title != "approved" || v.Presentation.Metadata["label"] != "approved" {
					t.Errorf("presentation drift after %d replacements: %+v", i, v)
				}
				if v.Presentation.Metadata != nil {
					v.Presentation.Metadata["label"] = "changed"
				}
				d, e := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: invoice, Slot: "logo", AttachmentID: pin.ID})
				if e != nil {
					t.Fatal(e)
				}
				b, e := io.ReadAll(d.Body)
				d.Body.Close()
				if e != nil || d.Filename != "approved.png" || !bytes.Equal(b, picture(t).Bytes()) {
					t.Errorf("wrong pinned file %q %v", d.Filename, e)
				}
				live, e := s.ListSlotMedia(ctx, actor, website, "logo")
				if e != nil || len(live) != 1 || live[0].Asset.Presentation.Metadata["label"] != "summer" || live[0].Asset.Revision != media.Revision(i+1) {
					t.Fatalf("dynamic: %+v %v", live, e)
				}
			}
		})
	}
}

func TestPromotePinChecksExistingAttachmentPolicy(t *testing.T) {
	s, _, _ := setup(t, media.AuthorizerFunc(func(_ context.Context, _ media.Actor, op media.Action, tgt media.Target) error {
		if op == media.AttachAction && tgt.Attachment != nil {
			return media.ErrForbidden
		}
		return nil
	}), nil)
	a := uploadLogo(t, s)
	attach(t, s, invoice, "logo", a.ID)
	_, err := s.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID, PinRevision: true})
	if !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("policy ignored: %v", err)
	}
	rows, err := s.ListSlot(ctx, actor, invoice, "logo")
	if err != nil || len(rows) != 1 || rows[0].PinnedRevision != 0 {
		t.Fatal("denied pin persisted")
	}
}

func TestLateConversionForPinnedRevision(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	a := uploadLogo(t, s)
	pin, err := s.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID, PinRevision: true})
	if err != nil {
		t.Fatal(err)
	}
	job, err := s.QueueConversion(ctx, actor, a.ID, "thumb")
	if err != nil {
		t.Fatal(err)
	}
	replaceLogo(t, s, a)
	if _, err = s.Generate(ctx, actor, a.ID, "thumb", 2); err != nil {
		t.Fatal(err)
	}
	r := media.DownloadRequest{Owner: invoice, Slot: "logo", AttachmentID: pin.ID, Label: "thumb"}
	if _, err = s.OpenDownload(ctx, actor, r); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("unexpected fallback %v", err)
	}
	result, err := s.RunNext(ctx, actor)
	if err != nil || result.Job.ID != job.ID || result.Job.State != media.JobSucceeded || result.Job.FailureCode != "" {
		t.Fatalf("late job %+v %v", result, err)
	}
	d, err := s.OpenDownload(ctx, actor, r)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Body.Close()
	cfg, err := png.DecodeConfig(d.Body)
	if err != nil || cfg.Width != 16 || cfg.Height != 8 || d.Revision != 1 || d.Filename != "logo-thumb.png" {
		t.Fatalf("wrong historical thumbnail %+v %v", cfg, err)
	}
	if err = s.Detach(ctx, actor, invoice, "logo", pin.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Generate(ctx, actor, a.ID, "thumb", 1); !errors.Is(err, media.ErrStale) {
		t.Fatalf("unpinned history %v", err)
	}
}

func TestRetryPinnedConversionChecksSourceAndPermission(t *testing.T) {
	now := time.Now()
	deny := false
	s, store, _ := setup(t, media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, tgt media.Target) error {
		if a != actor || op == media.ConvertAction && deny {
			return media.ErrForbidden
		}
		return nil
	}), nil, func(c *media.Config) { c.Clock = func() time.Time { return now } })
	a := uploadLogo(t, s)
	_, err := s.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID, PinRevision: true})
	if err != nil {
		t.Fatal(err)
	}
	job, err := s.QueueConversion(ctx, actor, a.ID, "thumb")
	if err != nil {
		t.Fatal(err)
	}
	replaceLogo(t, s, a)
	if err = store.Delete(ctx, a.Key); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		got, err := s.RunNext(ctx, actor)
		if err != nil || !got.Found || i < 5 && got.Job.State != media.JobPending || i == 5 && got.Job.State != media.JobFailed {
			t.Fatalf("missing historical source, attempt %d: %+v %v", i, got, err)
		}
		now = now.Add(time.Hour)
	}
	if err = store.Put(ctx, a.Key, picture(t), a.Size, a.MIME); err != nil {
		t.Fatal(err)
	}
	deny = true
	if _, err = s.RetryJob(ctx, actor, job.ID); !errors.Is(err, media.ErrForbidden) {
		t.Fatalf("unauthorized retry %v", err)
	}
	deny = false
	if _, err = s.RetryJob(ctx, actor, job.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.RunNext(ctx, actor)
	if err != nil || got.Job.State != media.JobSucceeded || got.Job.FailureCode != "" {
		t.Fatalf("retry %+v %v", got, err)
	}
}

func TestLastPinDetachedDuringConversion(t *testing.T) {
	p := &blockingProcessor{Enter: make(chan struct{}), Release: make(chan struct{})}
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.Processor = p })
	a := uploadLogo(t, s)
	u, err := s.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID, PinRevision: true})
	if err != nil {
		t.Fatal(err)
	}
	replaceLogo(t, s, a)
	done := make(chan error, 1)
	go func() { _, e := s.Generate(ctx, actor, a.ID, "thumb", 1); done <- e }()
	select {
	case <-p.Enter:
	case e := <-done:
		t.Fatalf("historical work was not started: %v", e)
	case <-time.After(5 * time.Second):
		close(p.Release)
		t.Fatal("processor did not start")
	}
	err = s.Detach(ctx, actor, invoice, "logo", u.ID)
	close(p.Release)
	if err != nil {
		t.Fatal(err)
	}
	if e := <-done; !errors.Is(e, media.ErrStale) {
		t.Fatalf("unreferenced version published: %v", e)
	}
}

func TestSlotMediaIsolatesSeveralPinsOfOneAsset(t *testing.T) {
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.Slots["invoice"][0].MaxFiles = 3 })
	a := uploadLogo(t, s)
	for i, name := range []string{"original", "approved", "live"} {
		editLogo(t, s, a.ID, name)
		pin, err := s.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID, Collection: name, Position: i, PinRevision: i < 2})
		if err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			// Caller-owned maps and slices cannot mutate the persisted snapshot.
			pin.Pin.Presentation.Metadata["label"] = "tampered"
			pin.Pin.Presentation.Tags[0] = "tampered"
		}
	}
	replaceLogo(t, s, a)
	for _, rev := range []media.Revision{2, 1} {
		if _, err := s.Generate(ctx, actor, a.ID, "thumb", rev); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.ListSlotMedia(ctx, actor, invoice, "logo")
	if err != nil || len(rows) != 3 {
		t.Fatalf("rows %+v %v", rows, err)
	}
	for i, want := range []string{"original", "approved", "live"} {
		row := rows[i]
		rev := media.Revision(1)
		if i == 2 {
			rev = 2
		}
		if row.Asset.Presentation.Metadata["label"] != want || row.Asset.Presentation.Tags[0] != want || row.Asset.Revision != rev || len(row.Variations) != 1 || row.Variations[0].SourceRevision != rev {
			t.Fatalf("placement %d: %+v", i, row)
		}
	}
	rows[0].Variations[0].Label = "tampered"
	if rows[1].Variations[0].Label != "thumb" {
		t.Fatal("shared variation slices")
	}
}

func TestRetryOfDeletedSourceIsStale(t *testing.T) {
	deny := false
	s, _, _ := setup(t, media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, _ media.Target) error {
		if a != actor || deny && op == media.ConvertAction {
			return media.ErrForbidden
		}
		return nil
	}), nil)
	a := uploadLogo(t, s)
	j, err := s.QueueConversion(ctx, actor, a.ID, "thumb")
	if err != nil {
		t.Fatal(err)
	}
	deny = true
	r, err := s.RunNext(ctx, actor)
	if err != nil || r.Job.State != media.JobFailed {
		t.Fatalf("rejected conversion %+v %v", r, err)
	}
	deny = false
	if err = s.DeleteUnused(ctx, actor, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RetryJob(ctx, actor, j.ID); !errors.Is(err, media.ErrStale) {
		t.Fatalf("expected retired source, got %v", err)
	}
}
