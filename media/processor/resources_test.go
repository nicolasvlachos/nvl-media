package processor_test

import (
	"bytes"
	"errors"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

type noEnd struct{ *bytes.Reader }

func (r noEnd) Seek(n int64, whence int) (int64, error) {
	if whence == io.SeekEnd {
		return 0, errors.New("no end seek")
	}
	return r.Reader.Seek(n, whence)
}
func TestPartialSeeker(t *testing.T) {
	r := noEnd{bytes.NewReader(append([]byte("preamble"), imageFixture(t, 9, 7)...))}
	if _, err := r.Seek(8, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	w, h, _, err := (processor.Image{}).Convert(t.Context(), r, io.Discard, media.Conversion{MaxWidth: 9, MaxHeight: 7, Format: media.PNG, Quality: 80})
	if err != nil || w != 9 || h != 7 {
		t.Fatal("failed to spool from caller offset", w, h, err)
	}
}

type fullDevice struct{}

func (fullDevice) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

func TestTemporaryResourceFailures(t *testing.T) {
	eachImageProcessor(t, func(t *testing.T, p media.Processor) {
		recipe := media.Conversion{MaxWidth: 16, MaxHeight: 16, Format: media.PNG, Quality: 85}
		for _, reason := range []string{"disk-full", "unavailable-spool", "recovered"} {
			t.Run(reason, func(t *testing.T) {
				tmp := t.TempDir()
				scratch := tmp
				if reason == "unavailable-spool" {
					scratch = filepath.Join(tmp, "absent")
				}
				t.Setenv("TMPDIR", scratch)
				t.Setenv("TMP", scratch)
				t.Setenv("TEMP", scratch)
				active := p
				if m, ok := p.(processor.Magick); ok {
					m.TempDir = scratch
					active = m
				}
				var b bytes.Buffer
				var dst io.Writer = &b
				if reason == "disk-full" {
					dst = fullDevice{}
				}
				w, h, _, e := active.Convert(t.Context(), bytes.NewBuffer(imageFixture(t, 10, 7)), dst, recipe)
				switch reason {
				case "disk-full":
					if !errors.Is(e, syscall.ENOSPC) {
						t.Fatal(e)
					}
				case "unavailable-spool":
					if e == nil || b.Len() != 0 {
						t.Fatal("scratch error ignored")
					}
				default:
					if e != nil || w != 10 || h != 7 || b.Len() == 0 {
						t.Fatal(e, w, h)
					}
				}
				if entries, e := os.ReadDir(tmp); e != nil || len(entries) != 0 {
					t.Fatal("scratch files remained", entries, e)
				}
			})
		}
	})
}

func TestNativeFramesAndProfiles(t *testing.T) {
	exe := os.Getenv("NVL_TEST_MAGICK")
	if exe == "" {
		t.Skip("requires ImageMagick 7")
	}
	p := processor.Magick{Executable: exe, TempDir: t.TempDir(), PolicyDir: os.Getenv("NVL_MAGICK_POLICY")}
	for _, kind := range []string{"animated-webp", "srgb", "cmyk"} {
		t.Run(kind, func(t *testing.T) {
			args := []string{"-size", "31x17", "xc:red"}
			switch kind {
			case "animated-webp":
				args = append(args, "xc:blue", "-delay", "30", "-loop", "0", "webp:-")
			case "srgb":
				args = append(args, "-colorspace", "sRGB", "-set", "comment", "test-annotation", "png:-")
			case "cmyk":
				args = append(args, "-colorspace", "CMYK", "-set", "comment", "test-annotation", "jpeg:-")
			}
			raw, e := exec.CommandContext(t.Context(), exe, args...).Output()
			if e != nil {
				t.Fatal(e)
			}
			if kind == "animated-webp" && !bytes.Contains(raw, []byte("ANIM")) {
				t.Fatal("expected animation")
			}
			if kind != "animated-webp" && !bytes.Contains(raw, []byte("test-annotation")) {
				t.Fatal("missing source comment")
			}
			var out bytes.Buffer
			w, h, _, e := p.Convert(t.Context(), bytes.NewReader(raw), &out, media.Conversion{MaxWidth: 31, MaxHeight: 17, Format: media.PNG, Quality: 90})
			if e != nil || w != 31 || h != 17 || bytes.Contains(out.Bytes(), []byte("test-annotation")) {
				t.Fatal("render", w, h, e)
			}
			im, e := png.Decode(&out)
			if e != nil {
				t.Fatal(e)
			}
			r, g, b, a := im.At(12, 9).RGBA()
			if r < 55000 || g > 8000 || b > 8000 || a != 65535 {
				t.Fatal("unexpected first frame colour", r, g, b, a)
			}
		})
	}
}

func TestBurstConversions(t *testing.T) {
	eachImageProcessor(t, func(t *testing.T, p media.Processor) {
		n := 4
		if os.Getenv("NVL_TEST_STRESS") == "1" {
			n = 128
		}
		formats := []media.ImageFormat{media.JPEG, media.PNG}
		if _, ok := p.(processor.Magick); ok {
			formats = append(formats, media.AVIF, media.WebP)
		}
		start := make(chan struct{})
		var ready, done sync.WaitGroup
		ready.Add(n)
		done.Add(n)
		for i := range n {
			go func() {
				defer done.Done()
				ready.Done()
				<-start
				if err := concurrentRender(t.Context(), p, i, 0, formats[i%len(formats)]); err != nil {
					t.Errorf("conversion %d: %v", i, err)
				}
			}()
		}
		ready.Wait()
		begin := time.Now()
		close(start)
		done.Wait()
		t.Logf("concurrent conversions=%d elapsed=%s", n, time.Since(begin))
	})
}
