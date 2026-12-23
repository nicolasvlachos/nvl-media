package processor_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

func imageFixture(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func TestImageProcessorGeometryAndFormats(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		sw, sh, mw, mh, w, h int
		fit                  media.Fit
		format               media.ImageFormat
	}{
		{"wide", 64, 32, 16, 16, 16, 8, media.FitInside, media.PNG},
		{"tall", 16, 64, 16, 16, 4, 16, media.FitInside, media.JPEG},
		{"crop_wide", 64, 32, 16, 16, 16, 16, media.FitCrop, media.JPEG},
		{"crop_tall", 32, 64, 16, 16, 16, 16, media.FitCrop, media.PNG},
		{"no_upscale", 4, 6, 16, 16, 4, 6, media.FitInside, media.PNG},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := imageFixture(t, tc.sw, tc.sh)
			var out bytes.Buffer
			// Reader-only input exercises the bounded fallback spool.
			r := struct{ io.Reader }{bytes.NewReader(src)}
			w, h, mime, err := (processor.Image{}).Convert(context.Background(), r, &out, media.Conversion{Label: "thumb", MaxWidth: tc.mw, MaxHeight: tc.mh, Quality: 85, Format: tc.format, Fit: tc.fit})
			if err != nil || w != tc.w || h != tc.h || mime != "image/"+string(tc.format) {
				t.Fatalf("conversion %dx%d %s %v", w, h, mime, err)
			}
			cfg, format, err := image.DecodeConfig(&out)
			if err != nil || cfg.Width != w || cfg.Height != h || format != string(tc.format) {
				t.Fatalf("actual bytes %+v %s %v", cfg, format, err)
			}
		})
	}
}
func TestImageProcessorLimits(t *testing.T) {
	data := imageFixture(t, 64, 32)
	p := processor.Image{MaxPixels: 10}
	c := media.Conversion{Label: "thumb", MaxWidth: 16, MaxHeight: 16, Quality: 80, Format: media.PNG}
	if _, _, _, err := p.Convert(context.Background(), bytes.NewReader(data), io.Discard, c); !errors.Is(err, media.ErrLimit) {
		t.Fatalf("pixel limit: %v", err)
	}
	p.MaxPixels = 0
	if _, _, _, err := p.Convert(context.Background(), bytes.NewReader([]byte("invalid")), io.Discard, c); err == nil {
		t.Fatal("invalid image accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, _, err := p.Convert(ctx, bytes.NewReader(data), io.Discard, c); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	c.Format = media.WebP
	if _, _, _, err := p.Convert(context.Background(), bytes.NewReader(data), io.Discard, c); !errors.Is(err, media.ErrInvalid) {
		t.Fatalf("unsupported recipe: %v", err)
	}
}
