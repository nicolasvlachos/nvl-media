package processor_test

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

func TestMagickWebP(t *testing.T) {
	exe := os.Getenv("NVL_TEST_MAGICK")
	if exe == "" {
		var e error
		exe, e = exec.LookPath("magick")
		if e != nil {
			t.Skip("ImageMagick 7 not installed")
		}
	}
	exe, e := filepath.Abs(exe)
	if e != nil {
		t.Fatal(e)
	}
	var src, dst bytes.Buffer
	if e = png.Encode(&src, image.NewRGBA(image.Rect(0, 0, 64, 32))); e != nil {
		t.Fatal(e)
	}
	p := processor.Magick{Executable: exe, TempDir: t.TempDir(), PolicyDir: os.Getenv("NVL_MAGICK_POLICY")}
	w, h, m, e := p.Convert(context.Background(), &src, &dst, media.Conversion{Label: "thumb", MaxWidth: 16, MaxHeight: 16, Format: media.WebP, Quality: 80})
	if e != nil {
		t.Fatal(e)
	}
	if w != 16 || h != 8 || m != "image/webp" || http.DetectContentType(dst.Bytes()) != m {
		t.Fatalf("output %dx%d %s", w, h, m)
	}
}
