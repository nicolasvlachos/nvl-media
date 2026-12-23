package processor

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"

	"github.com/nicolasvlachos/nvl-media/media"
)

var (
	_ media.FormatChecker = Magick{}
	_ media.SourceChecker = Magick{}
)

// CheckFormat exercises the worker's actual executable, policy and delegates.
// A format listing alone does not establish that a codec can round-trip.
func (p Magick) CheckFormat(ctx context.Context, format media.ImageFormat) error {
	return checkFormat(ctx, p, format)
}

func checkFormat(ctx context.Context, p media.Processor, format media.ImageFormat) error {
	const width, height = 24, 16
	fixture := image.NewRGBA(image.Rect(0, 0, width, height))
	for i := range fixture.Pix {
		fixture.Pix[i] = 255
	}
	fixture.SetRGBA(0, 0, color.RGBA{R: 255, A: 255})
	var src, encoded, decoded bytes.Buffer
	if err := png.Encode(&src, fixture); err != nil {
		return err
	}
	recipe := media.Conversion{Label: "probe", MaxWidth: width, MaxHeight: height, Format: format, Quality: 80}
	w, h, mime, err := p.Convert(ctx, &src, &encoded, recipe)
	if err != nil {
		return err
	}
	if w != width || h != height || mime != "image/"+string(format) {
		return media.ErrConflict
	}
	b := encoded.Bytes()
	if format == media.AVIF {
		if len(b) < 12 || string(b[4:8]) != "ftyp" || string(b[8:12]) != "avif" && string(b[8:12]) != "avis" {
			return media.ErrConflict
		}
	} else if http.DetectContentType(b) != mime {
		return media.ErrConflict
	}
	recipe.Format = media.PNG
	if _, _, _, err = p.Convert(ctx, &encoded, &decoded, recipe); err != nil {
		return err
	}
	im, err := png.Decode(&decoded)
	if err != nil {
		return err
	}
	if im.Bounds() != fixture.Bounds() {
		return media.ErrConflict
	}
	return nil
}
