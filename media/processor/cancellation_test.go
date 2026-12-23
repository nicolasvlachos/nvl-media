package processor_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

type stoppingReader struct {
	calls int
	stop  context.CancelFunc
}

func (s *stoppingReader) Read(b []byte) (int, error) {
	s.calls++
	if s.calls > 1 {
		return 0, io.ErrUnexpectedEOF
	}
	s.stop()
	b[0] = 1
	return 1, nil
}

type stoppingWriter struct {
	calls int
	stop  context.CancelFunc
}

func (s *stoppingWriter) Write(b []byte) (int, error) {
	s.calls++
	s.stop()
	return len(b), nil
}

func TestProcessorCancellation(t *testing.T) {
	c := media.Conversion{MaxWidth: 16, MaxHeight: 16, Format: media.PNG, Quality: 80}
	eachImageProcessor(t, func(t *testing.T, p media.Processor) {
		for _, mode := range []string{"before-read", "during-read", "invalid-fit", "during-write"} {
			t.Run(mode, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				r := &stoppingReader{stop: cancel}
				w := &stoppingWriter{stop: cancel}
				var src io.Reader = r
				want, reads, writes := context.Canceled, 0, 0
				recipe := c
				switch mode {
				case "before-read":
					cancel()
				case "during-read":
					reads = 1
				case "invalid-fit":
					recipe.Fit = "other"
					want = media.ErrInvalid
				case "during-write":
					src = bytes.NewReader(imageFixture(t, 32, 16))
					writes = 1
				}
				width, height, mime, err := p.Convert(ctx, src, w, recipe)
				if !errors.Is(err, want) || width != 0 || height != 0 || mime != "" || r.calls != reads || w.calls != writes {
					t.Fatalf("got %dx%d %q, err=%v reads=%d writes=%d, want %v reads=%d writes=%d", width, height, mime, err, r.calls, w.calls, want, reads, writes)
				}
			})
		}
	})
}

func TestMissingWorkerPolicy(t *testing.T) {
	for _, name := range []string{"missing-directory", "empty-directory", "empty-file", "not-regular"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			switch name {
			case "missing-directory":
				dir = filepath.Join(dir, "missing")
			case "empty-file":
				if err := os.WriteFile(filepath.Join(dir, "policy.xml"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "not-regular":
				if err := os.Mkdir(filepath.Join(dir, "policy.xml"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			p := processor.Magick{Executable: filepath.Join(t.TempDir(), "unused"), PolicyDir: dir, TempDir: t.TempDir()}
			src := bytes.NewReader(imageFixture(t, 32, 16))
			size := src.Len()
			_, _, _, err := p.Convert(t.Context(), src, io.Discard, media.Conversion{MaxWidth: 16, MaxHeight: 16, Format: media.PNG, Quality: 80})
			if err == nil || errors.Is(err, media.ErrInvalid) || src.Len() != size {
				t.Fatalf("invalid policy should fail before consuming input: %v, read %d", err, size-src.Len())
			}
		})
	}
}
