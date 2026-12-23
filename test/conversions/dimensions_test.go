package conversions_test

import (
	"context"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

// Simulate a processor that confuses its requested and rendered dimensions.
type mismatchedOutput struct {
	width, height        int
	reportedW, reportedH int
}

func (p mismatchedOutput) Convert(_ context.Context, _ io.Reader, dst io.Writer, c media.Conversion) (int, int, string, error) {
	img := image.NewRGBA(image.Rect(0, 0, p.width, p.height))
	var err error
	if c.Format == media.PNG {
		err = png.Encode(dst, img)
	} else {
		err = jpeg.Encode(dst, img, nil)
	}
	return p.reportedW, p.reportedH, "image/" + string(c.Format), err
}

func TestVariationDimensions(t *testing.T) {
	for _, format := range []media.ImageFormat{media.PNG, media.JPEG} {
		for _, tc := range []struct {
			name     string
			fit      media.Fit
			rendered mismatchedOutput
			valid    bool
		}{
			{"short-crop", media.FitCrop, mismatchedOutput{16, 8, 16, 8}, false},
			{"narrow-crop", media.FitCrop, mismatchedOutput{8, 16, 8, 16}, false},
			{"incorrect-crop-report", media.FitCrop, mismatchedOutput{16, 8, 16, 16}, false},
			{"incorrect-fit-report", media.FitInside, mismatchedOutput{8, 16, 16, 8}, false},
			{"oversize-file", media.FitInside, mismatchedOutput{32, 16, 16, 8}, false},
			{"exact-crop", media.FitCrop, mismatchedOutput{16, 16, 16, 16}, true},
			{"small-fit", media.FitInside, mismatchedOutput{16, 8, 16, 8}, true},
		} {
			t.Run(string(format)+"/"+tc.name, func(t *testing.T) {
				var puts int
				s, _, _ := setup(t, nil, nil, func(c *media.Config) {
					c.Processor = tc.rendered
					c.Observe = func(o media.Observation) {
						if o.Operation == "storage.put" {
							puts++
						}
					}
					recipe := &c.Slots["website"][0].Conversions[0]
					recipe.Format = format
					recipe.Fit = tc.fit
				})
				a := uploadLogo(t, s)
				attach(t, s, website, "logo", a.ID)
				puts = 0
				_, err := s.Generate(ctx, actor, a.ID, "thumb", a.Revision)
				want := 0
				if tc.valid {
					want = 1
					if err != nil {
						t.Fatal(err)
					}
				} else if !errors.Is(err, media.ErrConflict) {
					t.Errorf("want conflict, got %v", err)
				}
				rows, err := s.ListSlotMedia(ctx, actor, website, "logo")
				if err != nil || len(rows) != 1 {
					t.Fatal("missing source", err)
				}
				if got := len(rows[0].Variations); got != want || puts != want {
					t.Fatalf("published %d variations and made %d writes, want %d of each", got, puts, want)
				}
			})
		}
	}
}
