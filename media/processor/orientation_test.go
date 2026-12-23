package processor_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

// Four unequal corners let us verify mirrors as well as rotation. Include
// a non-EXIF APP1 block before the EXIF header, as seen in XMP-tagged JPEGs.
func taggedJPEG(t *testing.T, order binary.ByteOrder, orientation uint16, offset uint32) []byte {
	t.Helper()
	src := image.NewGray(image.Rect(0, 0, 48, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 48; x++ {
			src.SetGray(x, y, color.Gray{Y: uint8(32 + 64*(x/24+2*(y/16)))})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, src, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	header := make([]byte, 26)
	if order == binary.LittleEndian {
		copy(header, "II")
	} else {
		copy(header, "MM")
	}
	order.PutUint16(header[2:], 42)
	order.PutUint32(header[4:], offset)
	order.PutUint16(header[8:], 1)
	order.PutUint16(header[10:], 0x112)
	order.PutUint16(header[12:], 3)
	order.PutUint32(header[14:], 1)
	order.PutUint16(header[18:], orientation)
	data := []byte{0xff, 0xd8, 0xff, 0xe1, 0, 5, 'X', 'M', 'P', 0xff, 0xe1, 0, 34, 'E', 'x', 'i', 'f', 0, 0}
	data = append(data, header...)
	return append(data, b.Bytes()[2:]...)
}

func TestJPEGOrientation(t *testing.T) {
	for _, order := range []binary.ByteOrder{binary.BigEndian, binary.LittleEndian} {
		for i, want := range []string{"1234", "1234", "2143", "4321", "3412", "1324", "3142", "4231", "2413", "1234"} {
			t.Run(fmt.Sprintf("%s/%d", order, i), func(t *testing.T) {
				data := taggedJPEG(t, order, uint16(i), 8)
				var out bytes.Buffer
				w, h, _, err := (processor.Image{}).Convert(context.Background(), bytes.NewReader(data), &out, media.Conversion{MaxWidth: 64, MaxHeight: 64, Format: media.PNG, Quality: 90})
				if err != nil {
					t.Fatal(err)
				}
				im, err := png.Decode(&out)
				if err != nil {
					t.Fatal(err)
				}
				var corners []byte
				for _, y := range []int{2, h - 3} {
					for _, x := range []int{2, w - 3} {
						value := color.GrayModel.Convert(im.At(x, y)).(color.Gray).Y
						corners = append(corners, '1'+value/64)
					}
				}
				if string(corners) != want || (w < h) != (i >= 5 && i <= 8) {
					t.Errorf("orientation %d got %dx%d %s want %s", i, w, h, corners, want)
				}
			})
		}
	}
}
func TestJPEGOrientationBeforeCropAndBadOffset(t *testing.T) {
	for _, offset := range []uint32{8, 0xffffffff, 25} {
		data := taggedJPEG(t, binary.BigEndian, 6, offset)
		var out bytes.Buffer
		_, _, _, err := (processor.Image{}).Convert(context.Background(), bytes.NewReader(data), &out, media.Conversion{MaxWidth: 16, MaxHeight: 16, Fit: media.FitCrop, Format: media.PNG, Quality: 90})
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(&out)
		if err != nil {
			t.Fatal(err)
		}
		value := color.GrayModel.Convert(img.At(2, 2)).(color.Gray).Y / 64
		if (offset == 8 && value != 2) || (offset != 8 && value != 0) {
			t.Fatalf("offset %d unexpected top-left quadrant %d", offset, value)
		}
	}
}
