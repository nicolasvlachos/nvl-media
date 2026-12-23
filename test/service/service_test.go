package service_test

import (
	"context"
	"errors"
	"image/png"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestSharedAssetAndDeletion(t *testing.T) {
	s, pub, _ := setup(t, nil, nil)
	a := uploadLogo(t, s)
	first := attach(t, s, website, "logo", a.ID)
	second := attach(t, s, invoice, "logo", a.ID)
	if first.AssetID != second.AssetID || first.ID == second.ID {
		t.Fatal("not distinct usages of one asset")
	}
	replay := attach(t, s, invoice, "logo", a.ID)
	if replay.ID != second.ID {
		t.Fatal("attachment not idempotent")
	}
	uses, err := s.Usages(ctx, actor, a.ID)
	if err != nil || len(uses) != 2 {
		t.Fatalf("usages=%v err=%v", uses, err)
	}
	if err = s.DeleteUnused(ctx, actor, a.ID); !errors.Is(err, media.ErrInUse) {
		t.Fatalf("must protect reused asset: %v", err)
	}
	if err = s.Detach(ctx, actor, website, "logo", first.ID); err != nil {
		t.Fatal(err)
	}
	r, _, err := s.Open(ctx, actor, invoice, "logo", a.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	if err = s.DeleteUnused(ctx, actor, a.ID); !errors.Is(err, media.ErrInUse) {
		t.Fatal(err)
	}
	if err = s.Detach(ctx, actor, invoice, "logo", second.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteUnused(ctx, actor, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Attach(ctx, actor, media.AttachInput{Owner: website, Slot: "logo", AssetID: a.ID}); !errors.Is(err, media.ErrNotFound) {
		t.Fatal(err)
	}
	r, err = pub.Open(ctx, a.Key)
	if err != nil {
		t.Fatal("tombstone deleted bytes before purge", err)
	}
	r.Close()
	for range 2 {
		if err = s.PurgeDeleted(ctx, actor, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	if r, err = pub.Open(ctx, a.Key); err == nil {
		r.Close()
		t.Fatal("purge did not remove bytes")
	}
}
func TestPrivateSlotIsolationAndReplacement(t *testing.T) {
	s, _, priv := setup(t, nil, nil)
	a := uploadPDF(t, s)
	if !strings.HasPrefix(a.Key, "user/"+user.ID+"/documents/") || a.Reusable || a.Visibility != media.Private {
		t.Fatalf("bad private asset: %+v", a)
	}
	if _, err := s.Attach(ctx, actor, media.AttachInput{Owner: other, Slot: "documents", AssetID: a.ID}); !errors.Is(err, media.ErrForbidden) {
		t.Fatal(err)
	}
	first := attach(t, s, user, "documents", a.ID)
	if r, _, err := s.Open(ctx, actor, other, "documents", a.ID, ""); err == nil {
		r.Close()
		t.Fatal("foreign owner read private bytes")
	}
	if r, _, err := s.Open(ctx, media.Actor{Type: "user", ID: "guest"}, user, "documents", a.ID, ""); err == nil {
		r.Close()
		t.Fatal("unauthorized read")
	}
	b := uploadPDF(t, s)
	if _, err := s.Attach(ctx, actor, media.AttachInput{Owner: user, Slot: "documents", AssetID: b.ID}); !errors.Is(err, media.ErrLimit) {
		t.Fatal(err)
	}
	next, err := s.ReplaceSingle(ctx, actor, media.AttachInput{Owner: user, Slot: "documents", AssetID: b.ID})
	if err != nil {
		t.Fatal(err)
	}
	items, err := s.ListSlot(ctx, actor, user, "documents")
	if err != nil || len(items) != 1 || items[0].ID != next.ID || items[0].ID == first.ID {
		t.Fatalf("items=%v err=%v", items, err)
	}
	r, err := priv.Open(ctx, a.Key)
	if err != nil {
		t.Fatal("replaced bytes removed prematurely", err)
	}
	r.Close()
	if r, _, err := s.Open(ctx, actor, user, "documents", a.ID, ""); err == nil {
		r.Close()
		t.Fatal("detached private file still served")
	}
}
func TestNamedVariation(t *testing.T) {
	s, pub, _ := setup(t, nil, nil)
	a := uploadLogo(t, s)
	attach(t, s, website, "logo", a.ID)
	if _, err := s.Generate(ctx, actor, a.ID, "thumb", a.Revision+1); !errors.Is(err, media.ErrStale) {
		t.Fatal(err)
	}
	v, err := s.Generate(ctx, actor, a.ID, "thumb", a.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if v.Width != 16 || v.Height != 8 || v.SourceRevision != a.Revision || v.Key == a.Key {
		t.Fatalf("variation=%+v", v)
	}
	same, err := s.Generate(ctx, actor, a.ID, "thumb", a.Revision)
	if err != nil || same.Key != v.Key {
		t.Fatalf("repeat=%+v err=%v", same, err)
	}
	r, mime, err := s.Open(ctx, actor, website, "logo", a.ID, "thumb")
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(r)
	r.Close()
	if err != nil || mime != "image/png" || img.Bounds().Dx() != 16 {
		t.Fatalf("bad result: %v %v", mime, err)
	}
	if r, _, err = s.Open(ctx, actor, website, "logo", a.ID, "missing"); !errors.Is(err, media.ErrNotFound) {
		if r != nil {
			r.Close()
		}
		t.Fatal(err)
	}
	r, err = pub.Open(ctx, a.Key)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
}
func TestUploadBoundaries(t *testing.T) {
	seen := 0
	scanner := media.ScannerFunc(func(context.Context, io.Reader) error { seen++; return errors.New("scanner rejected") })
	s, _, _ := setup(t, nil, scanner)
	for _, in := range []media.UploadInput{
		{Owner: user, Slot: "documents", Filename: "bad.pdf", Body: strings.NewReader("text")},
		{Owner: user, Slot: "documents", Filename: "bad.php.pdf", Body: strings.NewReader("%PDF-1.7\n")},
		{Owner: user, Slot: "documents", Filename: "../bad.pdf", Body: strings.NewReader("%PDF-1.7\n")},
		{Owner: user, Slot: "documents", Filename: "bad.pdf", Body: strings.NewReader("%PDF-1.7\n" + strings.Repeat("X", 100))},
	} {
		if _, err := s.Upload(ctx, actor, in); err == nil {
			t.Fatalf("accepted %s", in.Filename)
		}
	}
	if seen != 0 {
		t.Fatal("invalid files got to scanner")
	}
	if _, err := s.Upload(ctx, actor, media.UploadInput{Owner: user, Slot: "documents", Filename: "valid.pdf", Body: strings.NewReader("%PDF-1.7\n")}); err == nil || seen != 1 {
		t.Fatalf("scanner bypass: %v", err)
	}
}
func TestConcurrentSingleSlot(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	a, b := uploadPDF(t, s), uploadPDF(t, s)
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []media.AssetID{a.ID, b.ID} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Attach(ctx, actor, media.AttachInput{Owner: user, Slot: "documents", AssetID: id})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	accepted, rejected := 0, 0
	for err := range errs {
		if err == nil {
			accepted++
		} else if errors.Is(err, media.ErrLimit) {
			rejected++
		} else {
			t.Fatal(err)
		}
	}
	if accepted != 1 || rejected != 1 {
		t.Fatalf("accepted=%d rejected=%d", accepted, rejected)
	}
}
func TestDeniedReuse(t *testing.T) {
	s, _, _ := setup(t, media.AuthorizerFunc(func(_ context.Context, _ media.Actor, a media.Action, t media.Target) error {
		if a == media.ReuseAction && t.Owner == invoice {
			return media.ErrForbidden
		}
		return nil
	}), nil)
	a := uploadLogo(t, s)
	if _, err := s.Attach(ctx, actor, media.AttachInput{Owner: invoice, Slot: "logo", AssetID: a.ID}); !errors.Is(err, media.ErrForbidden) {
		t.Fatal(err)
	}
	uses, err := s.Usages(ctx, actor, a.ID)
	if err != nil || len(uses) != 0 {
		t.Fatalf("unexpected usage: %v %v", uses, err)
	}
}
func TestCatalogExcludesPrivateAssets(t *testing.T) {
	s, _, _ := setup(t, nil, nil)
	uploadPDF(t, s)
	a, b := uploadLogo(t, s), uploadLogo(t, s)
	p, err := s.Catalog(ctx, actor, "", 1)
	if err != nil || len(p.Assets) != 1 || p.Next == "" {
		t.Fatalf("page=%+v err=%v", p, err)
	}
	q, err := s.Catalog(ctx, actor, p.Next, 1)
	if err != nil || len(q.Assets) != 1 || q.Next != "" {
		t.Fatalf("page=%+v err=%v", q, err)
	}
	if p.Assets[0].ID == q.Assets[0].ID {
		t.Fatal("duplicate page")
	}
	for _, id := range []media.AssetID{p.Assets[0].ID, q.Assets[0].ID} {
		if id != a.ID && id != b.ID {
			t.Fatal("private asset leaked")
		}
	}
	if _, err = s.Catalog(ctx, media.Actor{Type: "user", ID: "guest"}, "", 10); !errors.Is(err, media.ErrForbidden) {
		t.Fatal(err)
	}
}
