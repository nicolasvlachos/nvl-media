package processor_test

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

func magick(t *testing.T) processor.Magick {
	t.Helper()
	return processor.Magick{Executable: previewTool(t, "NVL_TEST_MAGICK", "magick"), TempDir: t.TempDir(), PolicyDir: os.Getenv("NVL_MAGICK_POLICY")}
}

// animation has a small first frame at an offset on a larger canvas, as
// optimised GIFs do, and a full second frame in another colour.
func animation(t *testing.T) []byte {
	t.Helper()
	colors := color.Palette{color.Transparent, color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 255, 255}}
	frame := func(r image.Rectangle, c uint8) *image.Paletted {
		m := image.NewPaletted(r, colors)
		for i := range m.Pix {
			m.Pix[i] = c
		}
		return m
	}
	var b bytes.Buffer
	if e := gif.EncodeAll(&b, &gif.GIF{Image: []*image.Paletted{frame(image.Rect(20, 0, 40, 20), 1), frame(image.Rect(0, 0, 40, 20), 2)}, Delay: []int{5, 5}, Config: image.Config{ColorModel: colors, Width: 40, Height: 20}}); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}

func pixel(im image.Image, x, y int) color.NRGBA {
	return color.NRGBAModel.Convert(im.At(x, y)).(color.NRGBA)
}
func near(a, b color.NRGBA) bool {
	d := func(x, y uint8) bool { return x-y < 12 || y-x < 12 }
	return d(a.A, b.A) && (a.A < 12 || d(a.R, b.R) && d(a.G, b.G) && d(a.B, b.B))
}

func TestAnimatedGIFUsesItsFirstFrame(t *testing.T) {
	src := animation(t)
	for name, p := range map[string]func(*testing.T) media.Processor{
		"go":     func(*testing.T) media.Processor { return processor.Image{} },
		"magick": func(t *testing.T) media.Processor { return magick(t) },
	} {
		t.Run(name, func(t *testing.T) {
			p := p(t)
			if e := p.(media.ConversionInputValidator).ValidateInput("image/gif"); e != nil {
				t.Fatal(e)
			}
			for _, c := range []struct {
				media.Conversion
				w, h        int
				left, right color.NRGBA
			}{
				{media.Conversion{Label: "fit", MaxWidth: 20, MaxHeight: 20, Format: media.PNG, Quality: 90}, 20, 10, color.NRGBA{}, color.NRGBA{255, 0, 0, 255}},
				{media.Conversion{Label: "crop", MaxWidth: 10, MaxHeight: 10, Fit: media.FitCrop, Format: media.PNG, Quality: 90}, 10, 10, color.NRGBA{}, color.NRGBA{255, 0, 0, 255}},
			} {
				var b bytes.Buffer
				w, h, _, e := p.Convert(context.Background(), bytes.NewReader(src), &b, c.Conversion)
				im, decodeErr := png.Decode(&b)
				if e != nil || decodeErr != nil || w != c.w || h != c.h {
					t.Fatal(c.Label, w, h, e, decodeErr)
				}
				if left, right := pixel(im, 1, h/2), pixel(im, w-2, h/2); !near(left, c.left) || !near(right, c.right) {
					t.Fatal(c.Label, left, right)
				}
			}
		})
	}
}

func TestMagickHEIC(t *testing.T) {
	p := magick(t)
	if e := p.ValidateInput("image/heic"); e != nil {
		t.Fatal(e)
	}
	src, e := os.ReadFile(filepath.Join("testdata", "rotated.heic"))
	if e != nil {
		t.Fatal(e)
	}
	var b bytes.Buffer
	w, h, _, e := p.Convert(context.Background(), bytes.NewReader(src), &b, media.Conversion{Label: "fit", MaxWidth: 60, MaxHeight: 60, Format: media.PNG, Quality: 90})
	im, decodeErr := png.Decode(&b)
	if e != nil || decodeErr != nil || w != 30 || h != 60 {
		t.Fatal(w, h, e, decodeErr)
	}
	// The camera was held upright: red is above blue.
	if top, bottom := pixel(im, 15, 5), pixel(im, 15, 55); !near(top, color.NRGBA{255, 0, 0, 255}) || !near(bottom, color.NRGBA{0, 0, 255, 255}) {
		t.Fatal(top, bottom)
	}
	if (processor.Image{}).ValidateInput("image/heic") == nil {
		t.Fatal("the Go processor cannot read HEIC")
	}
}

// Doctor needs samples of the formats that can be read but not written.
func TestMagickChecksInputOnlyFormats(t *testing.T) {
	p := magick(t)
	for _, c := range []media.SourceChecker{p, processor.Previews{Image: p}} {
		for _, mime := range []string{"image/gif", "image/heic"} {
			if e := c.CheckSource(context.Background(), mime); e != nil {
				t.Fatal(mime, e)
			}
		}
		if c.CheckSource(context.Background(), "image/tiff") == nil {
			t.Fatal("unknown format passed")
		}
	}
	broken := p
	broken.Executable = script(t, "exit 1")
	if broken.CheckSource(context.Background(), "image/heic") == nil {
		t.Fatal("broken tool passed")
	}
	// The Go processor needs no external tool, so it has nothing to check.
	if e := (processor.Previews{Image: processor.Image{}}).CheckSource(context.Background(), "image/gif"); e != nil {
		t.Fatal(e)
	}
}

// A job decodes a large photo once and renders every size from the smaller
// copy. The copy must have enough pixels for each recipe, crops included.
func TestMagickPreparesLargePhotos(t *testing.T) {
	p := magick(t)
	recipes := []media.Conversion{
		{Label: "fit", MaxWidth: 100, MaxHeight: 100, Format: media.PNG, Quality: 90},
		{Label: "crop", MaxWidth: 50, MaxHeight: 50, Fit: media.FitCrop, Format: media.PNG, Quality: 90},
	}
	encode := func(w, h int, transparent bool) []byte {
		im := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := range h {
			for x := range w {
				c := color.NRGBA{255, 0, 0, 255}
				if x >= w/2 {
					c = color.NRGBA{0, 0, 255, 255}
				}
				if transparent && y >= h/2 {
					c.A = 0
				}
				im.SetNRGBA(x, y, c)
			}
		}
		var b bytes.Buffer
		if e := png.Encode(&b, im); e != nil {
			t.Fatal(e)
		}
		return b.Bytes()
	}
	for name, c := range map[string]struct{ sw, sh, w, h int }{
		"photo":    {2000, 1500, 200, 150},
		"panorama": {3000, 300, 1000, 100},
	} {
		for _, prepare := range []media.SourcePreparer{p, processor.Previews{Image: p}} {
			var b bytes.Buffer
			ok, e := prepare.Prepare(context.Background(), bytes.NewReader(encode(c.sw, c.sh, true)), &b, recipes)
			im, decodeErr := png.Decode(bytes.NewReader(b.Bytes()))
			if !ok || e != nil || decodeErr != nil || im.Bounds() != image.Rect(0, 0, c.w, c.h) {
				t.Fatal(name, ok, e, decodeErr)
			}
			if a, z := pixel(im, 5, 5), pixel(im, c.w-5, c.h-5); !near(a, color.NRGBA{255, 0, 0, 255}) || z.A != 0 {
				t.Fatal(name, a, z)
			}
			for _, r := range recipes {
				var direct, shared bytes.Buffer
				w1, h1, _, e1 := p.Convert(context.Background(), bytes.NewReader(encode(c.sw, c.sh, true)), &direct, r)
				w2, h2, _, e2 := p.Convert(context.Background(), bytes.NewReader(b.Bytes()), &shared, r)
				if e1 != nil || e2 != nil || w1 != w2 || h1 != h2 {
					t.Fatal(name, r.Label, w1, h1, w2, h2, e1, e2)
				}
			}
		}
	}
	// A small image gains nothing from another copy.
	var b bytes.Buffer
	if ok, e := p.Prepare(context.Background(), bytes.NewReader(encode(250, 200, false)), &b, recipes); ok || e != nil || b.Len() != 0 {
		t.Fatal(ok, e, b.Len())
	}
	// Neither does a copy that would be too large to store.
	var huge bytes.Buffer
	if e := png.Encode(&huge, image.NewGray(image.Rect(0, 0, 9000, 4000))); e != nil {
		t.Fatal(e)
	}
	wide := []media.Conversion{{Label: "wide", MaxWidth: 3100, MaxHeight: 4000, Format: media.PNG, Quality: 90}, recipes[0]}
	if ok, e := p.Prepare(context.Background(), &huge, &b, wide); ok || e != nil || b.Len() != 0 {
		t.Fatal(ok, e, b.Len())
	}
	if ok, e := p.Prepare(context.Background(), bytes.NewReader([]byte("not an image, but long enough")), &b, recipes); ok || e == nil {
		t.Fatal("prepared an unknown file")
	}
	src, e := os.ReadFile(filepath.Join("testdata", "rotated.heic"))
	if e != nil {
		t.Fatal(e)
	}
	small := []media.Conversion{{Label: "a", MaxWidth: 20, MaxHeight: 20, Format: media.PNG, Quality: 90}, {Label: "b", MaxWidth: 10, MaxHeight: 10, Format: media.PNG, Quality: 90}}
	if ok, e := p.Prepare(context.Background(), bytes.NewReader(src), &b, small); !ok || e != nil {
		t.Fatal(ok, e)
	}
	if im, e := png.Decode(&b); e != nil || im.Bounds() != image.Rect(0, 0, 20, 40) || !near(pixel(im, 10, 3), color.NRGBA{255, 0, 0, 255}) {
		t.Fatal(e)
	}
}
