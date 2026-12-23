package processor_test

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

var (
	srgbPrimaries = [9]float64{.4360657, .2224884, .0139160, .3851471, .7168732, .0970764, .1430664, .0606079, .7140961}
	p3Primaries   = [9]float64{.5151062, .2411957, -.0010529, .2919617, .6922455, .0418854, .1571503, .0665741, .7843781}
)

func fixed(values ...float64) (b []byte) {
	for _, v := range values {
		b = binary.BigEndian.AppendUint32(b, uint32(int32(math.Round(v*65536))))
	}
	return b
}

func srgbCurve() []byte {
	return append([]byte("para\x00\x00\x00\x00\x00\x03\x00\x00"), fixed(2.4, 1/1.055, .055/1.055, 1/12.92, .04045)...)
}

// tableCurve is the sRGB curve in the sampled form that older profiles use.
func tableCurve() []byte {
	b := binary.BigEndian.AppendUint32([]byte("curv\x00\x00\x00\x00"), 1024)
	for i := range 1024 {
		v := float64(i) / 1023
		if v <= .04045 {
			v /= 12.92
		} else {
			v = math.Pow((v+.055)/1.055, 2.4)
		}
		b = binary.BigEndian.AppendUint16(b, uint16(math.Round(v*65535)))
	}
	return b
}

// profile builds a small ICC profile from published colour constants.
func profile(mode string, primaries [9]float64, curve []byte) []byte {
	type tag struct {
		name string
		data []byte
	}
	xyz := func(v ...float64) []byte { return append([]byte("XYZ \x00\x00\x00\x00"), fixed(v...)...) }
	text := append(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(append(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32([]byte("mluc\x00\x00\x00\x00"), 1), 12), "enUS"...), 8), 28), 0)[:28], "\x00T\x00e\x00s\x00t"...)
	tags := []tag{{"desc", text}, {"cprt", text}, {"wtpt", xyz(.9642, 1, .8249)}}
	if mode == "GRAY" {
		tags = append(tags, tag{"kTRC", curve})
	} else {
		tags = append(tags, tag{"rXYZ", xyz(primaries[:3]...)}, tag{"gXYZ", xyz(primaries[3:6]...)}, tag{"bXYZ", xyz(primaries[6:]...)}, tag{"rTRC", curve}, tag{"gTRC", curve}, tag{"bTRC", curve})
	}
	table := binary.BigEndian.AppendUint32(nil, uint32(len(tags)))
	var data []byte
	for _, v := range tags {
		table = append(table, v.name...)
		table = binary.BigEndian.AppendUint32(table, uint32(128+4+12*len(tags)+len(data)))
		table = binary.BigEndian.AppendUint32(table, uint32(len(v.data)))
		data = append(data, v.data...)
		for len(data)%4 != 0 {
			data = append(data, 0)
		}
	}
	head := make([]byte, 128)
	binary.BigEndian.PutUint32(head, uint32(len(head)+len(table)+len(data)))
	copy(head[8:], "\x04\x00\x00\x00mntr"+mode+"XYZ \x07\xea\x00\x0c\x00\x17\x00\x00\x00\x00\x00\x00acsp")
	copy(head[68:], fixed(.9642, 1, .8249))
	return append(append(head, table...), data...)
}

// tagJPEG stores a profile in one or more APP2 segments.
func tagJPEG(src, icc []byte, parts int) []byte {
	out := append([]byte{}, src[:2]...)
	for i := range parts {
		part := icc[len(icc)*i/parts : len(icc)*(i+1)/parts]
		out = append(out, 0xff, 0xe2)
		out = binary.BigEndian.AppendUint16(out, uint16(len(part)+16))
		out = append(append(out, "ICC_PROFILE\x00"...), byte(i+1), byte(parts))
		out = append(out, part...)
	}
	return append(out, src[2:]...)
}

// tagPNG stores a compressed profile after the image header.
func tagPNG(t *testing.T, src, icc []byte) []byte {
	t.Helper()
	b := bytes.NewBufferString("iCCPtest\x00\x00")
	z := zlib.NewWriter(b)
	if _, e := z.Write(icc); e != nil || z.Close() != nil {
		t.Fatal(e)
	}
	out := append([]byte{}, src[:33]...)
	out = binary.BigEndian.AppendUint32(out, uint32(b.Len()-4))
	out = append(out, b.Bytes()...)
	out = binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(b.Bytes()))
	return append(out, src[33:]...)
}

func solid(w, h int, c color.Color) image.Image {
	var im interface {
		image.Image
		Set(int, int, color.Color)
	}
	switch c.(type) {
	case color.Gray:
		im = image.NewGray(image.Rect(0, 0, w, h))
	default:
		im = image.NewNRGBA(image.Rect(0, 0, w, h))
	}
	for y := range h {
		for x := range w {
			im.Set(x, y, c)
		}
	}
	return im
}

func encoded(t *testing.T, format string, im image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	var e error
	if format == "jpeg" {
		e = jpeg.Encode(&b, im, &jpeg.Options{Quality: 100})
	} else {
		e = png.Encode(&b, im)
	}
	if e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}

func close3(a, b color.NRGBA) bool {
	d := func(x, y uint8) bool { return max(x, y)-min(x, y) <= 3 }
	return d(a.R, b.R) && d(a.G, b.G) && d(a.B, b.B) && d(a.A, b.A)
}

// iPhone photos store Display P3 colours. Thumbnails carry no profile, so the
// colours must be converted to sRGB, which browsers assume.
func TestThumbnailColours(t *testing.T) {
	stored, shown := color.NRGBA{184, 56, 49, 255}, color.NRGBA{200, 40, 40, 255}
	p3 := profile("RGB ", p3Primaries, srgbCurve())
	photo, art := encoded(t, "jpeg", solid(40, 40, stored)), encoded(t, "png", solid(40, 40, stored))
	gray := encoded(t, "jpeg", solid(40, 40, color.Gray{Y: 120}))
	half := color.NRGBA{184, 56, 49, 128}
	damaged := bytes.Clone(p3)
	for i := 132; i < 300; i++ {
		damaged[i] = 0xff
	}
	for name, c := range map[string]struct {
		src  []byte
		want color.NRGBA
	}{
		"jpeg":              {tagJPEG(photo, p3, 1), shown},
		"split profile":     {tagJPEG(photo, p3, 3), shown},
		"png":               {tagPNG(t, art, p3), shown},
		"transparent png":   {tagPNG(t, encoded(t, "png", solid(40, 40, half)), p3), color.NRGBA{200, 40, 40, 128}},
		"sampled curve":     {tagJPEG(photo, profile("RGB ", p3Primaries, tableCurve()), 1), shown},
		"gamma curve":       {tagJPEG(photo, profile("RGB ", p3Primaries, []byte("curv\x00\x00\x00\x00\x00\x00\x00\x01\x01\xcd")), 1), color.NRGBA{213, 60, 57, 255}},
		"srgb":              {tagJPEG(photo, profile("RGB ", srgbPrimaries, srgbCurve()), 1), stored},
		"no profile":        {photo, stored},
		"grey photo":        {tagJPEG(gray, p3, 1), color.NRGBA{120, 120, 120, 255}},
		"grey profile":      {tagJPEG(photo, profile("GRAY", p3Primaries, srgbCurve()), 1), stored},
		"grey profile png":  {tagPNG(t, art, profile("GRAY", p3Primaries, srgbCurve())), stored},
		"truncated profile": {tagJPEG(photo, p3[:200], 1), stored},
		"damaged profile":   {tagJPEG(photo, damaged, 1), stored},
		"empty profile":     {tagJPEG(photo, nil, 1), stored},
	} {
		for tool, make := range map[string]func(*testing.T) media.Processor{
			"go":     func(*testing.T) media.Processor { return processor.Image{} },
			"magick": func(t *testing.T) media.Processor { return magick(t) },
		} {
			t.Run(tool+"/"+name, func(t *testing.T) {
				var b bytes.Buffer
				_, _, _, e := make(t).Convert(context.Background(), bytes.NewReader(c.src), &b, media.Conversion{Label: "x", MaxWidth: 20, MaxHeight: 20, Format: media.PNG, Quality: 90})
				if e != nil {
					t.Fatal(e)
				}
				if bytes.Contains(b.Bytes(), []byte("iCCP")) {
					t.Fatal("the thumbnail kept a profile")
				}
				im, e := png.Decode(&b)
				if e != nil {
					t.Fatal(e)
				}
				if got := pixel(im, 10, 10); !close3(got, c.want) {
					t.Fatalf("got %v, want %v", got, c.want)
				}
			})
		}
	}
}

func TestMagickConvertsHEICColours(t *testing.T) {
	src, e := os.ReadFile(filepath.Join("testdata", "p3.heic"))
	if e != nil {
		t.Fatal(e)
	}
	var b bytes.Buffer
	if _, _, _, e = magick(t).Convert(context.Background(), bytes.NewReader(src), &b, media.Conversion{Label: "x", MaxWidth: 20, MaxHeight: 20, Format: media.PNG, Quality: 90}); e != nil {
		t.Fatal(e)
	}
	im, e := png.Decode(&b)
	if e != nil {
		t.Fatal(e)
	}
	if got := pixel(im, 10, 10); !close3(got, color.NRGBA{218, 0, 26, 255}) {
		t.Fatal(got)
	}
}

// The shared copy of a large photo is converted once, not once per size.
func TestMagickPreparesColoursOnce(t *testing.T) {
	p, recipe := magick(t), media.Conversion{Label: "x", MaxWidth: 20, MaxHeight: 20, Format: media.PNG, Quality: 90}
	src := tagJPEG(encoded(t, "jpeg", solid(400, 400, color.NRGBA{184, 56, 49, 255})), profile("RGB ", p3Primaries, srgbCurve()), 1)
	var shared, final bytes.Buffer
	if ok, e := p.Prepare(context.Background(), bytes.NewReader(src), &shared, []media.Conversion{recipe}); !ok || e != nil {
		t.Fatal(ok, e)
	}
	copied, e := png.Decode(bytes.NewReader(shared.Bytes()))
	if e != nil {
		t.Fatal(e)
	}
	if _, _, _, e = p.Convert(context.Background(), &shared, &final, recipe); e != nil {
		t.Fatal(e)
	}
	im, e := png.Decode(&final)
	if e != nil {
		t.Fatal(e)
	}
	for _, got := range []color.NRGBA{pixel(copied, 20, 20), pixel(im, 10, 10)} {
		if !close3(got, color.NRGBA{200, 40, 40, 255}) {
			t.Fatal(got)
		}
	}
}

// A strict worker policy usually permits only image formats, not ICC files.
// Without PNG the colours stay as stored, but thumbnails must still work.
func TestMagickColoursUnderStrictPolicy(t *testing.T) {
	src := tagJPEG(encoded(t, "jpeg", solid(40, 40, color.NRGBA{184, 56, 49, 255})), profile("RGB ", p3Primaries, srgbCurve()), 1)
	for allowed, want := range map[string]color.NRGBA{
		"{JPEG,PNG,INFO}": {200, 40, 40, 255},
		"{JPEG,INFO}":     {184, 56, 49, 255},
	} {
		p := magick(t)
		p.PolicyDir = t.TempDir()
		policy := `<policymap><policy domain="coder" rights="none" pattern="*"/><policy domain="coder" rights="read|write" pattern="` + allowed + `"/></policymap>`
		if e := os.WriteFile(filepath.Join(p.PolicyDir, "policy.xml"), []byte(policy), 0600); e != nil {
			t.Fatal(e)
		}
		var b bytes.Buffer
		if _, _, _, e := p.Convert(context.Background(), bytes.NewReader(src), &b, media.Conversion{Label: "x", MaxWidth: 20, MaxHeight: 20, Format: media.JPEG, Quality: 100}); e != nil {
			t.Fatal(allowed, e)
		}
		im, e := jpeg.Decode(&b)
		if e != nil {
			t.Fatal(e)
		}
		if got := pixel(im, 10, 10); !close3(got, want) {
			t.Fatal(allowed, got)
		}
	}
}
