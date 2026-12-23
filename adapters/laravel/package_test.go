package laravelmedia_test

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	bridge "github.com/nicolasvlachos/nvl-media/adapters/laravel"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/httpmedia"
	"github.com/nicolasvlachos/nvl-media/media/storage"
	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
)

func TestRealLaravelPackage(t *testing.T) {
	store, e := storage.NewLocal(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	actor := media.Actor{Type: "system", ID: "test"}
	owner := media.OwnerRef{Type: "user", ID: "test"}
	svc, e := media.New(media.Config{Repo: memory.New(), Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
		if a != actor {
			return media.ErrForbidden
		}
		return nil
	}), Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
		if o != owner {
			return media.ErrNotFound
		}
		return nil
	}), Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }), Disks: map[string]media.Disk{"private": {Store: store, AllowPrivate: true, PhysicallyPrivate: true}}, Slots: map[string][]media.Slot{"user": {{Name: "documents", Disk: "private", Folder: "{model_type}/{model_id}/{slot}", Visibility: media.Private, MaxFiles: 2, MaxBytes: 1024, MIMEs: []string{"application/pdf"}}}}})
	if e != nil {
		t.Fatal(e)
	}
	calls := 0
	p := bridge.Configure(bridge.Options{Factory: func(context.Context) (*media.Service, error) { calls++; return svc, nil }, WorkerActor: &actor, DownloadRoute: "/media/download", APIBase: "/media/api", Signing: &bridge.SigningOptions{Secret: bytes.Repeat([]byte{7}, 32), MaximumTTL: time.Minute}, Actor: func(r *http.Request) (media.Actor, error) {
		if r.Header.Get("X-Test") != "yes" {
			return media.Actor{}, media.ErrForbidden
		}
		return actor, nil
	}})
	client := laraveltest.New(t, laravel.Options{Config: laraveltest.Config(), Packages: []laravel.Package{p}})
	ctx := client.Context()
	for i := 0; i < 2; i++ {
		s, e := bridge.Resolve(ctx)
		if e != nil || s != svc {
			t.Fatalf("resolve %v %v", s, e)
		}
	}
	if calls != 1 {
		t.Fatalf("factory called %d times", calls)
	}
	out, e := svc.UploadAndAttach(ctx, actor, media.UploadInput{Owner: owner, Slot: "documents", Filename: "file.pdf", Body: strings.NewReader("%PDF-1.7\nlaravel bridge\n")}, media.Placement{})
	if e != nil {
		t.Fatal(e)
	}
	path := "/media/download?owner_type=user&owner_id=test&slot=documents&attachment=" + string(out.Attachment.ID)
	client.Get(path).AssertUnauthorized()
	client.WithHeader("X-Test", "yes").Get(path).AssertOK().AssertSee("laravel bridge")
	client.WithHeader("X-Test", "yes").Head(path).AssertOK().AssertHeader("Content-Type", "application/pdf")
	client.WithHeader("X-Test", "yes").WithHeader("Range", "bytes=0-4").Get(path).AssertStatus(206)
	client.WithHeader("X-Test", "yes").Get("/media/api/owners/user/test/slots/documents").AssertOK().AssertSee("max_bytes")
	client.Get("/media/api/owners/user/test/slots/documents").AssertUnauthorized()
	const ui = "/media/api/owners/user/test/slots/documents/resources"
	client.WithHeader("X-Test", "yes").Get(ui).AssertStatus(404)
	enhanced := p.WithClientAPI(httpmedia.ClientOptions{DownloadPath: "/ignored", ScannerBytes: 100})
	browser := laraveltest.New(t, laravel.Options{Config: laraveltest.Config(), Packages: []laravel.Package{enhanced}})
	browser.Get(ui).AssertUnauthorized()
	browser.WithHeader("X-Test", "yes").Get(ui).AssertOK().AssertSee("/media/download?")
	browser.WithHeader("X-Test", "yes").Get("/media/api/library").AssertStatus(403)
	client.WithHeader("X-Test", "yes").Get(ui).AssertStatus(404)
	signer, e := bridge.ResolveSigner(ctx)
	if e != nil {
		t.Fatal(e)
	}
	link, e := signer.Issue(ctx, actor, media.DownloadRequest{Owner: owner, Slot: "documents", AttachmentID: out.Attachment.ID}, time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	client.Get(link).AssertOK().AssertSee("laravel bridge")
	client.Command("nvl:media:doctor").AssertSuccessful()
	client.Command("nvl:media:drain").AssertSuccessful()
	client.Command("nvl:media:reconcile").AssertSuccessful()
	if e = (bridge.DrainJob{}).Handle(ctx); e != nil {
		t.Fatal(e)
	}
}

func TestLaravelBrowserMultipart(t *testing.T) {
	store, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	actor := media.Actor{Type: "user", ID: "test"}
	owner := media.OwnerRef{Type: "user", ID: "test"}
	s, err := media.New(media.Config{
		Repo: memory.New(), Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
			if a != actor {
				return media.ErrForbidden
			}
			return nil
		}),
		Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
			if o != owner {
				return media.ErrNotFound
			}
			return nil
		}),
		Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, err := io.Copy(io.Discard, r); return err }),
		Disks:   map[string]media.Disk{"private": {Store: store, AllowPrivate: true, PhysicallyPrivate: true}},
		Slots:   map[string][]media.Slot{"user": {{Name: "documents", Disk: "private", Visibility: media.Private, MaxFiles: 1, MaxBytes: 1024, MIMEs: []string{"application/pdf"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	spool := t.TempDir()
	p := bridge.Configure(bridge.Options{
		Service: s, APIBase: "/media/api", MaxUploadBytes: 1024, MaxFormOverheadBytes: 2048, FormTempDir: spool,
		Actor: func(r *http.Request) (media.Actor, error) {
			if r.Header.Get("Authorization") != "Bearer fixture" {
				return media.Actor{}, media.ErrForbidden
			}
			return actor, nil
		},
		Mutation: func(r *http.Request) error {
			if r.Header.Get("X-Guard") != "fixture" {
				return media.ErrForbidden
			}
			return nil
		},
	})
	client := laraveltest.New(t, laravel.Options{Config: laraveltest.Config(), Packages: []laravel.Package{p}})
	request := func(auth, guard bool) *http.Request {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		file, err := w.CreateFormFile("file", "form.pdf")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(file, "%PDF-1.7\nlaravel form"); err != nil {
			t.Fatal(err)
		}
		if err = w.WriteField("mode", "replace"); err != nil {
			t.Fatal(err)
		}
		if err = w.Close(); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/media/api/owners/user/test/slots/documents/uploads", &buf)
		r.Header.Set("Content-Type", w.FormDataContentType())
		if auth {
			r.Header.Set("Authorization", "Bearer fixture")
		}
		if guard {
			r.Header.Set("X-Guard", "fixture")
		}
		return r
	}
	client.Do(request(false, false)).AssertUnauthorized()
	client.Do(request(true, false)).AssertStatus(403)
	client.Do(request(true, true)).AssertStatus(201).AssertSee("form.pdf")
	items, err := s.ListSlot(client.Context(), actor, owner, "documents")
	if err != nil || len(items) != 1 {
		t.Fatalf("form not attached: %+v %v", items, err)
	}
	d, err := s.OpenDownload(client.Context(), actor, media.DownloadRequest{Owner: owner, Slot: "documents", AttachmentID: items[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(d.Body)
	d.Body.Close()
	if err != nil || string(data) != "%PDF-1.7\nlaravel form" {
		t.Fatalf("incorrect body %q %v", data, err)
	}
	entries, err := os.ReadDir(spool)
	if err != nil || len(entries) != 0 {
		t.Fatalf("form spool not cleaned %v %v", entries, err)
	}
}
