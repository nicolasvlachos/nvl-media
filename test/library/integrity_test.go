package library_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/internal/testkit"
	"github.com/nicolasvlachos/nvl-media/media"
)

// Run a separate committed edit while the operation is between snapshots.
// No sleeps or time-sensitive scheduling assumptions are needed.
func TestRelocateEdits(t *testing.T) {
	for _, field := range []string{"filename", "tags", "both"} {
		t.Run(field, func(t *testing.T) {
			var duringScan func() error
			scan := media.ScannerFunc(func(ctx context.Context, r io.Reader) error {
				if _, err := io.Copy(io.Discard, r); err != nil {
					return err
				}
				if duringScan != nil {
					return duringScan()
				}
				return nil
			})
			s, _, _ := setup(t, nil, scan)
			orig := uploadPDF(t, s)
			name := "amended.pdf"
			tags := []string{"approved"}
			patch := media.MetadataPatch{}
			if field != "tags" {
				patch.Filename = &name
			}
			if field != "filename" {
				patch.Tags = &tags
			}
			var edit media.Summary
			duringScan = func() error {
				var err error
				edit, err = s.UpdateMetadata(ctx, actor, orig.ID, patch)
				return err
			}
			moved, err := s.Relocate(ctx, actor, media.RelocateInput{AssetID: orig.ID, ExpectedRevision: 1, Owner: other, Slot: "documents"})
			if !edit.ID.Valid() {
				t.Fatalf("concurrent edit failed: %v", err)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, e := s.ReadAsset(ctx, actor, orig.ID)
			if e != nil {
				t.Fatal(e)
			}
			t.Logf("edit=%s stored=%s tags=%v revision=%d", edit.Filename, got.Filename, got.Presentation.Tags, got.Revision)
			if got.Filename != edit.Filename || strings.Join(got.Presentation.Tags, ",") != strings.Join(edit.Presentation.Tags, ",") {
				t.Fatal("relocation discarded committed presentation")
			}
			if moved.Filename != got.Filename || moved.Origin != other {
				t.Fatal("inconsistent relocation response")
			}
		})
	}
}

func TestRelocateRenameWithFilenameRule(t *testing.T) {
	var s *media.Service
	var current media.Asset
	var accepted string
	s, _, _ = setup(t, nil, nil, func(c *media.Config) {
		c.Slots["user"][0].Accept = func(c context.Context, info media.FileInfo, _ io.Reader) error {
			accepted = info.Filename
			if current.ID == "" {
				return nil
			}
			name := "renamed.pdf"
			_, err := s.UpdateMetadata(c, actor, current.ID, media.MetadataPatch{Filename: &name})
			return err
		}
	})
	current = uploadPDF(t, s)
	_, err := s.Relocate(ctx, actor, media.RelocateInput{AssetID: current.ID, ExpectedRevision: 1, Owner: other, Slot: "documents"})
	if !errors.Is(err, media.ErrStale) || accepted != current.Filename {
		t.Fatalf("destination accepted a different filename, got %v", err)
	}
	got, err := s.ReadAsset(ctx, actor, current.ID)
	if err != nil || got.Revision != 1 || got.Filename != "renamed.pdf" {
		t.Fatalf("lost original or rename: %v", err)
	}
}

func TestDedupDuringRename(t *testing.T) {
	for _, place := range []string{"asset", "attach", "pin", "http"} {
		t.Run(place, func(t *testing.T) {
			var store readInterceptor
			s, _, _ := setup(t, nil, nil, store.Install("public"))
			a := uploadLogo(t, s)
			renamed := "published.png"
			changed := false
			store.Read = func(c context.Context, k string) (io.ReadCloser, error) {
				if k == a.Key && !changed {
					changed = true
					if _, err := s.UpdateMetadata(c, actor, a.ID, media.MetadataPatch{Filename: &renamed}); err != nil {
						return nil, err
					}
				}
				return store.Store.Open(c, k)
			}
			in := media.UploadInput{Owner: invoice, Slot: "logo", Filename: "again.png", Body: picture(t), Deduplicate: true}
			var res media.UploadResult
			var err error
			if place == "http" {
				r := httptest.NewRequest("POST", "/owners/invoice/"+invoice.ID+"/slots/logo/uploads?filename=again.png&deduplicate=true&pin_revision=true", in.Body)
				w := serveRequest(t, formAPI(t, s), r, 201)
				got := testkit.ParseResponse[struct {
					Asset      media.Summary
					Attachment responseAttachment
				}](t, w)
				if !changed || got.Asset.ID != a.ID || got.Asset.Filename != renamed || got.Attachment.PinnedRevision != a.Revision {
					t.Fatalf("stale upload response: %s", w.Body)
				}
				return
			}
			if place == "asset" {
				res.Asset, err = s.Upload(ctx, actor, in)
			} else {
				res, err = s.UploadAndAttach(ctx, actor, in, media.Placement{PinRevision: place == "pin"})
			}
			if err != nil {
				t.Fatal(err)
			}
			if !changed || res.Asset.ID != a.ID {
				t.Fatal("fixture did not reuse the candidate")
			}
			current, e := s.ReadAsset(ctx, actor, a.ID)
			if e != nil {
				t.Fatal(e)
			}
			if place == "pin" && (res.Attachment.Pin == nil || res.Attachment.Pin.Filename != renamed) {
				t.Fatal("pin missed committed edit")
			}
			if current.Filename != renamed || res.Asset.Filename != current.Filename {
				t.Fatalf("response=%s committed=%s", res.Asset.Filename, current.Filename)
			}
		})
	}
}

func TestCopyIntegrity(t *testing.T) {
	for _, mode := range []string{"intact", "same-length-change", "shorter", "longer", "caller-checksum"} {
		t.Run(mode, func(t *testing.T) {
			var store readInterceptor
			s, _, _ := setup(t, nil, nil, store.Install("private"))
			a := uploadPDF(t, s)
			u := attach(t, s, user, "documents", a.ID)
			dest := media.UploadInput{Owner: other, Slot: "documents"}
			if mode == "caller-checksum" {
				dest.ExpectedSHA256 = a.SHA256
			}
			store.Read = func(c context.Context, k string) (io.ReadCloser, error) {
				if k != a.Key || mode == "intact" {
					return store.Store.Open(c, k)
				}
				changed := "%PDF-1.7\nchanged\n"
				if int64(len(changed)) != a.Size {
					return nil, errors.New("fixture length mismatch")
				}
				if mode == "shorter" {
					changed = changed[:len(changed)-2]
				}
				if mode == "longer" {
					changed += "extra"
				}
				return io.NopCloser(strings.NewReader(changed)), nil
			}
			output, err := s.Copy(ctx, actor, media.DownloadRequest{Owner: user, Slot: "documents", AttachmentID: u.ID}, dest, &media.Placement{})
			rows, e := s.ListSlot(ctx, actor, other, "documents")
			if e != nil {
				t.Fatal(e)
			}
			t.Logf("err=%v destination rows=%d source size=%d copy size=%d equal digest=%t", err, len(rows), a.Size, output.Asset.Size, output.Asset.SHA256 == a.SHA256)
			if mode == "intact" {
				if err != nil || len(rows) != 1 || output.Asset.SHA256 != a.SHA256 {
					t.Fatal("intact copy failed")
				}
				return
			}
			if err == nil || len(rows) != 0 {
				t.Fatal("changed original published as new copy")
			}
		})
	}
}

func TestCopyPinnedSourceAndVariation(t *testing.T) {
	for _, mode := range []string{"original", "pinned-drift", "variation", "short-variation", "wrong-size", "wrong-digest"} {
		t.Run(mode, func(t *testing.T) {
			var store readInterceptor
			s, _, _ := setup(t, nil, nil, store.Install("public"))
			a := uploadLogo(t, s)
			u, err := s.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID, PinRevision: true})
			if err != nil {
				t.Fatal(err)
			}
			v, err := s.Generate(ctx, actor, a.ID, "thumb", 1)
			if err != nil {
				t.Fatal(err)
			}
			var fresh bytes.Buffer
			if err = png.Encode(&fresh, image.NewRGBA(image.Rect(0, 0, 40, 30))); err != nil {
				t.Fatal(err)
			}
			_, err = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Body: bytes.NewReader(fresh.Bytes()), Filename: "new.png"})
			if err != nil {
				t.Fatal(err)
			}
			source := media.DownloadRequest{Owner: invoice, Slot: "logo", AttachmentID: u.ID}
			target := media.UploadInput{Owner: website, Slot: "logo"}
			if mode == "variation" || mode == "short-variation" {
				source.Label = "thumb"
			}
			if mode == "wrong-size" {
				target.ExpectedSize = a.Size + 1
			}
			if mode == "wrong-digest" {
				target.ExpectedSHA256 = strings.Repeat("0", 64)
			}
			store.Read = func(c context.Context, key string) (io.ReadCloser, error) {
				if mode == "pinned-drift" && key == a.Key {
					return io.NopCloser(bytes.NewReader(fresh.Bytes())), nil
				}
				if mode == "short-variation" && key == v.Key {
					r, e := store.Store.Open(c, key)
					if e != nil {
						return nil, e
					}
					defer r.Close()
					buf, e := io.ReadAll(io.LimitReader(r, v.Size-1))
					return io.NopCloser(bytes.NewReader(buf)), e
				}
				return store.Store.Open(c, key)
			}
			res, err := s.Copy(ctx, actor, source, target, &media.Placement{})
			switch mode {
			case "original":
				if err != nil || res.Asset.SHA256 != a.SHA256 || res.Asset.Filename != a.Filename {
					t.Fatalf("historical copy: %v", err)
				}
			case "variation":
				if err != nil || res.Asset.Size != v.Size || res.Asset.SHA256 == a.SHA256 {
					t.Fatalf("thumbnail copy: %v", err)
				}
			default:
				if !errors.Is(err, media.ErrConflict) {
					t.Fatalf("expected copy conflict, got %v", err)
				}
				rows, e := s.ListSlot(ctx, actor, website, "logo")
				if e != nil || len(rows) != 0 {
					t.Fatal("failed copy published an attachment")
				}
			}
		})
	}
}

func TestPinnedReplacement(t *testing.T) {
	for _, dedup := range []bool{false, true} {
		t.Run(fmt.Sprintf("dedup-%v", dedup), func(t *testing.T) {
			s, _, _ := setup(t, nil, nil)
			orig := uploadLogo(t, s)
			pin, e := s.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: orig.ID, PinRevision: true})
			if e != nil {
				t.Fatal(e)
			}
			var b bytes.Buffer
			if e = png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 40, 30))); e != nil {
				t.Fatal(e)
			}
			fresh, e := s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: orig.ID, ExpectedRevision: 1, Filename: "current.png", Body: bytes.NewReader(b.Bytes())})
			if e != nil {
				t.Fatal(e)
			}
			res, e := s.UploadAndReplaceSingle(ctx, actor, media.UploadInput{Owner: invoice, Slot: "logo", Filename: "current.png", Body: bytes.NewReader(b.Bytes()), Deduplicate: dedup}, media.Placement{PinRevision: true})
			if dedup {
				if !errors.Is(e, media.ErrConflict) {
					t.Fatalf("expected immutable pin conflict, got %v", e)
				}
				rows, err := s.ListSlotMedia(ctx, actor, invoice, "logo")
				if err != nil || len(rows) != 1 || rows[0].Attachment.ID != pin.ID || rows[0].Asset.Revision != 1 {
					t.Fatalf("original pin changed after rejected replacement: %v", err)
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			d, e := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: invoice, Slot: "logo", AttachmentID: res.Attachment.ID})
			if e != nil {
				t.Fatal(e)
			}
			defer d.Body.Close()
			data, e := io.ReadAll(d.Body)
			if e != nil {
				t.Fatal(e)
			}
			t.Logf("original pin retained=%v, requested revision=%d, response revision=%d, download revision=%d", pin.ID == res.Attachment.ID, fresh.Revision, res.Asset.Revision, d.Revision)
			if !bytes.Equal(data, b.Bytes()) {
				t.Fatal("replacement reported success but the attachment serves different bytes")
			}
		})
	}
}

func TestDedupPinnedIdenticalBytes(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	a := uploadLogo(t, s)
	pin, err := s.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID, PinRevision: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Body: picture(t), Filename: "reissued.png"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.UploadAndReplaceSingle(ctx, actor, media.UploadInput{Owner: invoice, Slot: "logo", Body: picture(t), Filename: "again.png", Deduplicate: true}, media.Placement{PinRevision: true})
	if err != nil || res.Attachment.ID != pin.ID || res.Attachment.PinnedRevision != 1 || res.Asset.Revision != 2 {
		t.Fatalf("identical upload changed the pin: %+v %v", res.Attachment, err)
	}
	d, err := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: invoice, Slot: "logo", AttachmentID: pin.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Body.Close()
	data, err := io.ReadAll(d.Body)
	if err != nil || d.Revision != 1 || !bytes.Equal(data, picture(t).Bytes()) {
		t.Fatalf("unexpected pinned data: %v", err)
	}
}
