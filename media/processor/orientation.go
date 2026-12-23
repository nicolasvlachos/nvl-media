package processor

import (
	"bufio"
	"encoding/binary"
	"image"
	"image/color"
	"io"
)

// jpegOrientation reads the primary EXIF directory before the first scan.
// Missing or malformed orientation falls back to the stored pixels.
func jpegOrientation(src io.Reader) uint16 {
	orientation := uint16(1)
	jpegSegments(src, func(marker byte, data []byte) bool {
		if marker != 0xe1 || len(data) < 6 || string(data[:6]) != "Exif\x00\x00" {
			return true
		}
		orientation = tiffOrientation(data[6:])
		return false
	})
	return orientation
}

// jpegSegments visits the metadata before the first scan until visit returns
// false. Limit inspection to 1 MiB and one segment at a time.
func jpegSegments(src io.Reader, visit func(marker byte, data []byte) bool) {
	r := bufio.NewReader(io.LimitReader(src, 1<<20))
	var pair [2]byte
	if _, err := io.ReadFull(r, pair[:]); err != nil || pair != [2]byte{0xff, 0xd8} {
		return
	}
	for {
		marker, err := r.ReadByte()
		if err != nil || marker != 0xff {
			return
		}
		for marker == 0xff {
			marker, err = r.ReadByte()
			if err != nil {
				return
			}
		}
		if marker == 0xda || marker == 0xd9 {
			return
		}
		if marker == 0x01 || marker >= 0xd0 && marker <= 0xd7 {
			continue
		}
		if _, err = io.ReadFull(r, pair[:]); err != nil {
			return
		}
		size := int(binary.BigEndian.Uint16(pair[:])) - 2
		if size < 0 {
			return
		}
		// Only application segments hold metadata.
		if marker < 0xe0 || marker > 0xef {
			if _, err = r.Discard(size); err != nil {
				return
			}
			continue
		}
		data := make([]byte, size)
		if _, err = io.ReadFull(r, data); err != nil || !visit(marker, data) {
			return
		}
	}
}

func tiffOrientation(data []byte) uint16 {
	if len(data) < 10 {
		return 1
	}
	var order binary.ByteOrder
	switch string(data[:2]) {
	case "MM":
		order = binary.BigEndian
	case "II":
		order = binary.LittleEndian
	default:
		return 1
	}
	offset := order.Uint32(data[4:])
	if order.Uint16(data[2:]) != 42 || offset < 8 || offset > uint32(len(data)-2) {
		return 1
	}
	directory := data[offset:]
	count := int(order.Uint16(directory))
	entries := directory[2:]
	if count > len(entries)/12 {
		return 1
	}
	for i := 0; i < count; i++ {
		v := entries[i*12:]
		// Orientation is one inline SHORT. Never follow secondary directories.
		if order.Uint16(v) == 0x112 && order.Uint16(v[2:]) == 3 && order.Uint32(v[4:]) == 1 {
			if n := order.Uint16(v[8:]); n >= 1 && n <= 8 {
				return n
			}
			return 1
		}
	}
	return 1
}

// orientedImage maps upright display coordinates back to source coordinates.
// This keeps rotation ahead of cropping without a second full-size pixel buffer.
type orientedImage struct {
	image.Image
	orientation uint16
}

func (im orientedImage) Bounds() image.Rectangle {
	b := im.Image.Bounds()
	if im.orientation >= 5 {
		return image.Rect(0, 0, b.Dy(), b.Dx())
	}
	return image.Rect(0, 0, b.Dx(), b.Dy())
}
func (im orientedImage) At(x, y int) color.Color {
	b := im.Image.Bounds()
	w, h := b.Dx(), b.Dy()
	switch im.orientation {
	case 2:
		x = w - 1 - x
	case 3:
		x, y = w-1-x, h-1-y
	case 4:
		y = h - 1 - y
	case 5:
		x, y = y, x
	case 6:
		x, y = y, h-1-x
	case 7:
		x, y = w-1-y, h-1-x
	case 8:
		x, y = w-1-y, x
	}
	return im.Image.At(b.Min.X+x, b.Min.Y+y)
}
