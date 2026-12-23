package processor_test

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
	"github.com/nicolasvlachos/nvl-media/media/processor"
)

// All goroutines share one processor, including its private temporary root.
// Distinct grey levels make cross-request output swaps observable.
func TestConcurrentConversions(t *testing.T) {
	eachImageProcessor(t, func(t *testing.T, p media.Processor) {
		formats := []media.ImageFormat{media.JPEG, media.PNG}
		if _, ok := p.(media.FormatChecker); ok {
			formats = append(formats, media.WebP, media.AVIF)
		}
		workers, rounds := 4, 2
		if os.Getenv("NVL_TEST_STRESS") == "1" {
			workers, rounds = 8, 8
		}
		root := t.TempDir()
		t.Setenv("TMPDIR", root)
		if m, ok := p.(processor.Magick); ok {
			m.TempDir = root
			p = m
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		var wg sync.WaitGroup
		start := make(chan struct{})
		for id := 0; id < workers; id++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for n := 0; n < rounds; n++ {
					format := formats[(id+n)%len(formats)]
					if err := concurrentRender(ctx, p, id, n, format); err != nil {
						t.Errorf("worker %d round %d %s: %v", id, n, format, err)
						return
					}
				}
			}()
		}
		close(start)
		wg.Wait()
		files, err := os.ReadDir(root)
		if err != nil || len(files) != 0 {
			t.Errorf("spool cleanup: %d files, %v", len(files), err)
		}
		t.Logf("workers=%d conversions=%d", workers, workers*rounds)
	})
}

func concurrentRender(ctx context.Context, p media.Processor, id, n int, format media.ImageFormat) error {
	shade := uint8(20 + id*30)
	src := image.NewRGBA(image.Rect(0, 0, 320+id, 197+n))
	draw.Draw(src, src.Bounds(), image.NewUniform(color.Gray{Y: shade}), image.Point{}, draw.Src)
	var in, out bytes.Buffer
	if err := png.Encode(&in, src); err != nil {
		return err
	}
	recipe := media.Conversion{Label: "thumb", MaxWidth: 100 + id, MaxHeight: 70 + n, Fit: media.FitCrop, Format: format, Quality: 90}
	w, h, mime, err := p.Convert(ctx, &in, &out, recipe)
	if err != nil {
		return err
	}
	if w != recipe.MaxWidth || h != recipe.MaxHeight || mime != "image/"+string(format) {
		return fmt.Errorf("metadata %dx%d %s", w, h, mime)
	}
	if format == media.AVIF || format == media.WebP {
		var decoded bytes.Buffer
		recipe.Format = media.PNG
		recipe.Fit = media.FitInside
		if _, _, _, err = p.Convert(ctx, &out, &decoded, recipe); err != nil {
			return err
		}
		out = decoded
	}
	result, _, err := image.Decode(&out)
	if err != nil {
		return err
	}
	if result.Bounds() != image.Rect(0, 0, w, h) {
		return fmt.Errorf("wrong output bounds %v", result.Bounds())
	}
	y := color.GrayModel.Convert(result.At(w/2, h/2)).(color.Gray).Y
	if diff := int(y) - int(shade); diff < -9 || diff > 9 {
		return fmt.Errorf("unexpected grey %d, want %d", y, shade)
	}
	return nil
}
