package processor_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

func previewTool(t *testing.T, env, name string) string {
	t.Helper()
	p := os.Getenv(env)
	if p == "" {
		p, _ = exec.LookPath(name)
	}
	if p == "" {
		t.Skip("set " + env)
	}
	return p
}
func probe(t *testing.T, name string) []byte {
	t.Helper()
	b, e := os.ReadFile(filepath.Join("probes", name))
	if e != nil {
		t.Fatal(e)
	}
	return b
}

var thumb = media.Conversion{Label: "thumb", MaxWidth: 16, MaxHeight: 16, Format: media.PNG, Quality: 80}

func TestVideoAndPDFPreviews(t *testing.T) {
	dir := t.TempDir()
	ffmpeg := processor.FFmpeg{Executable: previewTool(t, "NVL_TEST_FFMPEG", "ffmpeg"), TempDir: dir}
	poppler := processor.Poppler{Executable: previewTool(t, "NVL_TEST_PDFTOPPM", "pdftoppm"), TempDir: dir}
	p := processor.Previews{Image: processor.Image{}, Video: ffmpeg, PDF: poppler, TempDir: dir}
	for _, mime := range []string{"video/mp4", "video/webm", "video/quicktime", "application/pdf"} {
		if e := p.CheckSource(context.Background(), mime); !p.SupportsSource(mime) || e != nil {
			t.Fatal(mime, e)
		}
	}
	late := ffmpeg
	late.At = time.Hour
	for name, c := range map[string]struct {
		file string
		p    processor.Previews
	}{"mp4": {"clip.mp4", p}, "webm": {"clip.webm", p}, "pdf": {"page.pdf", p}, "short video": {"clip.mp4", processor.Previews{Image: processor.Image{}, Video: late}}} {
		t.Run(name, func(t *testing.T) {
			for _, src := range []io.Reader{bytes.NewReader(probe(t, c.file)), io.MultiReader(bytes.NewReader(probe(t, c.file)))} {
				var b bytes.Buffer
				w, h, mime, e := c.p.Convert(context.Background(), src, &b, thumb)
				im, decodeErr := png.Decode(&b)
				if e != nil || decodeErr != nil || w != 16 || h != 8 || mime != "image/png" || im.Bounds() != image.Rect(0, 0, 16, 8) {
					t.Fatal(w, h, mime, e, decodeErr)
				}
				if name == "pdf" {
					// The page is red on the left and white on the right.
					left, right := color.RGBAModel.Convert(im.At(2, 4)).(color.RGBA), color.RGBAModel.Convert(im.At(13, 4)).(color.RGBA)
					if left != (color.RGBA{255, 0, 0, 255}) || right != (color.RGBA{255, 255, 255, 255}) {
						t.Fatal(left, right)
					}
				}
			}
		})
	}
	if left, e := os.ReadDir(dir); e != nil || len(left) != 0 {
		t.Fatal("temporary files left behind", left, e)
	}
}

func TestPreviewsDelegateImages(t *testing.T) {
	var src bytes.Buffer
	if e := png.Encode(&src, image.NewRGBA(image.Rect(0, 0, 64, 32))); e != nil {
		t.Fatal(e)
	}
	p := processor.Previews{Image: processor.Image{}}
	var b bytes.Buffer
	if w, h, _, e := p.Convert(context.Background(), &src, &b, thumb); e != nil || w != 16 || h != 8 {
		t.Fatal(w, h, e)
	}
	if p.SupportsSource("video/mp4") || p.SupportsSource("application/pdf") || p.SupportsSource("text/plain") {
		t.Fatal("unavailable tools reported as supported")
	}
	if p.ValidateInput("image/webp") == nil || p.ValidateConversion(media.Conversion{Format: media.WebP}) == nil {
		t.Fatal("image processor limits were lost")
	}
	if e := p.CheckFormat(context.Background(), media.PNG); e != nil {
		t.Fatal(e)
	}
	if p.CheckFormat(context.Background(), media.AVIF) == nil {
		t.Fatal("unsupported format passed")
	}
	for _, name := range []string{"clip.mp4", "clip.webm", "page.pdf"} {
		if _, _, _, e := p.Convert(context.Background(), bytes.NewReader(probe(t, name)), io.Discard, thumb); !errors.Is(e, media.ErrInvalid) {
			t.Fatal(name, e)
		}
	}
	if _, _, _, e := (processor.Previews{}).Convert(context.Background(), &src, io.Discard, thumb); !errors.Is(e, media.ErrInvalid) {
		t.Fatal(e)
	}
}

// Image containers share the MP4 signature. An application may allow HEIC.
func TestPreviewsKeepImageContainers(t *testing.T) {
	for _, brand := range []string{"avif", "avis", "heic", "heix", "hevc", "mif1", "msf1"} {
		images := &recorder{}
		p := processor.Previews{Image: images, Video: images}
		if _, _, _, e := p.Convert(context.Background(), strings.NewReader("\x00\x00\x00\x18ftyp"+brand+"\x00\x00\x00\x00"), io.Discard, thumb); e != nil || images.converted != 1 || images.extracted != 0 {
			t.Error(brand, e, images)
		}
	}
}

type recorder struct{ converted, extracted, side int }

func (r *recorder) Convert(context.Context, io.Reader, io.Writer, media.Conversion) (int, int, string, error) {
	r.converted++
	return 1, 1, "image/png", nil
}
func (r *recorder) Extract(_ context.Context, _ io.Reader, _ io.Writer, side int) error {
	r.side = side
	r.extracted++
	return nil
}

func script(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "tool")
	if e := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0700); e != nil {
		t.Fatal(e)
	}
	return p
}

// A small MP4 can declare millions of frames, which FFmpeg indexes in memory
// before it decodes anything.
func TestFFmpegMemoryLimits(t *testing.T) {
	log := filepath.Join(t.TempDir(), "args")
	tool := script(t, `for v; do printf '%s ' "$v"; done > "`+log+`"; exit 1`)
	_ = (processor.FFmpeg{Executable: tool}).Extract(context.Background(), bytes.NewReader(probe(t, "clip.mp4")), io.Discard, 64)
	b, e := os.ReadFile(log)
	before, _, found := strings.Cut(string(b), " -i ")
	if e != nil || !found || !strings.Contains(before, "-max_alloc ") || !strings.Contains(before, "-max_streams ") {
		t.Fatal(string(b), e)
	}
}

func TestPreviewsWithRelativeTempDir(t *testing.T) {
	ffmpeg, poppler := previewTool(t, "NVL_TEST_FFMPEG", "ffmpeg"), previewTool(t, "NVL_TEST_PDFTOPPM", "pdftoppm")
	t.Chdir(t.TempDir())
	if e := os.Mkdir("tmp", 0700); e != nil {
		t.Fatal(e)
	}
	p := processor.Previews{Image: processor.Image{}, Video: processor.FFmpeg{Executable: ffmpeg, TempDir: "tmp"}, PDF: processor.Poppler{Executable: poppler, TempDir: "tmp"}, TempDir: "tmp"}
	for _, mime := range []string{"video/mp4", "application/pdf"} {
		if e := p.CheckSource(context.Background(), mime); e != nil {
			t.Error(mime, e)
		}
	}
}

func TestPreviewToolLimits(t *testing.T) {
	video, page := probe(t, "clip.mp4"), probe(t, "page.pdf")
	t.Setenv("NVL_FAKE_SECRET", "do-not-share")
	// The tool sees no application environment.
	leak := script(t, `[ -z "$NVL_FAKE_SECRET" ] || exit 0; exit 9`)
	if e := (processor.Poppler{Executable: leak}).Extract(context.Background(), bytes.NewReader(page), io.Discard, 64); e == nil || !strings.Contains(e.Error(), "exit status 9") {
		t.Fatal("environment was shared", e)
	}
	if e := (processor.Poppler{Executable: script(t, "exit 0")}).Extract(context.Background(), bytes.NewReader(page), io.Discard, 64); e == nil {
		t.Fatal("missing output accepted")
	}
	if e := (processor.FFmpeg{Executable: script(t, "exit 0")}).Extract(context.Background(), bytes.NewReader(video), io.Discard, 64); !errors.Is(e, media.ErrInvalid) {
		t.Fatal(e)
	}
	start := time.Now()
	slow := script(t, "exec sleep 30")
	if e := (processor.FFmpeg{Executable: slow, Timeout: 50 * time.Millisecond}).Extract(context.Background(), bytes.NewReader(video), io.Discard, 64); !errors.Is(e, context.DeadlineExceeded) || time.Since(start) > 10*time.Second {
		t.Fatal(e, time.Since(start))
	}
	for name, c := range map[string]struct {
		tool processor.Extractor
		src  []byte
		side int
	}{
		"relative path": {processor.FFmpeg{Executable: "ffmpeg"}, video, 64}, "negative time": {processor.FFmpeg{Executable: leak, At: -1}, video, 64},
		"playlist": {processor.FFmpeg{Executable: leak}, []byte("#EXTM3U\nfile:///etc/passwd"), 64}, "pdf as video": {processor.FFmpeg{Executable: leak}, page, 64},
		"video as pdf": {processor.Poppler{Executable: leak}, video, 64}, "size": {processor.Poppler{Executable: leak}, page, 5000},
	} {
		if e := c.tool.Extract(context.Background(), bytes.NewReader(c.src), io.Discard, c.side); !errors.Is(e, media.ErrInvalid) {
			t.Error(name, e)
		}
	}
}

// A job with several recipes extracts the still or page only once.
func TestPreviewsPrepareOnePicture(t *testing.T) {
	tools := &recorder{}
	p := processor.Previews{Image: tools, Video: tools}
	wide := thumb
	wide.MaxWidth = 900
	recipes := []media.Conversion{thumb, wide}
	if ok, e := p.Prepare(context.Background(), bytes.NewReader(probe(t, "clip.mp4")), io.Discard, recipes); !ok || e != nil || tools.extracted != 1 || tools.side != 1800 || tools.converted != 0 {
		t.Fatal(ok, e, tools)
	}
	var src bytes.Buffer
	if e := png.Encode(&src, image.NewRGBA(image.Rect(0, 0, 4, 4))); e != nil {
		t.Fatal(e)
	}
	if ok, e := p.Prepare(context.Background(), &src, io.Discard, recipes); ok || e != nil || tools.extracted != 1 {
		t.Fatal(ok, e, tools)
	}
	if ok, e := p.Prepare(context.Background(), bytes.NewReader(probe(t, "page.pdf")), io.Discard, recipes); ok || !errors.Is(e, media.ErrInvalid) {
		t.Fatal(ok, e)
	}
}
