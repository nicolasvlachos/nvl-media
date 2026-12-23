package processor

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

// Extractor draws one picture of a file that is not an image. It writes a PNG
// whose sides are at most maxSide pixels.
type Extractor interface {
	Extract(ctx context.Context, src io.Reader, dst io.Writer, maxSide int) error
}

// Previews converts images with Image, and makes thumbnails of videos and
// PDFs when Video or PDF is set. A slot's recipes then apply to all of them.
type Previews struct {
	Image      media.Processor
	Video, PDF Extractor
	TempDir    string
}

var (
	_ media.Processor                = Previews{}
	_ media.SourceProcessor          = Previews{}
	_ media.SourcePreparer           = Previews{}
	_ media.SourceChecker            = Previews{}
	_ media.FormatChecker            = Previews{}
	_ media.ConversionValidator      = Previews{}
	_ media.ConversionInputValidator = Previews{}
)

func (p Previews) SupportsSource(mime string) bool { return p.extractor(mime) != nil }

func (p Previews) extractor(mime string) Extractor {
	switch mime {
	case "video/mp4", "video/webm", "video/quicktime":
		return p.Video
	case "application/pdf":
		return p.PDF
	}
	return nil
}

func (p Previews) Convert(ctx context.Context, src io.Reader, dst io.Writer, c media.Conversion) (int, int, string, error) {
	if p.Image == nil {
		return 0, 0, "", media.ErrInvalid
	}
	src, tool, err := p.source(src)
	if err != nil {
		return 0, 0, "", err
	}
	if tool == nil {
		return p.Image.Convert(ctx, src, dst, c)
	}
	picture, err := os.CreateTemp(p.TempDir, "nvl-preview-*")
	if err != nil {
		return 0, 0, "", err
	}
	defer os.Remove(picture.Name())
	defer picture.Close()
	if err = tool.Extract(ctx, src, picture, drawSize(c)); err != nil {
		return 0, 0, "", err
	}
	if _, err = picture.Seek(0, io.SeekStart); err != nil {
		return 0, 0, "", err
	}
	return p.Image.Convert(ctx, picture, dst, c)
}

// Prepare draws the still or page once for all recipes of a job. Image decides
// whether a photo needs a smaller copy.
func (p Previews) Prepare(ctx context.Context, src io.Reader, dst io.Writer, recipes []media.Conversion) (bool, error) {
	src, tool, err := p.source(src)
	if err != nil {
		return false, err
	}
	if tool == nil {
		if image, ok := p.Image.(media.SourcePreparer); ok {
			return image.Prepare(ctx, src, dst, recipes)
		}
		return false, nil
	}
	return true, tool.Extract(ctx, src, dst, drawSize(recipes...))
}

// drawSize is larger than the result so that resizing keeps text readable.
func drawSize(recipes ...media.Conversion) int {
	side := 512
	for _, c := range recipes {
		side = max(side, 2*c.MaxWidth, 2*c.MaxHeight)
	}
	return min(4096, side)
}

// source finds the tool that has to draw src. It returns none for an image.
func (p Previews) source(src io.Reader) (io.Reader, Extractor, error) {
	var header [16]byte
	n, err := io.ReadFull(src, header[:])
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, nil, err
	}
	// Keep a seekable source seekable, so that it is not copied again.
	if s, ok := src.(io.Seeker); ok {
		if _, err = s.Seek(int64(-n), io.SeekCurrent); err != nil {
			return nil, nil, err
		}
	} else {
		src = io.MultiReader(bytes.NewReader(header[:n]), src)
	}
	var tool Extractor
	switch container(header[:n]) {
	case "mov", "matroska":
		tool = p.Video
	case "pdf":
		tool = p.PDF
	default:
		return src, nil, nil
	}
	if tool == nil {
		return nil, nil, media.ErrInvalid
	}
	return src, tool, nil
}

func container(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("%PDF-")):
		return "pdf"
	case bytes.HasPrefix(b, []byte("\x1a\x45\xdf\xa3")):
		return "matroska"
	case len(b) >= 12 && string(b[4:8]) == "ftyp":
		switch string(b[8:12]) {
		case "avif", "avis", "heic", "heix", "hevc", "hevx", "heim", "heis", "mif1", "msf1":
			return ""
		}
		return "mov"
	}
	return ""
}

func (p Previews) ValidateConversion(c media.Conversion) error {
	if v, ok := p.Image.(media.ConversionValidator); ok {
		return v.ValidateConversion(c)
	}
	return nil
}
func (p Previews) ValidateInput(mime string) error {
	if v, ok := p.Image.(media.ConversionInputValidator); ok {
		return v.ValidateInput(mime)
	}
	return nil
}
func (p Previews) CheckFormat(ctx context.Context, format media.ImageFormat) error {
	if p.Image == nil {
		return media.ErrInvalid
	}
	return checkFormat(ctx, p.Image, format)
}

//go:embed probes
var probes embed.FS

// CheckSource makes a thumbnail of a small built-in H.264, VP9 or PDF file
// with the worker's actual executable. Image checks its own formats.
func (p Previews) CheckSource(ctx context.Context, mime string) error {
	if strings.HasPrefix(mime, "image/") {
		if c, ok := p.Image.(media.SourceChecker); ok {
			return c.CheckSource(ctx, mime)
		}
		return p.ValidateInput(mime)
	}
	if !p.SupportsSource(mime) {
		return media.ErrInvalid
	}
	return checkSource(ctx, p, mime)
}

// CheckSource makes a thumbnail of a small built-in GIF or HEIC file with the
// worker's actual executable, policy and delegates.
func (p Magick) CheckSource(ctx context.Context, mime string) error {
	return checkSource(ctx, p, mime)
}

var samples = map[string]string{"video/mp4": "clip.mp4", "video/quicktime": "clip.mp4", "video/webm": "clip.webm", "application/pdf": "page.pdf", "image/heic": "photo.heic", "image/gif": "frame.gif"}

func checkSource(ctx context.Context, p media.Processor, mime string) error {
	name := samples[mime]
	if name == "" {
		return media.ErrInvalid
	}
	src, err := probes.ReadFile("probes/" + name)
	if err != nil {
		return err
	}
	var b bytes.Buffer
	if _, _, _, err = p.Convert(ctx, bytes.NewReader(src), &b, media.Conversion{Label: "probe", MaxWidth: 16, MaxHeight: 16, Format: media.PNG, Quality: 80}); err != nil {
		return err
	}
	im, err := png.DecodeConfig(&b)
	if err == nil && (im.Width != 16 || im.Height != 8) {
		err = media.ErrConflict
	}
	return err
}

// FFmpeg takes a still from a video. Run it in a restricted worker process,
// because it decodes untrusted files with native code.
type FFmpeg struct {
	// Executable is an absolute path, set by the host.
	Executable string
	TempDir    string
	// At is the position of the still. It defaults to one second. A shorter
	// video uses its first frame.
	At      time.Duration
	Timeout time.Duration
}

func (p FFmpeg) Extract(ctx context.Context, src io.Reader, dst io.Writer, maxSide int) error {
	at := p.At
	if at == 0 {
		at = time.Second
	}
	if at < 0 {
		return media.ErrInvalid
	}
	return extract(ctx, tool{p.Executable, p.TempDir, p.Timeout}, src, dst, maxSide, func(format, input, output string, run func(...string) error) error {
		if format != "mov" && format != "matroska" {
			return media.ErrInvalid
		}
		for _, seek := range []time.Duration{at, 0} {
			// The demuxer and protocol are fixed. A disguised playlist cannot
			// make FFmpeg open other files or addresses. The allocation and
			// stream limits stop a tiny file from declaring a huge index.
			err := run("-nostdin", "-hide_banner", "-loglevel", "error", "-y", "-max_alloc", "134217728", "-protocol_whitelist", "file", "-max_pixels", "40000000",
				"-max_streams", "12", "-threads", "2", "-ss", strconv.FormatFloat(seek.Seconds(), 'f', 3, 64), "-f", format, "-i", input,
				"-map", "0:v:0", "-an", "-sn", "-dn", "-frames:v", "1",
				"-vf", fmt.Sprintf("scale='min(8192,iw*sar)':ih,setsar=1,scale='min(%d,iw)':'min(%[1]d,ih)':force_original_aspect_ratio=decrease", maxSide),
				"-pix_fmt", "rgb24", "-c:v", "png", "-f", "image2", "-update", "1", output)
			if err != nil {
				return err
			}
			// Seeking past the end succeeds without writing a file.
			if info, err := os.Stat(output); err == nil && info.Size() > 0 {
				return nil
			}
		}
		return fmt.Errorf("%w: video has no readable frame", media.ErrInvalid)
	})
}

// Poppler draws the first page of a PDF with pdftoppm. Run it in a restricted
// worker process, because it parses untrusted files with native code.
type Poppler struct {
	// Executable is the absolute path of pdftoppm, set by the host.
	Executable string
	TempDir    string
	Timeout    time.Duration
}

func (p Poppler) Extract(ctx context.Context, src io.Reader, dst io.Writer, maxSide int) error {
	return extract(ctx, tool{p.Executable, p.TempDir, p.Timeout}, src, dst, maxSide, func(format, input, output string, run func(...string) error) error {
		if format != "pdf" {
			return media.ErrInvalid
		}
		// pdftoppm adds the extension itself.
		return run("-q", "-f", "1", "-l", "1", "-singlefile", "-png", "-scale-to", strconv.Itoa(maxSide), input, strings.TrimSuffix(output, ".png"))
	})
}

type tool struct {
	executable, tempDir string
	timeout             time.Duration
}

const maxPreviewInput = 1 << 30

func extract(ctx context.Context, t tool, src io.Reader, dst io.Writer, maxSide int, draw func(format, input, output string, run func(...string) error) error) error {
	if !filepath.IsAbs(t.executable) || maxSide < 1 || maxSide > 4096 {
		return media.ErrInvalid
	}
	if t.timeout <= 0 {
		t.timeout = time.Minute
	}
	work, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()
	dir, err := os.MkdirTemp(t.tempDir, "nvl-preview-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	// The tool runs inside this directory, so its arguments cannot be relative.
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	input, output := filepath.Join(dir, "input"), filepath.Join(dir, "output.png")
	f, err := os.OpenFile(input, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	n, err := io.Copy(f, io.LimitReader(conversionReader{work, src}, maxPreviewInput+1))
	if err != nil {
		return err
	}
	if n > maxPreviewInput {
		return media.ErrLimit
	}
	header := make([]byte, 16)
	if _, err = f.ReadAt(header, 0); err != nil && err != io.EOF {
		return err
	}
	run := func(args ...string) error {
		cmd := exec.CommandContext(work, t.executable, args...)
		cmd.Dir = dir
		// The tool needs no application secrets from the environment.
		cmd.Env = []string{"TMPDIR=" + dir, "HOME=" + dir, "LC_ALL=C"}
		for _, name := range []string{"PATH", "LD_LIBRARY_PATH", "FONTCONFIG_PATH", "FONTCONFIG_FILE"} {
			if v, ok := os.LookupEnv(name); ok {
				cmd.Env = append(cmd.Env, name+"="+v)
			}
		}
		cmd.WaitDelay = 5 * time.Second
		err := cmd.Run()
		if work.Err() != nil {
			return work.Err()
		}
		if err != nil {
			return fmt.Errorf("preview tool failed: %w", err)
		}
		return nil
	}
	if err = draw(container(header), input, output, run); err != nil {
		return err
	}
	picture, err := os.Open(output)
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("preview tool wrote no picture")
	}
	if err != nil {
		return err
	}
	defer picture.Close()
	size, err := io.Copy(conversionWriter{work, dst}, io.LimitReader(picture, maxImageInput+1))
	if err == nil && size > maxImageInput {
		err = media.ErrLimit
	}
	return err
}
