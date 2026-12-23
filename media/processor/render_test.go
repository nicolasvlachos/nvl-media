package processor_test

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

// Generate a two-tone, 40x20 JPEG with EXIF Orientation 6. The displayed
// portrait must be 20x40 with red on top and blue below.
func portraitFixture6(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	src := image.NewRGBA(image.Rect(0, 0, 40, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 40; x++ {
			c := color.RGBA{R: 255, A: 255}
			if x >= 20 {
				c = color.RGBA{B: 255, A: 255}
			}
			src.SetRGBA(x, y, c)
		}
	}
	if err := jpeg.Encode(&b, src, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	// APP1, Exif identifier, big-endian TIFF header, single SHORT orientation tag.
	exif := []byte{0xff, 0xe1, 0, 34, 'E', 'x', 'i', 'f', 0, 0, 'M', 'M', 0, 42, 0, 0, 0, 8, 0, 1, 1, 18, 0, 3, 0, 0, 0, 1, 0, 6, 0, 0, 0, 0, 0, 0}
	result := append([]byte{0xff, 0xd8}, exif...)
	return append(result, b.Bytes()[2:]...)
}

func TestRenderMatrix(t *testing.T) {
	raw := portraitFixture6(t)
	for _, name := range []string{"go", "magick"} {
		t.Run(name, func(t *testing.T) {
			var p media.Processor = processor.Image{}
			if name == "magick" {
				exe := os.Getenv("NVL_TEST_MAGICK")
				if exe == "" {
					t.Skip("set NVL_TEST_MAGICK to the absolute executable path")
				}
				p = processor.Magick{Executable: exe, TempDir: t.TempDir(), PolicyDir: os.Getenv("NVL_MAGICK_POLICY")}
			}
			for _, tc := range []struct {
				name             string
				data             []byte
				fit              media.Fit
				maxW, maxH, w, h int
			}{
				{"phone-orientation", raw, media.FitInside, 50, 50, 20, 40},
				{"small-inside", imageFixture(t, 3, 2), media.FitInside, 64, 64, 3, 2},
				{"small-crop", imageFixture(t, 3, 2), media.FitCrop, 64, 64, 64, 64},
				{"panorama", imageFixture(t, 1501, 1), media.FitInside, 64, 64, 64, 1},
				{"tall", imageFixture(t, 1, 1501), media.FitInside, 64, 64, 1, 64},
				{"transparent", imageFixture(t, 5, 5), media.FitInside, 5, 5, 5, 5},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var out bytes.Buffer
					w, h, mime, err := p.Convert(context.Background(), bytes.NewReader(tc.data), &out, media.Conversion{Label: "thumb", MaxWidth: tc.maxW, MaxHeight: tc.maxH, Format: media.PNG, Fit: tc.fit, Quality: 88})
					if err != nil {
						t.Fatal(err)
					}
					img, err := png.Decode(&out)
					if err != nil || mime != "image/png" || img.Bounds().Dx() != w || img.Bounds().Dy() != h {
						t.Fatalf("reported dimensions disagree with PNG %v", err)
					}
					t.Logf("%dx%d", w, h)
					if w != tc.w || h != tc.h {
						t.Fatalf("got %dx%d want %dx%d", w, h, tc.w, tc.h)
					}
					if tc.name == "phone-orientation" {
						r, _, b, _ := img.At(10, 5).RGBA()
						r2, _, b2, _ := img.At(10, 35).RGBA()
						if r <= b || b2 <= r2 {
							t.Fatal("wrong rotation")
						}
					}
					if tc.name == "transparent" {
						_, _, _, a := img.At(3, 3).RGBA()
						if a != 0 {
							t.Fatal("PNG transparency lost")
						}
					}
				})
			}
		})
	}
}

func TestMagickAvailability(t *testing.T) {
	exe := os.Getenv("NVL_TEST_MAGICK")
	if exe == "" {
		t.Skip("set NVL_TEST_MAGICK to the absolute executable path")
	}
	p := processor.Magick{Executable: exe, TempDir: t.TempDir(), PolicyDir: os.Getenv("NVL_MAGICK_POLICY")}
	for _, format := range []media.ImageFormat{media.JPEG, media.PNG, media.WebP, media.AVIF} {
		t.Run(string(format), func(t *testing.T) {
			if err := p.CheckFormat(context.Background(), format); err != nil {
				t.Fatalf("%s readiness failed: %v", format, err)
			}
			var buf bytes.Buffer
			w, h, m, err := p.Convert(context.Background(), bytes.NewReader(imageFixture(t, 48, 32)), &buf, media.Conversion{Label: "thumb", Format: format, MaxWidth: 24, MaxHeight: 24, Quality: 80})
			if err != nil {
				t.Fatalf("local codec unavailable or failed: %v", err)
			}
			if m != "image/"+string(format) || w != 24 || h != 16 || buf.Len() == 0 {
				t.Fatalf("got %dx%d %s %d", w, h, m, buf.Len())
			}
			if format == media.WebP || format == media.AVIF {
				w, h, m, err = p.Convert(context.Background(), &buf, io.Discard, media.Conversion{Label: "thumb", Format: media.PNG, MaxWidth: 24, MaxHeight: 24, Quality: 80})
				if err != nil || w != 24 || h != 16 || m != "image/png" {
					t.Fatalf("%s read failed %v", format, err)
				}
			}
		})
	}
}
