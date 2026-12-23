package conversions_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

// A slot's recipes apply to real videos and PDFs from upload to download.
func TestServicePreviews(t *testing.T) {
	tool := func(env, name string) string {
		p := os.Getenv(env)
		if p == "" {
			p, _ = exec.LookPath(name)
		}
		if p == "" {
			t.Skip("set " + env)
		}
		return p
	}
	configure := func(p media.Processor) *media.Service {
		s, _, _ := setup(t, nil, nil, func(c *media.Config) {
			c.Processor = p
			c.Slots = map[string][]media.Slot{"website": {{Name: "files", Disk: "public", Visibility: media.Public, MaxBytes: 1 << 20, AutoConvert: true,
				MIMEs:       []string{"image/png", "video/mp4", "video/webm", "application/pdf", "text/plain"},
				Conversions: append(media.Responsive("poster", media.JPEG, 80, 16, 32), media.Conversion{Label: "square", MaxWidth: 8, MaxHeight: 8, Fit: media.FitCrop, Format: media.PNG, Quality: 80})}}}
		})
		return s
	}
	upload := func(s *media.Service, name string) media.UploadResult {
		t.Helper()
		b := []byte("plain text")
		if name != "notes.txt" {
			var e error
			if b, e = os.ReadFile("../../media/processor/probes/" + name); e != nil {
				t.Fatal(e)
			}
		}
		u, e := s.For(website).Slot("files").Upload(ctx, actor, name, bytes.NewReader(b))
		if e != nil {
			t.Fatal(name, e)
		}
		return u
	}
	drain := func(s *media.Service) (n int) {
		t.Helper()
		for {
			r, e := s.RunNext(ctx, actor)
			if e != nil || r.Found && r.Job.State != media.JobSucceeded {
				t.Fatal(r.Job, e)
			}
			if !r.Found {
				return n
			}
			n++
		}
	}
	full := configure(processor.Previews{Image: processor.Image{}, Video: processor.FFmpeg{Executable: tool("NVL_TEST_FFMPEG", "ffmpeg")}, PDF: processor.Poppler{Executable: tool("NVL_TEST_PDFTOPPM", "pdftoppm")}})
	checks, e := full.Doctor(ctx, actor)
	if e != nil {
		t.Fatal(e)
	}
	seen := map[string]bool{}
	for _, c := range checks {
		if !c.Passed {
			t.Fatal(c)
		}
		seen[c.Name] = true
	}
	for _, mime := range []string{"video/mp4", "video/webm", "application/pdf"} {
		if !seen["processor."+mime] {
			t.Fatal("not checked", mime)
		}
	}
	for _, name := range []string{"clip.mp4", "clip.webm", "page.pdf"} {
		u := upload(full, name)
		if n := drain(full); n != 1 {
			t.Fatal(name, n)
		}
		slot := full.For(website).Slot("files")
		rows, e := slot.List(ctx, actor)
		if e != nil {
			t.Fatal(e)
		}
		for _, row := range rows {
			if row.Attachment.ID != u.Attachment.ID {
				continue
			}
			srcset, e := media.SrcSet(row.Variations, "poster", func(v media.VariationSummary) (string, error) { return v.Label, nil })
			if e != nil || srcset != "poster-16 16w, poster-32 32w" || media.Placeholder(row.Variations, "poster") == "" {
				t.Fatal(name, srcset, e)
			}
		}
		d, e := slot.Open(ctx, actor, u.Attachment.ID, "square")
		if e != nil {
			t.Fatal(e)
		}
		b, e := io.ReadAll(d.Body)
		d.Body.Close()
		if e != nil || d.MIME != "image/png" || !bytes.HasPrefix(b, []byte("\x89PNG")) {
			t.Fatal(name, d.MIME, e)
		}
	}
	for s, want := range map[*media.Service]int{full: 4, configure(processor.Image{}): 1} {
		d, e := s.For(website).Slot("files").Describe(ctx, actor)
		if e != nil || len(d.ConversionMIMEs) != want || d.ConversionMIMEs[0] != "image/png" {
			t.Fatal(d.ConversionMIMEs, e)
		}
	}
	// Other files are stored without conversions, with or without the tools.
	upload(full, "notes.txt")
	plain := configure(processor.Image{})
	u := upload(plain, "clip.mp4")
	if n := drain(full) + drain(plain); n != 0 {
		t.Fatal("unexpected jobs", n)
	}
	if _, e = plain.Generate(context.Background(), actor, u.Asset.ID, "square", 1); e == nil {
		t.Fatal("converted a video without a video tool")
	}
}
