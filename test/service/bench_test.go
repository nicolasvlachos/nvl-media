package service_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"io"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/database/memory"
	"github.com/nicolasvlachos/nvl-media/media/processor"
	"github.com/nicolasvlachos/nvl-media/media/storage"
)

func BenchmarkUpload(b *testing.B) {
	for _, size := range []int64{4096, 1 << 20, 16 << 20, 64 << 20} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			st, err := storage.NewLocal(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			defer st.Close()
			s, err := media.New(media.Config{
				Repo: memory.New(), Auth: media.AuthorizerFunc(func(context.Context, media.Actor, media.Action, media.Target) error { return nil }),
				Owners:  media.OwnerResolverFunc(func(context.Context, media.OwnerRef) error { return nil }),
				Scanner: media.ScannerFunc(func(_ context.Context, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }),
				TempDir: b.TempDir(), Disks: map[string]media.Disk{"storage": {Store: st, AllowPrivate: true, PhysicallyPrivate: true}},
				Slots: map[string][]media.Slot{"user": {{Name: "docs", Disk: "storage", MaxBytes: 64 << 20, Visibility: media.Private, MIMEs: []string{"application/pdf"}}}},
			})
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.SetBytes(size)
			// Keep disk use bounded even with automatic benchmark calibration.
			for b.Loop() {
				asset, err := s.Upload(ctx, actor, media.UploadInput{Owner: user, Slot: "docs", Body: syntheticPDF(size), Filename: "object.pdf"})
				if err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				if err = st.Delete(ctx, asset.Key); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
		})
	}
}

func BenchmarkImage(b *testing.B) {
	im := image.NewNRGBA(image.Rect(0, 0, 1920, 1080))
	for i := range im.Pix {
		im.Pix[i] = byte(i*37 + i/1920)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, im); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		w, h, _, err := (processor.Image{}).Convert(ctx, bytes.NewReader(buf.Bytes()), io.Discard, media.Conversion{Label: "thumb", MaxWidth: 256, MaxHeight: 256, Fit: media.FitCrop, Format: media.PNG, Quality: 85})
		if err != nil || w != 256 || h != 256 {
			b.Fatal(w, h, err)
		}
	}
}
