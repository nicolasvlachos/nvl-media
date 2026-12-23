// Package processor contains a minimal standard-library image adapter.
package processor

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"

	"github.com/nicolasvlachos/nvl-media/media"
)

const maxImageInput = 64 << 20

// Image normalizes JPEG orientation, converts RGB color profiles to sRGB and
// flattens JPEG output over white.
// FitInside rounds to the nearest pixel without enlarging a source.
// FitCrop renders the requested size, including for small sources.
// Nearest-neighbor resizing is deliberately basic; use a high-quality
// libvips adapter for production photographic thumbnails.
type Image struct{ MaxPixels int64 }

var _ media.Processor = Image{}

func (p Image) Convert(ctx context.Context, src io.Reader, dst io.Writer, c media.Conversion) (int, int, string, error) {
	if c.MaxWidth < 1 || c.MaxHeight < 1 || c.MaxWidth > 4096 || c.MaxHeight > 4096 || c.Quality < 1 || c.Quality > 100 || (c.Format != "jpeg" && c.Format != "png") {
		return 0, 0, "", media.ErrInvalid
	}
	if c.Fit != "" && c.Fit != media.FitInside && c.Fit != media.FitCrop {
		return 0, 0, "", media.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return 0, 0, "", err
	}
	r, ok := src.(io.ReadSeeker)
	var start int64
	if ok {
		var err error
		start, err = r.Seek(0, io.SeekCurrent)
		if err != nil {
			return 0, 0, "", err
		}
		end, sizeErr := r.Seek(0, io.SeekEnd)
		// Restore the frame even on rejection. Seekers without end support
		// can still use the same bounded spool as a stream.
		if _, err = r.Seek(start, io.SeekStart); err != nil {
			return 0, 0, "", err
		}
		if sizeErr != nil {
			ok = false
		} else if start < 0 || end < start || end-start > maxImageInput {
			return 0, 0, "", media.ErrLimit
		}
	}
	if !ok {
		f, err := os.CreateTemp("", "nvl-decode-*")
		if err != nil {
			return 0, 0, "", err
		}
		defer f.Close()
		defer os.Remove(f.Name())
		n, err := io.Copy(f, io.LimitReader(conversionReader{ctx, src}, maxImageInput+1))
		if err != nil {
			return 0, 0, "", err
		}
		if n > maxImageInput {
			return 0, 0, "", media.ErrLimit
		}
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return 0, 0, "", err
		}
		r, start = f, 0
	}
	input := conversionReader{ctx, r}
	cfg, format, err := image.DecodeConfig(input)
	if err != nil {
		return 0, 0, "", err
	}
	maxPixels := p.MaxPixels
	if maxPixels <= 0 || maxPixels > 40000000 {
		maxPixels = 40000000
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width) > maxPixels/int64(cfg.Height) || (format != "jpeg" && format != "png" && format != "gif") {
		return 0, 0, "", media.ErrLimit
	}
	if _, err = r.Seek(start, io.SeekStart); err != nil {
		return 0, 0, "", err
	}
	orientation := uint16(1)
	if format == "jpeg" {
		orientation = jpegOrientation(input)
		if _, err = r.Seek(start, io.SeekStart); err != nil {
			return 0, 0, "", err
		}
	}
	var colors *toSRGB
	if format != "gif" {
		colors = newToSRGB(embeddedProfile(input, format))
		if _, err = r.Seek(start, io.SeekStart); err != nil {
			return 0, 0, "", err
		}
	}
	im, _, err := image.Decode(input)
	if err != nil {
		return 0, 0, "", err
	}
	switch im.(type) {
	case *image.Gray, *image.Gray16, *image.CMYK:
		// An RGB profile does not describe these pixels.
		colors = nil
	}
	if canvas := image.Rect(0, 0, cfg.Width, cfg.Height); format == "gif" && im.Bounds() != canvas {
		// The first frame of an animation can cover part of its canvas.
		full := image.NewNRGBA(canvas)
		draw.Draw(full, im.Bounds(), im, im.Bounds().Min, draw.Src)
		im = full
	}
	if orientation != 1 {
		im = orientedImage{Image: im, orientation: orientation}
	}
	b := im.Bounds()
	sw, sh := b.Dx(), b.Dy()
	w, h := sw, sh
	if c.Fit == media.FitCrop {
		b = centerCrop(b, c.MaxWidth, c.MaxHeight)
		w, h = c.MaxWidth, c.MaxHeight
	} else {
		w, h = fitInside(sw, sh, c.MaxWidth, c.MaxHeight)
	}
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		if err = ctx.Err(); err != nil {
			return 0, 0, "", err
		}
		for x := 0; x < w; x++ {
			pixel := im.At(b.Min.X+x*b.Dx()/w, b.Min.Y+y*b.Dy()/h)
			if colors != nil {
				pixel = colors.convert(pixel)
			}
			if c.Format == media.JPEG {
				// RGBA returns premultiplied components in [0, 65535].
				red, green, blue, alpha := pixel.RGBA()
				white := 0xffff - alpha
				out.SetNRGBA(x, y, color.NRGBA{R: uint8((red + white) >> 8), G: uint8((green + white) >> 8), B: uint8((blue + white) >> 8), A: 255})
			} else {
				out.Set(x, y, pixel)
			}
		}
	}
	dst = conversionWriter{ctx, dst}
	switch c.Format {
	case "jpeg":
		err = jpeg.Encode(dst, out, &jpeg.Options{Quality: c.Quality})
	case "png":
		err = png.Encode(dst, out)
	default:
		err = fmt.Errorf("%w: image format", media.ErrInvalid)
	}
	if err != nil {
		return 0, 0, "", err
	}
	return w, h, "image/" + string(c.Format), nil
}

// Both built-in processors size the oriented image with one integer ratio.
// Round exactly once, with ties rounded up even for inexact binary fractions.
func fitInside(sw, sh, mw, mh int) (int, int) {
	if sw <= mw && sh <= mh {
		return sw, sh
	}
	if int64(sw)*int64(mh) >= int64(sh)*int64(mw) {
		return mw, max(1, int((int64(sh)*int64(mw)+int64(sw)/2)/int64(sw)))
	}
	return max(1, int((int64(sw)*int64(mh)+int64(sh)/2)/int64(sh))), mh
}

func (p Image) ValidateConversion(c media.Conversion) error {
	if c.Format != media.JPEG && c.Format != media.PNG {
		return media.ErrInvalid
	}
	return nil
}

func (Image) ValidateInput(mime string) error {
	switch mime {
	case "image/png", "image/jpeg", "image/gif":
		return nil
	default:
		return media.ErrInvalid
	}
}

// centerCrop selects the same oriented source pixels in both processors.
// Discard an odd excess pixel on the right or bottom. Cropping before resizing
// also avoids an oversized intermediate raster on panoramas.
func centerCrop(b image.Rectangle, width, height int) image.Rectangle {
	sw, sh := b.Dx(), b.Dy()
	if int64(sw)*int64(height) > int64(sh)*int64(width) {
		cw := max(1, int(int64(sh)*int64(width)/int64(height)))
		b.Min.X += (sw - cw) / 2
		b.Max.X = b.Min.X + cw
	} else {
		ch := max(1, int(int64(sw)*int64(height)/int64(width)))
		b.Min.Y += (sh - ch) / 2
		b.Max.Y = b.Min.Y + ch
	}
	return b
}
