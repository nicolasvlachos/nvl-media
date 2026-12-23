package service_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
)

func TestAtomicUploadAndAttachRecovery(t *testing.T) {
	now := time.Now()
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		c.Clock = func() time.Time { return now }
		c.StageTTL = time.Second
		c.WorkLease = time.Second
	})
	first, e := s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "logo.png", Body: picture(t)}, media.Placement{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "second.png", Body: picture(t)}, media.Placement{}); !errors.Is(e, media.ErrLimit) {
		t.Fatal(e)
	}
	page, e := s.Catalog(ctx, actor, "", 10)
	if e != nil || len(page.Assets) != 1 || page.Assets[0].ID != first.Asset.ID {
		t.Fatalf("bad publication: %+v %v", page, e)
	}
	now = now.Add(2 * time.Second)
	report, e := s.Reconcile(ctx, actor, 20)
	if e != nil || report.Removed != 1 || report.Failed != 0 {
		t.Fatalf("reconcile %+v %v", report, e)
	}
}
func TestPinnedRevisionsAndSignedDelivery(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	a := uploadLogo(t, s)
	pin, e := s.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID, PinRevision: true})
	if e != nil {
		t.Fatal(e)
	}
	w := attach(t, s, website, "logo", a.ID)
	signer, e := media.NewLinkSigner(s, bytes.Repeat([]byte{7}, 32), "/signed", time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	req := media.DownloadRequest{Owner: website, Slot: "logo", AttachmentID: w.ID}
	link, e := signer.Issue(ctx, actor, req, time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	u, _ := url.Parse(link)
	grant := u.Query().Get("grant")
	result, e := s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: a.Revision, Filename: "new.png", Body: picture(t)})
	if e != nil || result.Revision != 2 {
		t.Fatalf("replace: %+v %v", result, e)
	}
	if _, e = signer.Open(ctx, grant); !errors.Is(e, media.ErrStale) {
		t.Fatalf("old signed grant accepted: %v", e)
	}
	d, e := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: invoice, Slot: "logo", AttachmentID: pin.ID})
	if e != nil {
		t.Fatal(e)
	}
	d.Body.Close()
	if d.Revision != 1 || d.Filename != "logo.png" {
		t.Fatalf("historical revision drift: %+v", d)
	}
	d, e = s.OpenDownload(ctx, actor, req)
	if e != nil {
		t.Fatal(e)
	}
	d.Body.Close()
	if d.Revision != 2 {
		t.Fatal("dynamic placement did not follow replacement")
	}
}
func TestMetadataAndDeduplication(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	a := uploadLogo(t, s)
	tags := []string{"brand"}
	data := map[string]string{"source": "test"}
	title := map[string]media.Translation{"en": {Title: "Company logo"}}
	out, e := s.UpdateMetadata(ctx, actor, a.ID, media.MetadataPatch{Tags: &tags, Metadata: &data, Translations: &title})
	if e != nil {
		t.Fatal(e)
	}
	data["source"] = "mutated"
	out.Presentation.Metadata["source"] = "mutated too"
	read, e := s.ReadAsset(ctx, actor, a.ID)
	if e != nil || read.Presentation.Metadata["source"] != "test" || read.Presentation.Translations["en"].Title != "Company logo" {
		t.Fatalf("metadata alias: %+v %v", read, e)
	}
	b, e := s.Upload(ctx, actor, media.UploadInput{Owner: invoice, Slot: "logo", Filename: "same.png", Body: picture(t), Deduplicate: true})
	if e != nil || b.ID != a.ID {
		t.Fatalf("dedup: %+v %v", b, e)
	}
}
func TestDurableWorker(t *testing.T) {
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		sl := c.Slots["website"]
		sl[0].AutoConvert = true
		c.Slots["website"] = sl
	})
	a := uploadLogo(t, s)
	attach(t, s, website, "logo", a.ID)
	out, e := s.RunNext(ctx, actor)
	if e != nil || !out.Found || out.Job.State != media.JobSucceeded {
		t.Fatalf("worker %+v %v", out, e)
	}
	d, e := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: website, Slot: "logo", AssetID: a.ID, Label: "thumb"})
	if e != nil {
		t.Fatal(e)
	}
	d.Body.Close()
	next, e := s.RunNext(ctx, actor)
	if e != nil || next.Found {
		t.Fatalf("expected empty queue: %+v %v", next, e)
	}
}
func TestMultipartCompletionAndReplay(t *testing.T) {
	s, _, _ := setup(t, nil, nil, func(c *media.Config) { c.StagingDisk = "private" })
	body := "%PDF-1.7\nchunked document\n"
	hash := sha256.Sum256([]byte(body))
	digest := hex.EncodeToString(hash[:])
	session, e := s.BeginMultipart(ctx, actor, media.BeginUpload{Owner: user, Slot: "documents", Filename: "test.pdf", Size: int64(len(body)), PartSize: 64 << 10, SHA256: digest, TTL: time.Hour})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.PutPart(ctx, actor, session.ID, 1, digest, strings.NewReader("wrong")); !errors.Is(e, media.ErrConflict) {
		t.Fatal(e)
	}
	if _, e = s.PutPart(ctx, actor, session.ID, 1, digest, strings.NewReader(body)); e != nil {
		t.Fatal(e)
	}
	if _, e = s.PutPart(ctx, actor, session.ID, 1, digest, strings.NewReader(body)); e != nil {
		t.Fatal(e)
	}
	if _, e = s.PutPart(ctx, actor, session.ID, 1, digest, strings.NewReader("wrong replay body")); !errors.Is(e, media.ErrConflict) {
		t.Fatalf("unverified replay: %v", e)
	}
	place := media.Placement{Collection: "documents", PinRevision: true}
	out, e := s.CompleteMultipart(ctx, actor, session.ID, &place)
	if e != nil {
		t.Fatal(e)
	}
	replay, e := s.CompleteMultipart(ctx, actor, session.ID, &place)
	if e != nil || replay.Asset.ID != out.Asset.ID || replay.Attachment.ID != out.Attachment.ID {
		t.Fatalf("bad replay %+v %v", replay, e)
	}
	if _, e = s.CompleteMultipart(ctx, actor, session.ID, nil); !errors.Is(e, media.ErrConflict) {
		t.Fatalf("changed replay accepted %v", e)
	}
	read, e := s.OpenDownload(ctx, actor, media.DownloadRequest{Owner: user, Slot: "documents", AttachmentID: out.Attachment.ID})
	if e != nil {
		t.Fatal(e)
	}
	got, e := io.ReadAll(read.Body)
	read.Body.Close()
	if e != nil || string(got) != body {
		t.Fatalf("wrong bytes %q %v", got, e)
	}
}
func TestSignedHTTPDelivery(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	a := uploadPDF(t, s)
	u := attach(t, s, user, "documents", a.ID)
	signer, e := media.NewLinkSigner(s, bytes.Repeat([]byte("k"), 32), "/download", time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	link, e := signer.Issue(ctx, actor, media.DownloadRequest{Owner: user, Slot: "documents", AttachmentID: u.ID}, time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	h := httpmedia.Handler(httpmedia.Options{Service: s, Signer: signer, Actor: func(*http.Request) (media.Actor, error) { return media.Actor{}, media.ErrForbidden }})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", link, nil))
	if w.Code != 200 || w.Header().Get("Cache-Control") != "private, no-store" || !strings.HasPrefix(w.Body.String(), "%PDF") {
		t.Fatalf("response %d %q", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", link+"x", nil))
	if w.Code != 404 {
		t.Fatalf("tamper status %d", w.Code)
	}
	if e = s.Detach(ctx, actor, user, "documents", u.ID); e != nil {
		t.Fatal(e)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", link, nil))
	if w.Code != 404 {
		t.Fatalf("revoked placement %d", w.Code)
	}
}
func TestDeniedAtomicPlacementKeepsNoAsset(t *testing.T) {
	s, _, _ := setup(t, media.AuthorizerFunc(func(_ context.Context, _ media.Actor, op media.Action, _ media.Target) error {
		if op == media.AttachAction {
			return media.ErrForbidden
		}
		return nil
	}), nil)
	if _, e := s.UploadAndAttach(ctx, actor, media.UploadInput{Owner: website, Slot: "logo", Filename: "logo.png", Body: picture(t)}, media.Placement{}); !errors.Is(e, media.ErrForbidden) {
		t.Fatal(e)
	}
	page, e := s.Catalog(ctx, actor, "", 10)
	if e != nil || len(page.Assets) != 0 {
		t.Fatalf("asset escaped rollback %+v %v", page, e)
	}
}

func TestLocalPublicDeliveryAndRange(t *testing.T) {
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		disk := c.Disks["public"]
		disk.AllowAnonymousRead = true
		c.Disks["public"] = disk
	})
	a := uploadLogo(t, s)
	u := attach(t, s, website, "logo", a.ID)
	req := media.DownloadRequest{Owner: website, Slot: "logo", AttachmentID: u.ID, Label: "thumb"}
	if _, e := s.Generate(ctx, actor, a.ID, "thumb", a.Revision); e != nil {
		t.Fatal(e)
	}
	d, e := s.OpenPublicDownload(ctx, req)
	if e != nil {
		t.Fatal(e)
	}
	d.Body.Close()
	handler := httpmedia.Handler(httpmedia.Options{Service: s, PublicOnly: true, InlineImages: true})
	link := "/media?owner_type=website&owner_id=home&slot=logo&attachment=" + string(u.ID) + "&variation=thumb"
	r := httptest.NewRequest(http.MethodGet, link, nil)
	r.Header.Set("Range", "bytes=0-7")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusPartialContent || w.Body.Len() != 8 || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "inline") {
		t.Fatalf("range response %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	if w.Header().Get("ETag") == "" {
		t.Fatal("missing ETag")
	}
	r = httptest.NewRequest(http.MethodHead, link, nil)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != 200 || w.Body.Len() != 0 {
		t.Fatal(w.Code)
	}
	private := uploadPDF(t, s)
	p := attach(t, s, user, "documents", private.ID)
	if _, e = s.OpenPublicDownload(ctx, media.DownloadRequest{Owner: user, Slot: "documents", AttachmentID: p.ID}); !errors.Is(e, media.ErrNotFound) {
		t.Fatalf("private publicly served: %v", e)
	}
	if e = s.Detach(ctx, actor, website, "logo", u.ID); e != nil {
		t.Fatal(e)
	}
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, link, nil))
	if w.Code != 404 {
		t.Fatalf("detached public media: %d", w.Code)
	}
}

func TestScopedPlacedMediaWithHistoricalVariation(t *testing.T) {
	policy := media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, x media.Target) error {
		if a == actor {
			return nil
		}
		if a.ID == "invoice-reader" && op == media.ViewAction && x.Owner == invoice {
			return nil
		}
		return media.ErrForbidden
	})
	s, _, _ := setup(t, policy, nil)
	a := uploadLogo(t, s)
	if _, e := s.Generate(ctx, actor, a.ID, "thumb", a.Revision); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID, PinRevision: true}); e != nil {
		t.Fatal(e)
	}
	if _, e := s.ReplaceSource(ctx, actor, media.ReplaceInput{AssetID: a.ID, ExpectedRevision: 1, Filename: "latest.png", Body: picture(t)}); e != nil {
		t.Fatal(e)
	}
	reader := media.Actor{Type: "user", ID: "invoice-reader"}
	if _, e := s.ReadAsset(ctx, reader, a.ID); !errors.Is(e, media.ErrForbidden) {
		t.Fatal(e)
	}
	v, e := s.ListSlotMedia(ctx, reader, invoice, "logo")
	if e != nil || len(v) != 1 || v[0].Asset.Revision != 1 || v[0].Asset.Filename != "logo.png" || len(v[0].Variations) != 1 {
		t.Fatalf("scope/pin: %+v %v", v, e)
	}
}

func TestLocalModelPathsCopyRelocationAndCleanup(t *testing.T) {
	s, _, priv := setup(t, nil, nil, func(c *media.Config) { docs := c.Slots["user"]; docs[0].MaxFiles = 2; c.Slots["user"] = docs })
	a := uploadPDF(t, s)
	if !strings.HasPrefix(a.Key, "user/"+user.ID+"/documents/") {
		t.Fatalf("unexpected key %s", a.Key)
	}
	u := attach(t, s, user, "documents", a.ID)
	if _, e := s.Relocate(ctx, actor, media.RelocateInput{AssetID: a.ID, ExpectedRevision: 1, Owner: other, Slot: "documents"}); !errors.Is(e, media.ErrInUse) {
		t.Fatalf("in-use relocation: %v", e)
	}
	c, e := s.Copy(ctx, actor, media.DownloadRequest{Owner: user, Slot: "documents", AttachmentID: u.ID}, media.UploadInput{Owner: other, Slot: "documents"}, &media.Placement{})
	if e != nil || c.Asset.ID == a.ID || !strings.HasPrefix(c.Asset.Key, "user/other/documents/") {
		t.Fatalf("copy %+v %v", c, e)
	}
	if e = s.Detach(ctx, actor, user, "documents", u.ID); e != nil {
		t.Fatal(e)
	}
	next, e := s.Relocate(ctx, actor, media.RelocateInput{AssetID: a.ID, ExpectedRevision: 1, Owner: other, Slot: "documents"})
	if e != nil || next.ID != a.ID || next.Revision != 2 || !strings.HasPrefix(next.Key, "user/other/documents/") {
		t.Fatalf("relocate %+v %v", next, e)
	}
	if _, e = s.Reconcile(ctx, actor, 100); e != nil {
		t.Fatal(e)
	}
	if _, e = priv.Open(ctx, a.Key); !errors.Is(e, media.ErrNotFound) {
		t.Fatalf("old key still present: %v", e)
	}
	attach(t, s, other, "documents", next.ID)
}

func TestPrivateToPublicRequiresExplicitPublish(t *testing.T) {
	auth := media.AuthorizerFunc(func(_ context.Context, a media.Actor, op media.Action, _ media.Target) error {
		if a != actor || op == media.PublishAction {
			return media.ErrForbidden
		}
		return nil
	})
	s, _, _ := setup(t, auth, nil, func(c *media.Config) {
		c.Slots["website"] = append(c.Slots["website"], media.Slot{Name: "brochure", Disk: "public", Visibility: media.Public, Reusable: true, MaxFiles: 1, MaxBytes: 100, MIMEs: []string{"application/pdf"}})
	})
	a := uploadPDF(t, s)
	u := attach(t, s, user, "documents", a.ID)
	if _, e := s.Copy(ctx, actor, media.DownloadRequest{Owner: user, Slot: "documents", AttachmentID: u.ID}, media.UploadInput{Owner: website, Slot: "brochure"}, nil); !errors.Is(e, media.ErrForbidden) {
		t.Fatalf("private copy publication not denied: %v", e)
	}
	if e := s.Detach(ctx, actor, user, "documents", u.ID); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Relocate(ctx, actor, media.RelocateInput{AssetID: a.ID, ExpectedRevision: 1, Owner: website, Slot: "brochure"}); !errors.Is(e, media.ErrForbidden) {
		t.Fatalf("private relocation publication not denied: %v", e)
	}
}
