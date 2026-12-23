package laravelmedia_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	bridge "github.com/nicolasvlachos/nvl-media/adapters/laravel"
	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/storage"
	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
)

func testHost(t *testing.T, deny bool) *media.Service {
	disk, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { disk.Close() })
	s, err := media.New(media.Config{Repo: memory.New(), Auth: media.AuthorizerFunc(func(context.Context, media.Actor, media.Action, media.Target) error {
		if deny {
			return media.ErrForbidden
		}
		return nil
	}),
		Owners: media.OwnerResolverFunc(func(context.Context, media.OwnerRef) error { return nil }), Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }),
		Disks: map[string]media.Disk{"pub": {Store: disk, AllowPublic: true, AllowAnonymousRead: true}},
		Slots: map[string][]media.Slot{"team": {{Name: "docs", Disk: "pub", Visibility: media.Public, Reusable: true, MaxBytes: 256, MIMEs: []string{"application/pdf"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAdapterConfiguration(t *testing.T) {
	s := testHost(t, false)
	fail := func(context.Context) (*media.Service, error) { return nil, io.ErrUnexpectedEOF }
	signer, e := media.NewLinkSigner(s, make([]byte, 32), "/download", time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	opts := func(n int, ttl time.Duration) *bridge.SigningOptions {
		return &bridge.SigningOptions{Secret: make([]byte, n), MaximumTTL: ttl}
	}
	cases := map[string]bridge.Options{
		"neither": {}, "both": {Service: s, Factory: fail},
		"invalid-worker": {Service: s, WorkerActor: &media.Actor{}}, "schedule-no-worker": {Service: s, ScheduleWorker: true},
		"two-signers":         {Service: s, Signer: signer, Signing: opts(32, time.Minute), DownloadRoute: "/d"},
		"wrong-service":       {Service: testHost(t, false), Signer: signer, DownloadRoute: "/d"},
		"factory-with-signer": {Factory: fail, Signer: signer, DownloadRoute: "/d"},
		"no-download":         {Service: s, Signing: opts(32, time.Minute)},
		"short":               {Service: s, Signing: opts(31, time.Minute), DownloadRoute: "/d"},
		"long":                {Service: s, Signing: opts(257, time.Minute), DownloadRoute: "/d"},
		"ttl-low":             {Service: s, Signing: opts(32, time.Second-1), DownloadRoute: "/d"},
		"ttl-high":            {Service: s, Signing: opts(32, time.Hour+1), DownloadRoute: "/d"},
		"same-route":          {Service: s, DownloadRoute: "/d", PublicDownloadRoute: "/d"},
		"nested-public":       {Service: s, APIBase: "/m", PublicDownloadRoute: "/m/file"},
		"nested-private":      {Service: s, APIBase: "/m", DownloadRoute: "/m/file"},
		"trailing-slash":      {Service: s, APIBase: "/m/"},
		"bad-json":            {Service: s, APIBase: "/m", MaxJSONBytes: 16<<20 + 1},
		"bad-file":            {Service: s, APIBase: "/m", MaxUploadBytes: -1},
		"bad-form":            {Service: s, APIBase: "/m", MaxFormOverheadBytes: 1023},
	}
	for name, o := range cases {
		t.Run("config/"+name, func(t *testing.T) {
			app, e := laravel.New(laravel.Options{Config: laraveltest.Config(), Packages: []laravel.Package{bridge.Configure(o)}})
			if app != nil {
				defer app.Close()
			}
			if e == nil || !strings.Contains(e.Error(), "nvl media") {
				t.Fatalf("expected registration error, got %v", e)
			}
		})
	}
	actor := media.Actor{Type: "system", ID: "test"}
	for _, kind := range []string{"factory-error", "nil-service", "invalid-endpoint", "denied", "healthy"} {
		t.Run("runtime/"+kind, func(t *testing.T) {
			var n atomic.Int32
			target := testHost(t, kind == "denied")
			o := bridge.Options{Factory: func(c context.Context) (*media.Service, error) {
				n.Add(1)
				if c.Err() != nil {
					return nil, c.Err()
				}
				switch kind {
				case "factory-error":
					return fail(c)
				case "nil-service":
					return nil, nil
				}
				return target, nil
			}, WorkerActor: &actor, DownloadRoute: "/d", APIBase: "/api", PublicDownloadRoute: "/pub"}
			if kind == "invalid-endpoint" {
				o.Signing = opts(32, time.Second)
				o.Signing.Endpoint = "relative"
			}
			client := laraveltest.New(t, laravel.Options{Config: laraveltest.Config(), Packages: []laravel.Package{bridge.Configure(o)}})
			ctx := client.Context()
			bad := kind != "healthy" && kind != "denied"
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			var wg sync.WaitGroup
			for range 24 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					svc, err := bridge.Resolve(cancelled)
					if (err != nil) != bad || !bad && svc != target {
						t.Errorf("resolution %v", err)
					}
				}()
			}
			wg.Wait()
			if n.Load() != 1 {
				t.Fatal("factory calls", n.Load())
			}
			_, err := bridge.ResolveSigner(ctx)
			if err == nil || !bad && !errors.Is(err, media.ErrNotFound) {
				t.Fatal("signer", err)
			}
			if bad {
				for _, path := range []string{"/d", "/pub", "/api/assets"} {
					client.Get(path).AssertStatus(503)
				}
				client.Head("/pub").AssertStatus(503)
			} else {
				if bridge.From(ctx) != target {
					t.Fatal("identity")
				}
				client.Get("/api/assets").AssertUnauthorized()
				client.Get("/d").AssertUnauthorized()
				client.Get("/pub").AssertStatus(404)
			}
			for _, cmd := range []string{"doctor", "drain", "reconcile"} {
				cmdResult := client.Command("nvl:media:" + cmd)
				if kind == "healthy" {
					cmdResult.AssertSuccessful()
				} else {
					cmdResult.AssertFailed()
				}
			}
			if kind == "healthy" {
				body := "%PDF-1.6\nhello\n"
				owner := media.OwnerRef{Type: "team", ID: "a"}
				v, e := target.UploadAndAttach(ctx, actor, media.UploadInput{Owner: owner, Slot: "docs", Filename: "t.pdf", Body: strings.NewReader(body)}, media.Placement{})
				if e != nil {
					t.Fatal(e)
				}
				p := "/pub?owner_type=team&owner_id=a&slot=docs&attachment=" + string(v.Attachment.ID)
				client.Get(p).AssertOK().AssertSee("hello")
				client.Head(p).AssertOK()
				if e = target.Detach(ctx, actor, owner, "docs", v.Attachment.ID); e != nil {
					t.Fatal(e)
				}
				client.Get(p).AssertStatus(404)
			}
			if n.Load() != 1 {
				t.Fatal("unexpected factory repeat")
			}
		})
	}
	t.Run("minimal", func(t *testing.T) {
		client := laraveltest.New(t, laravel.Options{Config: laraveltest.Config(), Packages: []laravel.Package{bridge.New(s)}})
		if bridge.From(client.Context()) != s {
			t.Fatal("wrong service")
		}
		if e := (bridge.DrainJob{}).Handle(client.Context()); !errors.Is(e, media.ErrForbidden) {
			t.Fatal(e)
		}
	})
}
