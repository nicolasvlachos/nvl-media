package processor

import (
	"bytes"
	"encoding/binary"
	"image/color"
	"os"
	"testing"
)

func FuzzOrientation(f *testing.F) {
	f.Add([]byte("II*\x00\x08\x00\x00\x00\x01\x00\x12\x01\x03\x00\x01\x00\x00\x00\x06\x00\x00\x00"))
	f.Add([]byte("MM"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 65520 {
			return
		}
		h := binary.BigEndian.AppendUint16([]byte{255, 216, 255, 225}, uint16(len(b)+8))
		h = append(h, []byte("Exif\x00\x00")...)
		n := jpegOrientation(bytes.NewReader(append(h, b...)))
		if n < 1 || n > 8 || n != tiffOrientation(b) {
			t.Fatalf("orientation %d", n)
		}
	})
}

// Profiles come from untrusted files. Reading one must never panic, and any
// profile that is accepted must give a usable color.
func FuzzColorProfile(f *testing.F) {
	png, err := os.ReadFile("srgb.png")
	if err != nil {
		f.Fatal(err)
	}
	icc := embeddedProfile(bytes.NewReader(png), "png")
	if profileMode(icc) != "RGB " || newToSRGB(icc) != nil {
		f.Fatal("the embedded profile is not sRGB")
	}
	f.Add(icc)
	// Exchanging two primaries gives a valid profile that needs converting.
	swapped := bytes.Replace(bytes.Replace(bytes.Replace(icc, []byte("rXYZ"), []byte("tXYZ"), 1), []byte("gXYZ"), []byte("rXYZ"), 1), []byte("tXYZ"), []byte("gXYZ"), 1)
	if newToSRGB(swapped) == nil {
		f.Fatal("changed profile ignored")
	}
	f.Add(swapped)
	f.Fuzz(func(t *testing.T, b []byte) {
		embeddedProfile(bytes.NewReader(b), "png")
		embeddedProfile(bytes.NewReader(append([]byte{0xff, 0xd8}, b...)), "jpeg")
		if c := newToSRGB(b); c != nil {
			for _, v := range []uint8{0, 1, 128, 255} {
				if _, _, _, a := c.convert(color.NRGBA{v, 255 - v, v, 200}).RGBA(); a != 200*0x101 {
					t.Fatal("alpha changed")
				}
			}
		}
	})
}
