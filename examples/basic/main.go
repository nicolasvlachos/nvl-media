// Run: go run ./examples/basic
// This demonstration intentionally uses transient storage and permissive
// DEMO ONLY policy/scanner for a generated image, not untrusted uploads.
package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"io"
	"log"
	"os"
	"sync/atomic"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

type Website struct{ ID string }

func (w Website) MediaOwner() media.OwnerRef { return media.OwnerRef{Type: "website", ID: w.ID} }
func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
func run() error {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "nvl-media-demo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	disk, err := storage.NewLocal(dir)
	if err != nil {
		return err
	}
	defer disk.Close()
	site := Website{ID: "home"}.MediaOwner()
	invoice := media.OwnerRef{Type: "invoice", ID: "invoice-42"}
	actor := media.Actor{Type: "system", ID: "demo"}
	logo := media.Slot{Name: "logo", Disk: "assets", Folder: "library/logos", Visibility: media.Public, Reusable: true, MaxFiles: 1, MaxBytes: 1 << 20, MIMEs: []string{"image/png"}, Conversions: []media.Conversion{{Label: "thumb", MaxWidth: 15, MaxHeight: 15, Fit: media.FitInside, Format: media.JPEG, Quality: 85}}}
	var uploaded atomic.Int64
	svc, err := media.New(media.Config{
		Observe: func(o media.Observation) {
			if o.Operation == "upload" && o.Outcome == "ok" {
				uploaded.Add(o.Bytes)
			}
		},
		Repo:  memory.New(),
		Disks: map[string]media.Disk{"assets": {Store: disk, AllowPublic: true}},
		Slots: map[string][]media.Slot{"website": {logo}, "invoice": {logo}},
		Auth: media.AuthorizerFunc(func(_ context.Context, a media.Actor, _ media.Action, _ media.Target) error {
			if a != actor {
				return media.ErrForbidden
			}
			return nil
		}),
		Owners: media.OwnerResolverFunc(func(_ context.Context, o media.OwnerRef) error {
			if o != site && o != invoice {
				return media.ErrNotFound
			}
			return nil
		}),
		Scanner:   media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, err := io.Copy(io.Discard, r); return err }), // DEMO only
		Processor: processor.Image{},
	})
	if err != nil {
		return err
	}
	// In a worker, use its own authorized actor and gate startup on every check.
	checks, err := svc.Doctor(ctx, actor)
	if err != nil {
		return err
	}
	for _, check := range checks {
		if !check.Passed {
			return fmt.Errorf("media readiness failed for %s", check.Name)
		}
	}
	var b bytes.Buffer
	// FitInside rounds 7.5 pixels up to 8. JPEG composites transparency over white.
	if err = png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 22, 11))); err != nil {
		return err
	}
	asset, err := svc.Upload(ctx, actor, media.UploadInput{Owner: site, Slot: "logo", Filename: "logo.png", Body: &b})
	if err != nil {
		return err
	}
	for _, o := range []media.OwnerRef{site, invoice} {
		if _, err = svc.Attach(ctx, actor, media.AttachInput{Owner: o, Slot: "logo", AssetID: asset.ID, PinRevision: o == invoice}); err != nil {
			return err
		}
	}
	uses, err := svc.Usages(ctx, actor, asset.ID)
	if err != nil {
		return err
	}
	v, err := svc.Generate(ctx, actor, asset.ID, "thumb", asset.Revision)
	if err != nil {
		return err
	}
	if uploaded.Load() != asset.Size || len(uses) != 2 || v.Width != 15 || v.Height != 8 || v.MIME != "image/jpeg" {
		return fmt.Errorf("unexpected demo result: %d usages, %dx%d", len(uses), v.Width, v.Height)
	}
	fmt.Printf("asset %s, %d usages, thumbnail %dx%d\n", asset.ID, len(uses), v.Width, v.Height)
	return nil
}
