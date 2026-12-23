package native_test

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

func worker(t *testing.T) processor.Magick {
	t.Helper()
	p := processor.Magick{Executable: os.Getenv("NVL_TEST_MAGICK"), TempDir: t.TempDir(), PolicyDir: os.Getenv("NVL_MAGICK_POLICY")}
	if !filepath.IsAbs(p.Executable) {
		t.Fatal("Set NVL_TEST_MAGICK to the installed worker")
	}
	t.Cleanup(func() {
		entries, e := os.ReadDir(p.TempDir)
		if e != nil || len(entries) != 0 {
			t.Errorf("worker temp files remain: %d %v", len(entries), e)
		}
	})
	return p
}

func solid(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	draw.Draw(im, im.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	var b bytes.Buffer
	if e := png.Encode(&b, im); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}

func render(t *testing.T, p processor.Magick, r io.Reader, f media.ImageFormat, fit media.Fit, q, mw, mh, w, h int) []byte {
	t.Helper()
	var out bytes.Buffer
	x, y, mime, e := p.Convert(t.Context(), r, &out, media.Conversion{Label: "probe", MaxWidth: mw, MaxHeight: mh, Fit: fit, Format: f, Quality: q})
	if e != nil || x != w || y != h || mime != "image/"+string(f) || out.Len() == 0 {
		t.Fatalf("expected %dx%d %s, got %dx%d %q, err=%v", w, h, f, x, y, mime, e)
	}
	return out.Bytes()
}

func probe(t *testing.T, b []byte, f media.ImageFormat, w, h int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "encoded."+string(f))
	if e := os.WriteFile(path, b, 0600); e != nil {
		t.Fatal(e)
	}
	codec := map[media.ImageFormat]string{media.AVIF: "av1", media.WebP: "webp", media.JPEG: "mjpeg", media.PNG: "png"}[f]
	v, e := exec.CommandContext(t.Context(), "ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name,width,height", "-of", "csv=p=0", path).Output()
	if e != nil || strings.TrimSpace(string(v)) != fmt.Sprintf("%s,%d,%d", codec, w, h) {
		t.Fatalf("independent probe returned %q, err=%v", v, e)
	}
}

func TestAVIFWebPGeometry(t *testing.T) {
	for _, f := range []media.ImageFormat{media.AVIF, media.WebP} {
		for _, s := range [][6]int{
			{1, 1, 17, 19, 1, 1}, {1, 127, 13, 7, 1, 7}, {127, 1, 7, 13, 7, 1}, {3, 5, 1, 1, 1, 1},
			{31, 19, 31, 19, 31, 19}, {22, 11, 15, 12, 15, 8}, {11, 22, 12, 15, 8, 15}, {319, 241, 13, 19, 13, 10},
			{384, 257, 17, 19, 17, 11}, {15, 16, 14, 15, 14, 15}, {16, 15, 15, 14, 15, 14}, {101, 103, 7, 5, 5, 5},
		} {
			for _, fit := range []media.Fit{media.FitInside, media.FitCrop} {
				for _, q := range []int{1, 83, 100} {
					t.Run(fmt.Sprintf("%s/%dx%d-to-%dx%d/%s/q%d", f, s[0], s[1], s[2], s[3], fit, q), func(t *testing.T) {
						p := worker(t)
						w, h := s[4], s[5]
						if fit == media.FitCrop {
							w, h = s[2], s[3]
						}
						src := solid(t, s[0], s[1], color.NRGBA{39, 135, 202, 255})
						b := render(t, p, io.LimitReader(bytes.NewReader(src), int64(len(src))), f, fit, q, s[2], s[3], w, h)
						probe(t, b, f, w, h)
						decoded := render(t, p, bytes.NewReader(b), media.PNG, media.FitInside, 90, w, h, w, h)
						im, e := png.Decode(bytes.NewReader(decoded))
						if e != nil || im.Bounds().Size() != image.Pt(w, h) {
							t.Fatalf("round trip: %v", e)
						}
					})
				}
			}
		}
	}
}

func TestAVIFWebPAlpha(t *testing.T) {
	for _, f := range []media.ImageFormat{media.AVIF, media.WebP} {
		for _, a := range []uint8{0, 1, 63, 127, 128, 192, 254, 255} {
			for _, fit := range []media.Fit{media.FitInside, media.FitCrop} {
				t.Run(fmt.Sprintf("%s/a%d/%s", f, a, fit), func(t *testing.T) {
					p := worker(t)
					src := solid(t, 45, 21, color.NRGBA{17, 83, 209, a})
					h := 9
					if fit == media.FitCrop {
						h = 11
					}
					b := render(t, p, bytes.NewReader(src), f, fit, 100, 19, 11, 19, h)
					dec := render(t, p, bytes.NewReader(b), media.PNG, media.FitInside, 100, 19, h, 19, h)
					im, e := png.Decode(bytes.NewReader(dec))
					if e != nil {
						t.Fatal(e)
					}
					for _, pt := range []image.Point{{0, 0}, {9, h / 2}, {18, h - 1}} {
						_, _, _, alpha := im.At(pt.X, pt.Y).RGBA()
						if diff := int(alpha>>8) - int(a); diff < -2 || diff > 2 {
							t.Fatalf("alpha %d became %d", a, alpha>>8)
						}
					}
				})
			}
		}
	}
}
