package processor_test

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

func eachImageProcessor(t *testing.T, f func(*testing.T, media.Processor)) {
	t.Helper()
	t.Run("go", func(t *testing.T) { f(t, processor.Image{}) })
	t.Run("magick", func(t *testing.T) {
		exe := os.Getenv("NVL_TEST_MAGICK")
		if exe == "" {
			t.Skip("set NVL_TEST_MAGICK")
		}
		f(t, processor.Magick{Executable: exe, TempDir: t.TempDir(), PolicyDir: os.Getenv("NVL_MAGICK_POLICY")})
	})
}

func TestGeometry(t *testing.T) {
	eachImageProcessor(t, func(t *testing.T, p media.Processor) {
		for _, tc := range []struct {
			name           string
			sw, sh, mw, mh int
			wantW, wantH   int
			fit            media.Fit
		}{
			{"odd-landscape", 403, 301, 120, 88, 118, 88, media.FitInside},
			{"odd-portrait", 301, 403, 88, 120, 88, 118, media.FitInside},
			{"square", 1001, 1001, 101, 101, 101, 101, media.FitInside},
			{"small-within", 7, 11, 101, 101, 7, 11, media.FitInside},
			{"square-one-side", 101, 101, 151, 73, 73, 73, media.FitInside},
			{"thin", 2, 801, 1, 1, 1, 1, media.FitInside},
			{"half-pixel", 10, 7, 5, 5, 5, 4, media.FitInside},
			{"half-portrait", 7, 10, 5, 5, 4, 5, media.FitInside},
			{"fractional-tie", 22, 11, 15, 15, 15, 8, media.FitInside},
			{"fractional-portrait", 11, 22, 15, 15, 8, 15, media.FitInside},
			{"near-square", 1025, 1024, 64, 64, 64, 64, media.FitInside},
			{"crop-tall", 65, 98, 33, 23, 33, 23, media.FitCrop},
			{"crop-wide", 99, 10, 19, 30, 19, 30, media.FitCrop},
			{"crop-tiny", 1, 1, 11, 7, 11, 7, media.FitCrop},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var out bytes.Buffer
				w, h, _, e := p.Convert(context.Background(), bytes.NewReader(imageFixture(t, tc.sw, tc.sh)), &out, media.Conversion{Label: "screen", MaxWidth: tc.mw, MaxHeight: tc.mh, Quality: 90, Format: media.PNG, Fit: tc.fit})
				if e != nil {
					t.Fatal(e)
				}
				img, e := png.DecodeConfig(&out)
				if e != nil || img.Width != w || img.Height != h || w < 1 || h < 1 || w > tc.mw || h > tc.mh {
					t.Fatalf("invalid result %d x %d: %v", w, h, e)
				}
				t.Logf("rendered=%dx%d", w, h)
				if w != tc.wantW || h != tc.wantH {
					t.Fatalf("got %dx%d, want %dx%d", w, h, tc.wantW, tc.wantH)
				}
			})
		}
	})
}

// A transparent, half-transparent and opaque red band should become white, pink and red on JPEG export.
func TestMatte(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 96, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 96; x++ {
			src.SetNRGBA(x, y, color.NRGBA{255, 0, 0, []uint8{0, 128, 255}[x/32]})
		}
	}
	var raw bytes.Buffer
	if e := png.Encode(&raw, src); e != nil {
		t.Fatal(e)
	}
	eachImageProcessor(t, func(t *testing.T, p media.Processor) {
		var out bytes.Buffer
		_, _, _, e := p.Convert(context.Background(), bytes.NewReader(raw.Bytes()), &out, media.Conversion{Label: "flat", MaxWidth: 96, MaxHeight: 32, Quality: 100, Format: media.JPEG})
		if e != nil {
			t.Fatal(e)
		}
		im, e := jpeg.Decode(&out)
		if e != nil {
			t.Fatal(e)
		}
		for _, x := range []int{16, 48, 80} {
			r, g, b, _ := im.At(x, 16).RGBA()
			t.Logf("pixel x=%d rgb=%d,%d,%d", x, r>>8, g>>8, b>>8)
			want := []float64{255, 127, 0}[x/32]
			if r>>8 < 250 || math.Abs(float64(g>>8)-want) > 4 || math.Abs(float64(b>>8)-want) > 4 {
				t.Fatalf("band x=%d: want RGB near 255,%.0f,%.0f over white", x, want, want)
			}
		}
	})
}

func TestCodecPairs(t *testing.T) {
	exe := os.Getenv("NVL_TEST_MAGICK")
	if exe == "" {
		t.Skip("set NVL_TEST_MAGICK")
	}
	p := processor.Magick{Executable: exe, TempDir: t.TempDir(), PolicyDir: os.Getenv("NVL_MAGICK_POLICY")}
	formats := []media.ImageFormat{media.JPEG, media.PNG, media.WebP, media.AVIF}
	for _, f := range formats {
		var src bytes.Buffer
		_, _, _, e := p.Convert(context.Background(), bytes.NewReader(imageFixture(t, 37, 29)), &src, media.Conversion{MaxWidth: 37, MaxHeight: 29, Format: f, Quality: 83})
		if e != nil {
			t.Fatalf("input %s: %v", f, e)
		}
		for _, dest := range formats {
			t.Run(string(f)+"-to-"+string(dest), func(t *testing.T) {
				w, h, m, e := p.Convert(context.Background(), bytes.NewReader(src.Bytes()), io.Discard, media.Conversion{MaxWidth: 19, MaxHeight: 11, Fit: media.FitCrop, Format: dest, Quality: 83})
				if e != nil || w != 19 || h != 11 || m != "image/"+string(dest) {
					t.Fatalf("conversion %dx%d %s %v", w, h, m, e)
				}
			})
		}
	}
}
