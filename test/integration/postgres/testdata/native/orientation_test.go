package native_test

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestOrientationRoundTrip(t *testing.T) {
	// Mark the four quadrants with separated luma values so codec noise
	// cannot disguise a flipped, rotated or double-oriented output.
	im := image.NewGray(image.Rect(0, 0, 96, 64))
	for y := range 64 {
		for x := range 96 {
			im.SetGray(x, y, color.Gray{Y: uint8(32 + 64*(x/48+2*(y/32)))})
		}
	}
	var imageData bytes.Buffer
	if err := jpeg.Encode(&imageData, im, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	for i, corners := range []string{"1234", "2143", "4321", "3412", "1324", "3142", "4231", "2413"} {
		exif := []byte{0xff, 0xd8, 0xff, 0xe1, 0, 34, 'E', 'x', 'i', 'f', 0, 0, 'M', 'M', 0, 42, 0, 0, 0, 8, 0, 1, 1, 18, 0, 3, 0, 0, 0, 1, 0, byte(i + 1), 0, 0, 0, 0, 0, 0}
		raw := append(exif, imageData.Bytes()[2:]...)
		for _, format := range []media.ImageFormat{media.AVIF, media.WebP} {
			for _, fit := range []media.Fit{media.FitInside, media.FitCrop} {
				t.Run(fmt.Sprintf("%s/%d/%s", format, i+1, fit), func(t *testing.T) {
					p := worker(t)
					w, h := 48, 32
					if i >= 4 {
						w, h = h, w
					}
					if fit == media.FitCrop {
						w, h = 33, 31
					}
					mw, mh := 48, 48
					if fit == media.FitCrop {
						mw, mh = w, h
					}
					encoded := render(t, p, bytes.NewReader(raw), format, fit, 95, mw, mh, w, h)
					probe(t, encoded, format, w, h)
					decoded := render(t, p, bytes.NewReader(encoded), media.PNG, media.FitInside, 100, 64, 64, w, h)
					out, e := png.Decode(bytes.NewReader(decoded))
					if e != nil {
						t.Fatal(e)
					}
					var got []byte
					for _, y := range []int{4, h - 5} {
						for _, x := range []int{4, w - 5} {
							lum := color.GrayModel.Convert(out.At(x, y)).(color.Gray).Y
							got = append(got, '1'+lum/64)
						}
					}
					if string(got) != corners {
						t.Fatalf("quadrants %s expected %s", got, corners)
					}
				})
			}
		}
	}
}

type interrupted struct{}

func (interrupted) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

type partial struct{}

func (partial) Write(p []byte) (int, error) { return len(p) - 1, nil }

type disconnected struct{}

func (disconnected) Write(p []byte) (int, error) { return 0, io.ErrClosedPipe }

func TestInterruptedImage(t *testing.T) {
	for _, format := range []media.ImageFormat{media.AVIF, media.WebP} {
		for _, which := range []string{"empty", "partial-header", "cut-after-header", "interrupted-source", "full-source-error", "short-write", "failed-write", "empty-quality"} {
			t.Run(string(format)+"/"+which, func(t *testing.T) {
				p := worker(t)
				data := solid(t, 36, 23, color.NRGBA{42, 23, 200, 255})
				src := render(t, p, bytes.NewReader(data), format, media.FitInside, 92, 36, 23, 36, 23)
				var r io.Reader = bytes.NewReader(src)
				var buf bytes.Buffer
				var dst io.Writer = &buf
				var want error
				q := 91
				switch which {
				case "empty":
					r = bytes.NewReader(nil)
					want = media.ErrLimit
				case "partial-header":
					r = bytes.NewReader(src[:10])
				case "cut-after-header":
					r = bytes.NewReader(src[:16])
				case "interrupted-source":
					r = io.MultiReader(bytes.NewReader(src[:19]), interrupted{})
					want = io.ErrUnexpectedEOF
				case "full-source-error":
					r = io.MultiReader(bytes.NewReader(src), interrupted{})
					want = io.ErrUnexpectedEOF
				case "short-write":
					dst = partial{}
					want = io.ErrShortWrite
				case "failed-write":
					dst = disconnected{}
					want = io.ErrClosedPipe
				case "empty-quality":
					q = 0
					want = media.ErrInvalid
				}
				w, h, mime, e := p.Convert(t.Context(), r, dst, media.Conversion{MaxWidth: 21, MaxHeight: 21, Quality: q, Format: format})
				if e == nil || want != nil && !errors.Is(e, want) || w != 0 || h != 0 || mime != "" || buf.Len() != 0 {
					t.Fatalf("unexpected result %dx%d %s of %d bytes, err=%v", w, h, mime, buf.Len(), e)
				}
			})
		}
	}
}
