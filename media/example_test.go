package media_test

import (
	"context"
	"fmt"
	"log"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/fetch"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

// A complete setup with the ready-made policies and every optional feature.
func Example_setup() {
	disk, err := storage.NewLocal("/var/lib/app/media")
	if err != nil {
		log.Fatal(err)
	}
	downloader, err := fetch.New(fetch.Options{Hosts: []string{".example.com"}})
	if err != nil {
		log.Fatal(err)
	}
	worker := media.Actor{Type: "system", ID: "worker"}
	svc, err := media.New(media.Config{
		Repo:    memory.New(),
		Disks:   map[string]media.Disk{"public": {Store: disk, AllowPublic: true}},
		Auth:    media.AllowSignedIn(worker),
		Owners:  media.AnyOwner(),
		Scanner: media.NoScanning(),
		Fetcher: downloader,
		Processor: processor.Previews{
			Image: processor.Image{},
			Video: processor.FFmpeg{Executable: "/usr/bin/ffmpeg"},
			PDF:   processor.Poppler{Executable: "/usr/bin/pdftoppm"},
		},
		OnEvent: func(_ context.Context, e media.Event) { log.Println(e.Kind, e.Asset.ID, e.Label) },
		Slots: map[string][]media.Slot{"product": {{
			Name: "gallery", Disk: "public", Visibility: media.Public,
			MaxBytes: 10 << 20, MIMEs: []string{"image/jpeg", "image/png", "video/mp4", "application/pdf"},
			AutoConvert: true,
			Conversions: media.Responsive("hero", media.JPEG, 80, 320, 640, 1280),
			Fallbacks:   map[string]string{"": "/images/none.png"},
		}}},
	})
	if err != nil {
		log.Fatal(err)
	}
	ctx, editor := context.Background(), media.Actor{Type: "user", ID: "1"}
	gallery := svc.For(media.OwnerRef{Type: "product", ID: "studio"}).Slot("gallery")
	if _, err = gallery.Import(ctx, editor, "https://images.example.com/front.jpg"); err != nil {
		log.Fatal(err)
	}
}

func ExampleSrcSet() {
	ready := []media.VariationSummary{{Label: "hero-640", Set: "hero", Width: 640}, {Label: "hero-320", Set: "hero", Width: 320}}
	srcset, _ := media.SrcSet(ready, "hero", func(v media.VariationSummary) (string, error) { return "/media/" + v.Label, nil })
	fmt.Println(srcset)
	// Output: /media/hero-320 320w, /media/hero-640 640w
}
