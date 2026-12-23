// Package testkit holds the fixtures shared by the tests in test/.
package testkit

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

// Owners and the one actor the default authorizer accepts.
var (
	Ctx     = context.Background()
	Actor   = media.Actor{Type: "user", ID: "admin"}
	User    = media.OwnerRef{Type: "user", ID: "9fe17fa4-66c2-42d7-8799-ecf3faaf3369"}
	Other   = media.OwnerRef{Type: "user", ID: "other"}
	Website = media.OwnerRef{Type: "website", ID: "home"}
	Invoice = media.OwnerRef{Type: "invoice", ID: "2026-001"}
)

// Setup starts a service over a public and a private local disk. A nil
// authorizer admits Actor only; a nil scanner accepts every file.
func Setup(t *testing.T, auth media.Authorizer, scan media.Scanner, configure ...func(*media.Config)) (*media.Service, *storage.Local, *storage.Local) {
	t.Helper()
	pub, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pub.Close() })
	priv, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { priv.Close() })
	if auth == nil {
		auth = media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
			if a != Actor {
				return media.ErrForbidden
			}
			return nil
		})
	}
	if scan == nil {
		scan = media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, err := io.Copy(io.Discard, r); return err })
	}
	logo := media.Slot{Name: "logo", Disk: "public", Folder: "library/logos", Visibility: media.Public, Reusable: true, MaxFiles: 1, MaxBytes: 1 << 20, MIMEs: []string{"image/png"}, Conversions: []media.Conversion{{Label: "thumb", MaxWidth: 16, MaxHeight: 16, Format: "png", Quality: 85}}}
	docs := media.Slot{Name: "documents", Disk: "private", Folder: "{model_type}/{model_id}/{slot}", Visibility: media.Private, MaxFiles: 1, MaxBytes: 100, MIMEs: []string{"application/pdf"}}
	configuration := media.Config{
		Repo: memory.New(), Auth: auth, Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
			if o == User || o == Other || o == Website || o == Invoice {
				return nil
			}
			return media.ErrNotFound
		}),
		Scanner: scan, Processor: processor.Image{}, TempDir: t.TempDir(),
		Disks: map[string]media.Disk{"public": {Store: pub, AllowPublic: true}, "private": {Store: priv, AllowPrivate: true, PhysicallyPrivate: true}},
		Slots: map[string][]media.Slot{"user": {docs}, "website": {logo}, "invoice": {logo}},
	}
	for _, fn := range configure {
		fn(&configuration)
	}
	s, err := media.New(configuration)
	if err != nil {
		t.Fatal(err)
	}
	return s, pub, priv
}

func Picture(t *testing.T) *bytes.Buffer {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 32))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return &b
}

func UploadLogo(t *testing.T, s *media.Service) media.Asset {
	t.Helper()
	a, err := s.Upload(Ctx, Actor, media.UploadInput{Owner: Website, Slot: "logo", Filename: "logo.png", Body: Picture(t)})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func UploadPDF(t *testing.T, s *media.Service) media.Asset {
	t.Helper()
	a, err := s.Upload(Ctx, Actor, media.UploadInput{Owner: User, Slot: "documents", Filename: "invoice.pdf", Body: strings.NewReader("%PDF-1.7\nexample\n")})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func Attach(t *testing.T, s *media.Service, o media.OwnerRef, slot string, id media.AssetID) media.Attachment {
	t.Helper()
	a, err := s.Attach(Ctx, Actor, media.AttachInput{Owner: o, Slot: slot, AssetID: id})
	if err != nil {
		t.Fatal(err)
	}
	return a
}
