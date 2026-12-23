package processor

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"image/color"
	"io"
	"math"
	"sync"
)

// Thumbnails carry no color profile, so browsers show them as sRGB. Photos
// from phones and cameras often use a wider space, which looks dull unless
// the colors are converted before the profile is removed.

const maxProfile = 1 << 20

// embeddedProfile returns the ICC profile of a JPEG or PNG, or nil. Limit
// inspection to the metadata at the start of the file, as for orientation.
func embeddedProfile(src io.Reader, format string) []byte {
	switch format {
	case "jpeg":
		return jpegProfile(src)
	case "png":
		return pngProfile(src)
	}
	return nil
}

func jpegProfile(src io.Reader) []byte {
	const name = "ICC_PROFILE\x00"
	var parts [256][]byte
	var total, found int
	jpegSegments(src, func(marker byte, data []byte) bool {
		if marker != 0xe2 || len(data) < len(name)+2 || string(data[:len(name)]) != name {
			return true
		}
		number, count := int(data[len(name)]), int(data[len(name)+1])
		if number < 1 || number > count || total != 0 && count != total || parts[number] != nil {
			total, found = 0, 0
			return false
		}
		parts[number], total = data[len(name)+2:], count
		found++
		return found < total
	})
	if total == 0 || found != total {
		return nil
	}
	return bytes.Join(parts[1:total+1], nil)
}

func pngProfile(src io.Reader) []byte {
	r := bufio.NewReader(io.LimitReader(src, maxProfile))
	if _, err := r.Discard(8); err != nil {
		return nil
	}
	for {
		var head [8]byte
		if _, err := io.ReadFull(r, head[:]); err != nil {
			return nil
		}
		size := binary.BigEndian.Uint32(head[:])
		if kind := string(head[4:]); size > maxProfile || kind == "IDAT" || kind == "IEND" {
			return nil
		} else if kind != "iCCP" {
			if _, err := r.Discard(int(size) + 4); err != nil {
				return nil
			}
			continue
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(r, data); err != nil {
			return nil
		}
		// A name, a zero byte and the compression method precede the data.
		end := bytes.IndexByte(data, 0)
		if end < 0 || end+2 > len(data) {
			return nil
		}
		z, err := zlib.NewReader(bytes.NewReader(data[end+2:]))
		if err != nil {
			return nil
		}
		defer z.Close()
		profile, err := io.ReadAll(io.LimitReader(z, maxProfile+1))
		if err != nil || len(profile) > maxProfile {
			return nil
		}
		return profile
	}
}

// profileMode returns the profile's color type, such as "RGB ", or an empty
// string when the header is not valid.
func profileMode(profile []byte) string {
	if len(profile) < 132 || uint64(binary.BigEndian.Uint32(profile)) > uint64(len(profile)) || string(profile[36:40]) != "acsp" {
		return ""
	}
	return string(profile[16:20])
}

// toSRGB converts from an RGB profile made of primaries and tone curves.
// Phones and cameras use this kind. Profiles with lookup tables are ignored.
type toSRGB struct {
	curves [3][]float32
	matrix [3][3]float32
}

// xyzToSRGB maps D50 XYZ, the ICC connection space, to linear sRGB.
var xyzToSRGB = [3][3]float64{
	{3.1338561, -1.6168667, -0.4906146},
	{-0.9787684, 1.9161415, 0.0334540},
	{0.0719453, -0.2289914, 1.4052427},
}

// encodeSRGB maps linear light in [0, 65535] to 16-bit sRGB.
var encodeSRGB = sync.OnceValue(func() *[65536]uint16 {
	var table [65536]uint16
	for i := range table {
		v := float64(i) / 65535
		if v <= .0031308 {
			v *= 12.92
		} else {
			v = 1.055*math.Pow(v, 1/2.4) - .055
		}
		table[i] = uint16(math.Round(v * 65535))
	}
	return &table
})

func decodeSRGB(v float64) float64 {
	if v <= .04045 {
		return v / 12.92
	}
	return math.Pow((v+.055)/1.055, 2.4)
}

// newToSRGB returns nil when the colors need no conversion, or when the
// profile cannot be used. The stored values are then the best choice.
func newToSRGB(profile []byte) *toSRGB {
	if profileMode(profile) != "RGB " || string(profile[20:24]) != "XYZ " {
		return nil
	}
	tags := map[string][]byte{}
	count := binary.BigEndian.Uint32(profile[128:])
	if uint64(count) > uint64(len(profile)-132)/12 {
		return nil
	}
	for i := range int(count) {
		entry := profile[132+12*i:]
		offset, size := uint64(binary.BigEndian.Uint32(entry[4:])), uint64(binary.BigEndian.Uint32(entry[8:]))
		if offset+size > uint64(len(profile)) {
			return nil
		}
		tags[string(entry[:4])] = profile[offset : offset+size]
	}
	var t toSRGB
	same := true
	for i, name := range []string{"r", "g", "b"} {
		xyz, curve := tags[name+"XYZ"], toneCurve(tags[name+"TRC"])
		if len(xyz) < 20 || string(xyz[:4]) != "XYZ " || curve == nil {
			return nil
		}
		for row := range 3 {
			var v float64
			for k := range 3 {
				v += xyzToSRGB[row][k] * fixed16(xyz[8+4*k:])
			}
			t.matrix[row][i] = float32(v)
			unit := 0.0
			if row == i {
				unit = 1
			}
			same = same && math.Abs(v-unit) < .005
		}
		t.curves[i] = make([]float32, 65536)
		for j := range t.curves[i] {
			v := curve(float64(j) / 65535)
			if math.IsNaN(v) {
				return nil
			}
			v = min(1, max(0, v))
			t.curves[i][j] = float32(v)
			same = same && math.Abs(v-decodeSRGB(float64(j)/65535)) < .002
		}
	}
	if same {
		return nil
	}
	return &t
}

func (t *toSRGB) convert(c color.Color) color.Color {
	p := color.NRGBA64Model.Convert(c).(color.NRGBA64)
	r, g, b := t.curves[0][p.R], t.curves[1][p.G], t.curves[2][p.B]
	out, table := [3]uint16{}, encodeSRGB()
	for i, m := range t.matrix {
		out[i] = table[int(min(1, max(0, m[0]*r+m[1]*g+m[2]*b))*65535+.5)]
	}
	return color.NRGBA64{R: out[0], G: out[1], B: out[2], A: p.A}
}

func fixed16(b []byte) float64 { return float64(int32(binary.BigEndian.Uint32(b))) / 65536 }

// toneCurve reads an ICC curve that maps a stored value to linear light.
func toneCurve(tag []byte) func(float64) float64 {
	if len(tag) < 12 {
		return nil
	}
	switch string(tag[:4]) {
	case "curv":
		n, data := binary.BigEndian.Uint32(tag[8:]), tag[12:]
		if uint64(n)*2 > uint64(len(data)) {
			return nil
		}
		at := func(i int) float64 { return float64(binary.BigEndian.Uint16(data[2*i:])) }
		switch n {
		case 0:
			return func(v float64) float64 { return v }
		case 1:
			gamma := at(0) / 256
			return func(v float64) float64 { return math.Pow(v, gamma) }
		}
		return func(v float64) float64 {
			x := v * float64(n-1)
			i := min(int(x), int(n)-2)
			return (at(i) + (at(i+1)-at(i))*(x-float64(i))) / 65535
		}
	case "para":
		kind, data := int(binary.BigEndian.Uint16(tag[8:])), tag[12:]
		sizes := []int{1, 3, 4, 5, 7}
		if kind >= len(sizes) || len(data) < 4*sizes[kind] {
			return nil
		}
		// Each kind adds terms to v >= d ? (a*v+b)^g + e : c*v + f.
		var p [7]float64
		for i := range sizes[kind] {
			p[i] = fixed16(data[4*i:])
		}
		g, a, b, c, d, e, f := p[0], p[1], p[2], p[3], p[4], p[5], p[6]
		switch kind {
		case 0:
			a = 1
		case 1, 2:
			if a == 0 {
				return nil
			}
			c, d, e, f = 0, -b/a, c, c
		}
		return func(v float64) float64 {
			if v >= d {
				return math.Pow(a*v+b, g) + e
			}
			return c*v + f
		}
	}
	return nil
}
