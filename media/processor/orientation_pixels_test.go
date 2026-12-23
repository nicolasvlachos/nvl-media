package processor_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

func TestOrientedCrops(t *testing.T) {
	eachImageProcessor(t, func(t *testing.T, p media.Processor) {
		for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
			for i, corners := range []string{"1234", "2143", "4321", "3412", "1324", "3142", "4231", "2413"} {
				for _, aspect := range []string{"landscape", "portrait"} {
					t.Run(fmt.Sprintf("%s/%d/%s", order, i+1, aspect), func(t *testing.T) {
						raw := taggedJPEG(t, order, uint16(i+1), 8)
						raw = append([]byte{0xff, 0xd8}, raw[9:]...)
						w, h := 27, 19
						if aspect == "portrait" {
							w, h = h, w
						}
						img := renderPixels(t, p, raw, media.FitCrop, w, h, w, h)
						got := ""
						for _, y := range []int{3, h - 4} {
							for _, x := range []int{3, w - 4} {
								v := color.GrayModel.Convert(img.At(x, y)).(color.Gray).Y
								got += string(rune('1' + v/64))
							}
						}
						if got != corners {
							t.Fatalf("quadrants %s expected %s", got, corners)
						}
					})
				}
			}
		}
	})
}

func TestPixelTieBreak(t *testing.T) {
	eachImageProcessor(t, func(t *testing.T, p media.Processor) {
		for _, n := range []int{2, 3, 4, 5, 20, 21, 64, 65, 101, 200} {
			for _, axis := range []string{"x", "y"} {
				t.Run(fmt.Sprintf("%s-%d", axis, n), func(t *testing.T) {
					w, h := n, 1
					if axis == "y" {
						w, h = 1, n
					}
					im := image.NewNRGBA(image.Rect(0, 0, w, h))
					for i := range n {
						x, y := i, 0
						if axis == "y" {
							x, y = y, x
						}
						px := color.NRGBA{B: 235, A: 255}
						if i == (n-1)/2 {
							px = color.NRGBA{R: 245, A: 170}
						}
						im.SetNRGBA(x, y, px)
					}
					var buf bytes.Buffer
					if e := png.Encode(&buf, im); e != nil {
						t.Fatal(e)
					}
					img := renderPixels(t, p, buf.Bytes(), media.FitCrop, 17, 17, 17, 17)
					for _, point := range [][2]int{{0, 0}, {8, 8}, {16, 16}} {
						c := color.NRGBAModel.Convert(img.At(point[0], point[1])).(color.NRGBA)
						if c.R < 225 || c.B > 20 || c.A < 168 || c.A > 172 {
							t.Fatalf("center/tie or transparency drift %v", c)
						}
					}
				})
			}
		}
	})
}
