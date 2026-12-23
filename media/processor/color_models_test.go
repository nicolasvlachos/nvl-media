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

func TestColorModels(t *testing.T) {
	eachImageProcessor(t, func(t *testing.T, p media.Processor) {
		for _, model := range []string{"palette", "nrgba", "nrgba64"} {
			for _, alpha := range []uint8{0, 1, 63, 127, 128, 192, 254, 255} {
				for _, format := range []media.ImageFormat{media.JPEG, media.PNG} {
					for _, crop := range []bool{false, true} {
						t.Run(fmt.Sprintf("%s/%d/%s/crop-%t", model, alpha, format, crop), func(t *testing.T) {
							rect := image.Rect(0, 0, 9, 6)
							c := color.NRGBA{R: 0, G: 0, B: 0, A: alpha}
							var src image.Image
							switch model {
							case "palette":
								src = image.NewPaletted(rect, color.Palette{c, color.White})
							case "nrgba":
								im := image.NewNRGBA(rect)
								for y := 0; y < 6; y++ {
									for x := 0; x < 9; x++ {
										im.SetNRGBA(x, y, c)
									}
								}
								src = im
							case "nrgba64":
								im := image.NewNRGBA64(rect)
								for y := 0; y < 6; y++ {
									for x := 0; x < 9; x++ {
										im.SetNRGBA64(x, y, color.NRGBA64{A: uint16(alpha) * 257})
									}
								}
								src = im
							}
							var b, out bytes.Buffer
							if e := png.Encode(&b, src); e != nil {
								t.Fatal(e)
							}
							target := media.Conversion{Label: "tr", MaxWidth: 6, MaxHeight: 7, Format: format, Fit: media.FitInside, Quality: 100}
							wantH := 4
							if crop {
								target.Fit = media.FitCrop
								wantH = 7
							}
							w, h, mime, e := p.Convert(context.Background(), io.LimitReader(&b, int64(b.Len())), &out, target)
							if e != nil {
								t.Fatal(e)
							}
							img, kind, e := image.Decode(&out)
							if e != nil || w != 6 || h != wantH || mime != "image/"+string(format) || kind != string(format) || img.Bounds().Size() != image.Pt(6, wantH) {
								t.Fatal("geometry or encoding", w, h, mime, kind, e)
							}
							for _, pt := range []image.Point{{0, 0}, {3, h / 2}, {5, h - 1}} {
								r, g, b, a := img.At(pt.X, pt.Y).RGBA()
								if format == media.PNG {
									if math.Abs(float64(a)/257-float64(alpha)) > 1 {
										t.Fatalf("alpha got %d want %d", a>>8, alpha)
									}
								} else {
									for _, ch := range []uint32{r, g, b} {
										if math.Abs(float64(ch)/257-float64(255-alpha)) > 3 || a != 65535 {
											t.Fatalf("flat grey channel got %d want %d", ch>>8, 255-alpha)
										}
									}
								}
							}
						})
					}
				}
			}
		}
	})
}
