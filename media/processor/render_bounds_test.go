package processor_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

func renderPixels(t *testing.T, p media.Processor, src []byte, fit media.Fit, w, h, wantW, wantH int) image.Image {
	t.Helper()
	var out bytes.Buffer
	width, height, m, e := p.Convert(context.Background(), bytes.NewReader(src), &out, media.Conversion{Fit: fit, MaxWidth: w, MaxHeight: h, Format: media.PNG, Quality: 90})
	if e != nil {
		t.Fatalf("render failed: %v", e)
	}
	img, e := png.Decode(&out)
	if e != nil || m != "image/png" || width != wantW || height != wantH || img.Bounds().Dx() != width || img.Bounds().Dy() != height {
		t.Fatalf("got %dx%d %s expected %dx%d, err=%v", width, height, m, wantW, wantH, e)
	}
	return img
}

func TestCropBounds(t *testing.T) {
	eachImageProcessor(t, func(t *testing.T, p media.Processor) {
		for _, v := range []struct {
			name         string
			sw, sh, w, h int
		}{
			{"wide-below", 960, 50, 512, 512}, {"wide-above", 1000, 50, 512, 512}, {"tall-below", 50, 960, 512, 512}, {"tall-above", 50, 1000, 512, 512},
			{"small-banner", 1600, 80, 256, 256}, {"poster", 120, 1800, 768, 768}, {"timeline", 1000, 12, 128, 128}, {"ribbon", 12, 1000, 128, 128},
			{"single-row", 101, 1, 100, 100}, {"single-column", 1, 101, 100, 100}, {"one-square", 1, 1, 127, 83}, {"odd", 59, 101, 31, 23},
		} {
			t.Run(v.name, func(t *testing.T) {
				src := image.NewNRGBA(image.Rect(0, 0, v.sw, v.sh))
				for y := range v.sh {
					for x := range v.sw {
						px := color.NRGBA{B: 255, A: 255}
						if x >= v.sw/4 && x <= 3*v.sw/4 && y >= v.sh/4 && y <= 3*v.sh/4 {
							px = color.NRGBA{R: 255, A: 255}
						}
						src.SetNRGBA(x, y, px)
					}
				}
				var data bytes.Buffer
				if e := png.Encode(&data, src); e != nil {
					t.Fatal(e)
				}
				result := renderPixels(t, p, data.Bytes(), media.FitCrop, v.w, v.h, v.w, v.h)
				r, _, b, a := result.At(v.w/2, v.h/2).RGBA()
				if r <= b || a < 64000 {
					t.Fatalf("wrong center pixel %d,%d,%d", r, b, a)
				}
			})
		}
	})
}

func TestOrientedFit(t *testing.T) {
	eachImageProcessor(t, func(t *testing.T, p media.Processor) {
		for _, order := range []binary.ByteOrder{binary.BigEndian, binary.LittleEndian} {
			for i, want := range []string{"1234", "2143", "4321", "3412", "1324", "3142", "4231", "2413"} {
				t.Run(fmt.Sprintf("%s/%d", order, i+1), func(t *testing.T) {
					raw := taggedJPEG(t, order, uint16(i+1), 8)
					// Remove the unrelated APP1 block in this particular fixture.
					raw = append([]byte{0xff, 0xd8}, raw[9:]...)
					w, h := 23, 15
					if i >= 4 {
						w, h = 15, 23
					}
					img := renderPixels(t, p, raw, media.FitInside, 23, 23, w, h)
					got := ""
					for _, y := range []int{2, h - 3} {
						for _, x := range []int{2, w - 3} {
							v := color.GrayModel.Convert(img.At(x, y)).(color.Gray).Y
							got += string(rune('1' + v/64))
						}
					}
					if got != want {
						t.Fatalf("ordered corners %s expected %s", got, want)
					}
				})
			}
		}
	})
}

func TestFitBounds(t *testing.T) {
	eachImageProcessor(t, func(t *testing.T, p media.Processor) {
		for _, v := range []struct{ w, h, mw, mh, tw, th int }{
			{3, 2, 2, 2, 2, 1}, {11, 7, 3, 2, 3, 2}, {55, 22, 10, 3, 8, 3}, {22, 55, 3, 10, 3, 8},
			{113, 1, 1, 100, 1, 1}, {1, 113, 100, 1, 1, 1}, {1, 1, 1, 1, 1, 1}, {300, 201, 101, 67, 100, 67},
			{9999, 2, 100, 5, 100, 1}, {2, 9999, 5, 100, 1, 100}, {255, 255, 255, 255, 255, 255}, {15, 13, 16, 12, 14, 12},
		} {
			t.Run(fmt.Sprintf("%dx%d-in-%dx%d", v.w, v.h, v.mw, v.mh), func(t *testing.T) {
				renderPixels(t, p, imageFixture(t, v.w, v.h), media.FitInside, v.mw, v.mh, v.tw, v.th)
			})
		}
	})
}
