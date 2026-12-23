package processor_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

func TestImageInputBudget(t *testing.T) {
	const prefix = 49
	for _, stream := range []bool{false, true} {
		for _, delta := range []int64{-1, 0, 1} {
			t.Run(fmt.Sprintf("stream-%t/%+d", stream, delta), func(t *testing.T) {
				f, err := os.CreateTemp(t.TempDir(), "input")
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				if _, err = f.WriteAt(imageFixture(t, 4, 2), prefix); err != nil {
					t.Fatal(err)
				}
				if err = f.Truncate(prefix + (64 << 20) + delta); err != nil {
					t.Fatal(err)
				}
				if _, err = f.Seek(prefix, io.SeekStart); err != nil {
					t.Fatal(err)
				}
				var src io.Reader = f
				if stream {
					src = struct{ io.Reader }{f}
				}
				var out bytes.Buffer
				w, h, _, err := (processor.Image{}).Convert(t.Context(), src, &out, media.Conversion{MaxWidth: 4, MaxHeight: 2, Quality: 80, Format: media.PNG})
				if delta > 0 {
					if !errors.Is(err, media.ErrLimit) || out.Len() != 0 {
						t.Errorf("oversized input returned %v with %d bytes", err, out.Len())
					}
					return
				}
				if err != nil || w != 4 || h != 2 || out.Len() == 0 {
					t.Fatal(w, h, err)
				}
			})
		}
	}
}

func TestEffectiveWorkerPolicy(t *testing.T) {
	exe := os.Getenv("NVL_TEST_MAGICK")
	if exe == "" {
		t.Skip("requires ImageMagick 7")
	}
	p := processor.Magick{Executable: exe, TempDir: t.TempDir(), PolicyDir: t.TempDir()}
	policy := filepath.Join(p.PolicyDir, "policy.xml")
	write := func(xml string) {
		t.Helper()
		if err := os.WriteFile(policy, []byte(xml), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Positive control ensures the denied codec is actually installed.
	write(`<policymap><policy domain="resource" name="thread" value="2"/></policymap>`)
	if err := p.CheckFormat(t.Context(), media.AVIF); err != nil {
		t.Fatal(err)
	}
	write(`<policymap><policy domain="coder" rights="none" pattern="{AVIF,HEIC}"/></policymap>`)
	if err := p.CheckFormat(t.Context(), media.PNG); err != nil {
		t.Fatal(err)
	}
	if err := p.CheckFormat(t.Context(), media.AVIF); err == nil {
		t.Fatal("worker ignored a disabled codec")
	}
	write(`<policymap><policy`)
	if err := p.CheckFormat(t.Context(), media.PNG); err == nil {
		t.Fatal("unreadable policy silently fell back to defaults")
	}
}
