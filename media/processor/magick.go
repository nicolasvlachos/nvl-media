package processor

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

// Magick executes ImageMagick 7 with resource limits and generated paths only.
// Use a hardened security policy and restricted worker process for untrusted
// images. The executable/PolicyDir are trusted host configuration, not inputs.
type Magick struct {
	Executable string
	TempDir    string
	PolicyDir  string
	Timeout    time.Duration
}

var (
	_ media.Processor      = Magick{}
	_ media.SourcePreparer = Magick{}
)

func (p Magick) Convert(ctx context.Context, src io.Reader, dst io.Writer, c media.Conversion) (int, int, string, error) {
	if p.Executable == "" || !filepath.IsAbs(p.Executable) || c.MaxWidth < 1 || c.MaxHeight < 1 || c.MaxWidth > 4096 || c.MaxHeight > 4096 || c.Quality < 1 || c.Quality > 100 {
		return 0, 0, "", media.ErrInvalid
	}
	switch c.Format {
	case media.JPEG, media.PNG, media.WebP, media.AVIF:
	default:
		return 0, 0, "", media.ErrInvalid
	}
	if c.Fit != "" && c.Fit != media.FitCrop && c.Fit != media.FitInside {
		return 0, 0, "", media.ErrInvalid
	}
	m, err := p.open(ctx, src)
	if err != nil {
		return 0, 0, "", err
	}
	defer m.close()
	wantW, wantH := c.MaxWidth, c.MaxHeight
	sw, sh, err := m.dimensions(m.source, true)
	if err != nil {
		return 0, 0, "", err
	}
	if c.Fit != media.FitCrop {
		wantW, wantH = fitInside(sw, sh, c.MaxWidth, c.MaxHeight)
	}
	args := m.read()
	if c.Format == media.JPEG {
		args = append(args, "-background", "white", "-alpha", "remove", "-alpha", "off")
	}
	if c.Fit == media.FitCrop {
		rect := centerCrop(image.Rect(0, 0, sw, sh), wantW, wantH)
		crop := fmt.Sprintf("%dx%d+%d+%d", rect.Dx(), rect.Dy(), rect.Min.X, rect.Min.Y)
		args = append(args, "+repage", "-crop", crop, "+repage")
	}
	if err = m.write(args, dst, string(c.Format), wantW, wantH, c.Quality); err != nil {
		return 0, 0, "", err
	}
	return wantW, wantH, "image/" + string(c.Format), nil
}

// Prepare writes a smaller copy of a large photo, with at least twice the
// pixels that any recipe needs. It reports false when a copy saves nothing.
func (p Magick) Prepare(ctx context.Context, src io.Reader, dst io.Writer, recipes []media.Conversion) (bool, error) {
	m, err := p.open(ctx, src)
	if err != nil {
		return false, err
	}
	defer m.close()
	w, h, err := m.dimensions(m.source, true)
	if err != nil {
		return false, err
	}
	scale := 0.0
	for _, c := range recipes {
		x, y := float64(c.MaxWidth)/float64(w), float64(c.MaxHeight)/float64(h)
		if c.Fit == media.FitCrop {
			scale = max(scale, 2*x, 2*y)
		} else {
			scale = max(scale, 2*min(x, y))
		}
	}
	pw, ph := max(1, int(math.Round(float64(w)*scale))), max(1, int(math.Round(float64(h)*scale)))
	// Even without compression the copy has to fit the 64 MiB limit.
	if scale <= 0 || scale > 0.7 || pw*ph > 12_000_000 {
		return false, nil
	}
	// This is a temporary file, so compress it quickly.
	err = m.write(append(m.read(), "-depth", "8"), dst, "png", pw, ph, 15)
	return err == nil, err
}

// magickFile is a private copy of one source and the commands that read it.
type magickFile struct {
	p                  Magick
	ctx                context.Context
	cancel             context.CancelFunc
	dir, coder, source string
	// mode is the color type of a JPEG or PNG profile. convert reports
	// whether the stored colors need the profile of srgbImage.
	mode    string
	convert bool
}

// srgbImage carries a small sRGB profile. Worker policies usually permit PNG
// but not separate ICC files.
//
//go:embed srgb.png
var srgbImage []byte

func (m *magickFile) close() {
	m.cancel()
	os.RemoveAll(m.dir)
}

func (p Magick) open(ctx context.Context, src io.Reader) (result *magickFile, err error) {
	if p.Executable == "" || !filepath.IsAbs(p.Executable) {
		return nil, media.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// A missing custom policy otherwise silently falls back to system defaults.
	if p.PolicyDir != "" {
		if !validPolicy(filepath.Join(p.PolicyDir, "policy.xml")) {
			return nil, errors.New("image processor policy.xml is unavailable or malformed")
		}
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	work, cancel := context.WithTimeout(ctx, timeout)
	m := &magickFile{p: p, ctx: work, cancel: cancel}
	defer func() {
		if result == nil {
			m.close()
		}
	}()
	dir, e := os.MkdirTemp(p.TempDir, "nvl-magick-*")
	if e != nil {
		return nil, e
	}
	m.dir = dir
	input := filepath.Join(dir, "input")
	f, e := os.OpenFile(input, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	n, e := io.Copy(f, io.LimitReader(conversionReader{work, src}, maxImageInput+1))
	if e != nil {
		return nil, e
	}
	if n <= 0 || n > maxImageInput {
		return nil, media.ErrLimit
	}
	var header [16]byte
	if _, e = f.ReadAt(header[:], 0); e != nil {
		return nil, e
	}
	switch {
	case bytes.HasPrefix(header[:], []byte{0xff, 0xd8, 0xff}):
		m.coder = "jpeg"
	case bytes.HasPrefix(header[:], []byte{0x89, 'P', 'N', 'G', 13, 10, 26, 10}):
		m.coder = "png"
	case string(header[:4]) == "RIFF" && string(header[8:12]) == "WEBP":
		m.coder = "webp"
	case string(header[4:8]) == "ftyp" && (string(header[8:12]) == "avif" || string(header[8:12]) == "avis"):
		m.coder = "avif"
	case string(header[4:8]) == "ftyp" && slices.Contains([]string{"heic", "heix", "heim", "heis", "mif1"}, string(header[8:12])):
		m.coder = "heic"
	case string(header[:6]) == "GIF87a" || string(header[:6]) == "GIF89a":
		m.coder = "gif"
	default:
		return nil, media.ErrInvalid
	}
	m.source = m.coder + ":" + input + "[0]"
	m.mode = profileMode(embeddedProfile(conversionReader{work, io.NewSectionReader(f, 0, n)}, m.coder))
	return m, nil
}

func magickLimits() []string {
	return []string{"-limit", "memory", "128MiB", "-limit", "map", "256MiB", "-limit", "disk", "512MiB", "-limit", "area", "40MP", "-limit", "width", "10000", "-limit", "height", "10000", "-limit", "list-length", "4", "-limit", "thread", "2"}
}

func (m *magickFile) run(args ...string) (string, error) {
	cmd := exec.CommandContext(m.ctx, m.p.Executable, args...)
	cmd.Env = append(os.Environ(), "MAGICK_TEMPORARY_PATH="+m.dir)
	if m.p.PolicyDir != "" {
		cmd.Env = append(cmd.Env, "MAGICK_CONFIGURE_PATH="+m.p.PolicyDir)
	}
	var out boundedBuffer
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	e := cmd.Run()
	if err := m.ctx.Err(); err != nil {
		return "", err
	}
	if e != nil {
		return "", fmt.Errorf("image processor failed: %w", e)
	}
	return out.String(), nil
}

func (m *magickFile) dimensions(file string, probeSource bool) (int, int, error) {
	cmd, size := magickLimits(), "%w %h"
	if probeSource {
		cmd = append(cmd, "-ping")
		if m.coder == "gif" {
			size = "%W %H"
		}
	}
	result, err := m.run(append(cmd, file, "-format", size+" %[orientation] %[colorspace]", "info:")...)
	if err != nil {
		return 0, 0, err
	}
	parts := strings.Fields(result)
	if len(parts) != 4 {
		return 0, 0, media.ErrInvalid
	}
	w, errW := strconv.Atoi(parts[0])
	h, errH := strconv.Atoi(parts[1])
	if errW != nil || errH != nil || w < 1 || h < 1 || w > 10000 || h > 10000 {
		return 0, 0, media.ErrInvalid
	}
	// Header-only reads report stored geometry. EXIF orientations 5–8
	// exchange axes when the rendering command applies -auto-orient.
	if probeSource {
		// ImageMagick handles a mismatch badly. A gray profile, for example,
		// turns a color photo gray. The other formats rarely have one.
		switch m.coder {
		case "jpeg", "png":
			m.convert = m.mode == "RGB " && parts[3] == "sRGB" || m.mode == "CMYK" && parts[3] == "CMYK"
		case "webp", "avif", "heic":
			m.convert = true
		}
		switch parts[2] {
		case "LeftTop", "RightTop", "RightBottom", "LeftBottom":
			return h, w, nil
		}
	}
	return w, h, nil
}

// read returns the arguments that load the source upright.
func (m *magickFile) read() []string {
	args := append(magickLimits(), m.source)
	if m.coder == "gif" {
		// The first frame of an animation can cover part of its canvas.
		args = append(args, "-coalesce")
	}
	return append(args, "-auto-orient")
}

// write resizes to exactly w by h in sRGB, without metadata. It verifies the
// encoded result and copies it.
func (m *magickFile) write(args []string, dst io.Writer, format string, w, h, quality int) error {
	output := filepath.Join(m.dir, "output")
	args = append(args, "-resize", fmt.Sprintf("%dx%d!", w, h))
	finish := []string{"-strip", "-quality", strconv.Itoa(quality), format + ":" + output}
	done := false
	if m.convert {
		profile := filepath.Join(m.dir, "srgb")
		if err := os.WriteFile(profile, srgbImage, 0600); err != nil {
			return err
		}
		// A damaged profile, or a policy or build without support for one,
		// must not cost the thumbnail. Keep the stored colors instead.
		_, err := m.run(slices.Concat(args, []string{"-profile", "png:" + profile}, finish)...)
		if ctxErr := m.ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		done = err == nil
	}
	if !done {
		if _, err := m.run(slices.Concat(args, finish)...); err != nil {
			return err
		}
	}
	// Verify actual output geometry with the selected decoder; the host checks
	// the output MIME again when publishing.
	gotW, gotH, err := m.dimensions(format+":"+output+"[0]", false)
	if err != nil {
		return err
	}
	if gotW != w || gotH != h {
		return media.ErrConflict
	}
	read, err := os.Open(output)
	if err != nil {
		return err
	}
	defer read.Close()
	size, err := io.Copy(conversionWriter{m.ctx, dst}, io.LimitReader(read, (64<<20)+1))
	if err != nil {
		return err
	}
	if size < 1 || size > 64<<20 {
		return media.ErrLimit
	}
	return nil
}

type boundedBuffer struct{ bytes.Buffer }

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > 1024 {
		return 0, media.ErrLimit
	}
	return b.Buffer.Write(p)
}

func (Magick) ValidateInput(mime string) error {
	switch mime {
	case "image/png", "image/jpeg", "image/webp", "image/avif", "image/gif", "image/heic":
		return nil
	default:
		return media.ErrInvalid
	}
}

// ImageMagick may silently use defaults with a truncated policy. Check the
// complete document here. Codec readiness still depends on real round trips.
func validPolicy(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	decoder := xml.NewDecoder(f)
	seen := false
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return seen
		}
		if err != nil {
			return false
		}
		switch v := token.(type) {
		case xml.StartElement:
			if seen || v.Name != (xml.Name{Local: "policymap"}) || decoder.Skip() != nil {
				return false
			}
			seen = true
		case xml.CharData:
			if len(bytes.TrimSpace(v)) != 0 {
				return false
			}
		}
	}
}
