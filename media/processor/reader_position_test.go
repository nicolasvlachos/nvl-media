package processor_test

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

// Each reader exposes the same green frame from its current position.
// A seekable container may also hold a different image before this frame.
func TestReaderPosition(t *testing.T) {
	encode := func(codec media.ImageFormat, c color.NRGBA) []byte {
		im := image.NewNRGBA(image.Rect(0, 0, 23, 11))
		for i := range 23 {
			for j := range 11 {
				im.SetNRGBA(i, j, c)
			}
		}
		var data bytes.Buffer
		var e error
		if codec == media.JPEG {
			e = jpeg.Encode(&data, im, &jpeg.Options{Quality: 100})
		} else {
			e = png.Encode(&data, im)
		}
		if e != nil {
			t.Fatal(e)
		}
		return data.Bytes()
	}
	eachImageProcessor(t, func(t *testing.T, p media.Processor) {
		for _, in := range []media.ImageFormat{media.PNG, media.JPEG} {
			first := encode(in, color.NRGBA{R: 230, G: 10, B: 10, A: 255})
			frame := encode(in, color.NRGBA{R: 10, G: 230, B: 10, A: 255})
			for _, out := range []media.ImageFormat{media.PNG, media.JPEG} {
				for _, fit := range []media.Fit{media.FitInside, media.FitCrop} {
					for _, container := range []string{"plain", "offset", "second-frame"} {
						for _, reader := range []string{"seek", "stream", "section"} {
							t.Run(fmt.Sprintf("%s-%s/%s/%s/%s", in, out, fit, container, reader), func(t *testing.T) {
								var prefix []byte
								switch container {
								case "offset":
									prefix = []byte("fixture-header\n")
								case "second-frame":
									prefix = first
								}
								raw := append(bytes.Clone(prefix), frame...)
								seek := bytes.NewReader(raw)
								if _, e := seek.Seek(int64(len(prefix)), io.SeekStart); e != nil {
									t.Fatal(e)
								}
								var r io.Reader = seek
								if reader == "stream" {
									r = struct{ io.Reader }{seek}
								}
								if reader == "section" {
									r = io.NewSectionReader(seek, int64(len(prefix)), int64(len(frame)))
								}
								var buf bytes.Buffer
								w, h, m, e := p.Convert(t.Context(), r, &buf, media.Conversion{Fit: fit, MaxWidth: 12, MaxHeight: 9, Quality: 100, Format: out})
								if e != nil {
									t.Fatalf("current frame failed: %v", e)
								}
								dst, f, e := image.Decode(&buf)
								wantH := 6
								if fit == media.FitCrop {
									wantH = 9
								}
								if e != nil || w != 12 || h != wantH || f != string(out) || m != "image/"+f || dst.Bounds().Dx() != w || dst.Bounds().Dy() != h {
									t.Fatalf("unexpected output %dx%d %s %v", w, h, m, e)
								}
								v := color.NRGBAModel.Convert(dst.At(w/2, h/2)).(color.NRGBA)
								if v.G < 210 || v.R > 25 || v.B > 25 || v.A != 255 {
									t.Fatalf("expected current green frame, got %+v", v)
								}
							})
						}
					}
				}
			}
		}
	})
}
