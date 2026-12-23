package processor_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	"image/png"
	"io"
	"math"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestGeometryMatrix(t *testing.T) {
	eachImageProcessor(t, func(t *testing.T, p media.Processor) {
		for _, size := range [][4]int{{1, 1, 7, 9}, {1, 127, 13, 7}, {127, 1, 7, 13}, {2, 11, 1, 3}, {11, 2, 3, 1}, {319, 241, 13, 19}, {384, 257, 17, 19}, {22, 11, 15, 12}, {15, 16, 14, 15}, {16, 15, 15, 14}} {
			for _, crop := range []bool{false, true} {
				for _, format := range []media.ImageFormat{media.JPEG, media.PNG} {
					for _, nonseek := range []bool{false, true} {
						w, h, mw, mh := size[0], size[1], size[2], size[3]
						t.Run(fmt.Sprintf("%dx%d-to-%dx%d/crop-%t/%s/stream-%t", w, h, mw, mh, crop, format, nonseek), func(t *testing.T) {
							src := image.NewNRGBA(image.Rect(0, 0, w, h))
							for i := range src.Pix {
								src.Pix[i] = []byte{241, 60, 98, 128}[i%4]
							}
							var buf, out bytes.Buffer
							if e := png.Encode(&buf, src); e != nil {
								t.Fatal(e)
							}
							var r io.Reader = bytes.NewReader(buf.Bytes())
							if nonseek {
								r = &buf
							}
							c := media.Conversion{MaxWidth: mw, MaxHeight: mh, Format: format, Quality: 100, Fit: media.FitInside}
							// Exact expected dimensions for these fixtures. A binary
							// float scale makes 22x11 -> 15x7.5 fall below the tie.
							dims := map[[4]int][2]int{
								{1, 1, 7, 9}: {1, 1}, {1, 127, 13, 7}: {1, 7}, {127, 1, 7, 13}: {7, 1},
								{2, 11, 1, 3}: {1, 3}, {11, 2, 3, 1}: {3, 1}, {319, 241, 13, 19}: {13, 10},
								{384, 257, 17, 19}: {17, 11}, {22, 11, 15, 12}: {15, 8},
								{15, 16, 14, 15}: {14, 15}, {16, 15, 15, 14}: {15, 14},
							}[size]
							wantW, wantH := dims[0], dims[1]
							if crop {
								c.Fit = media.FitCrop
								wantW, wantH = mw, mh
							}
							ow, oh, mime, e := p.Convert(context.Background(), r, &out, c)
							if e != nil {
								t.Fatal(e)
							}
							im, codec, e := image.Decode(&out)
							if e != nil || codec != string(format) || mime != "image/"+codec || ow != wantW || oh != wantH || im.Bounds().Dx() != ow || im.Bounds().Dy() != oh {
								t.Fatalf("size %dx%d want %dx%d mime %s codec %s err %v", ow, oh, wantW, wantH, mime, codec, e)
							}
							value := color.NRGBAModel.Convert(im.At(ow/2, oh/2)).(color.NRGBA)
							want := color.NRGBA{241, 60, 98, 128}
							if format == media.JPEG {
								want = color.NRGBA{248, 157, 176, 255}
							}
							for _, pair := range [][2]uint8{{value.R, want.R}, {value.G, want.G}, {value.B, want.B}, {value.A, want.A}} {
								if math.Abs(float64(pair[0])-float64(pair[1])) > 4 {
									t.Fatalf("unexpected color %+v want %+v", value, want)
								}
							}
						})
					}
				}
			}
		}
	})
}
