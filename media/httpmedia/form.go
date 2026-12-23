package httpmedia

import (
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/nicolasvlachos/nvl-media/media"
)

const defaultFormOverhead int64 = 128 << 10

// uploadBody represents either a bounded raw request or a fully verified
// multipart envelope. A form's private spool is always removed by close.
type uploadBody struct {
	reader   io.Reader
	filename string
	size     int64
	digest   string
	temp     *os.File
	fields   url.Values
}

func (b uploadBody) close() {
	if b.temp != nil {
		_ = b.temp.Close()
		_ = os.Remove(b.temp.Name())
	}
}

// formBudgetReader limits total wire bytes via MaxBytesReader and additionally
// bounds pre-file headers and non-file framing. The small lookahead allowance
// accounts for multipart.Reader buffering bytes beyond a part boundary; exact
// overhead is checked after the entire envelope (including epilogue) is read.
type formBudgetReader struct {
	ctx                          context.Context
	body                         io.Reader
	overhead, consumed, fileSize int64
	readingFile                  bool
}

func (b *formBudgetReader) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if !b.readingFile {
		remaining := b.overhead + b.fileSize + (8 << 10) - b.consumed
		if remaining <= 0 {
			return 0, media.ErrLimit
		}
		if int64(len(p)) > remaining {
			p = p[:remaining]
		}
	}
	n, err := b.body.Read(p)
	b.consumed += int64(n)
	return n, err
}

func formReadError(err error) error {
	var max *http.MaxBytesError
	if errors.As(err, &max) {
		return max
	}
	if errors.Is(err, multipart.ErrMessageTooLarge) || errors.Is(err, media.ErrLimit) {
		return media.ErrLimit
	}
	var fileErr *os.PathError
	if errors.As(err, &fileErr) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return media.ErrInvalid
}

// formUpload parses exactly one file and explicitly permitted scalar fields.
// Never use ParseMultipartForm/FormValue: they can hide duplicate values,
// accept arbitrary fields, allocate memory and implicitly create temp files.
func (a api) formUpload(w http.ResponseWriter, r *http.Request, q url.Values, boundary string, allowed []string) (result uploadBody, err error) {
	if boundary == "" || len(boundary) > 70 || r.Body == nil || r.MultipartForm != nil || q.Has("filename") || len(r.Header.Values("Content-Disposition")) != 0 {
		return result, media.ErrInvalid
	}
	limit := a.o.MaxUploadBytes + a.o.MaxFormOverheadBytes
	if r.ContentLength > limit {
		return result, &http.MaxBytesError{Limit: limit}
	}
	wire := &formBudgetReader{ctx: r.Context(), body: http.MaxBytesReader(w, r.Body, limit), overhead: a.o.MaxFormOverheadBytes}
	reader := multipart.NewReader(wire, boundary)
	// Keep ownership local until every field and the closing delimiter have
	// been validated. Explicitly clean a failed spool, not just normal exits.
	var b uploadBody
	b.fields = make(url.Values)
	defer func() {
		if err != nil {
			b.close()
		}
	}()
	for {
		part, e := reader.NextRawPart()
		if e == io.EOF {
			break
		}
		if e != nil {
			return result, formReadError(e)
		}
		if len(part.Header.Values("Content-Disposition")) != 1 || len(part.Header.Values("Content-Transfer-Encoding")) != 0 {
			return result, media.ErrInvalid
		}
		kind, params, e := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		if e != nil || kind != "form-data" || params["name"] == "" {
			return result, media.ErrInvalid
		}
		name := params["name"]
		rawFilename, hasFilename := params["filename"]
		if name == "file" {
			// Do not call Part.FileName: it strips directory components,
			// hiding untrusted path syntax from the domain filename validator.
			if b.temp != nil || !hasFilename || rawFilename == "" || len(rawFilename) > 255 || strings.ContainsAny(rawFilename, "/\\\x00\r\n") {
				return result, media.ErrInvalid
			}
			b.temp, e = os.CreateTemp(a.o.FormTempDir, "nvl-http-form-*")
			if e != nil {
				return result, e
			}
			wire.readingFile = true
			n, e := io.Copy(b.temp, io.LimitReader(part, a.o.MaxUploadBytes+1))
			wire.readingFile = false
			wire.fileSize = n
			if e != nil {
				return result, formReadError(e)
			}
			if n == 0 {
				return result, media.ErrLimit
			}
			if n > a.o.MaxUploadBytes {
				return result, &http.MaxBytesError{Limit: a.o.MaxUploadBytes}
			}
			b.filename, b.size = rawFilename, n
			continue
		}
		if hasFilename || !slices.Contains(allowed, name) || q.Has(name) || b.fields.Has(name) {
			return result, media.ErrInvalid
		}
		// Ordinary scalar values are tiny. JSON metadata fields additionally
		// respect the JSON body limit and the aggregate form overhead budget.
		cap := min(int64(4096), a.o.MaxFormOverheadBytes)
		if name == "metadata" || name == "presentation" {
			cap = min(a.o.MaxJSONBytes, a.o.MaxFormOverheadBytes)
		}
		data, e := io.ReadAll(io.LimitReader(part, cap+1))
		if e != nil {
			return result, formReadError(e)
		}
		if int64(len(data)) > cap {
			return result, media.ErrLimit
		}
		b.fields.Set(name, string(data))
	}
	if b.temp == nil {
		return result, media.ErrInvalid
	}
	// A closing delimiter alone is not enough: reject an oversized trailing
	// epilogue or a broken transport before creating any asset/attachment.
	if _, e := io.Copy(io.Discard, wire); e != nil {
		return result, formReadError(e)
	}
	if wire.consumed-b.size > a.o.MaxFormOverheadBytes {
		return result, media.ErrLimit
	}
	if r.ContentLength >= 0 && wire.consumed != r.ContentLength {
		return result, media.ErrInvalid
	}
	if _, e := b.temp.Seek(0, io.SeekStart); e != nil {
		return result, e
	}
	b.reader = b.temp
	return b, nil
}

func (a api) readUpload(w http.ResponseWriter, r *http.Request, q url.Values, allowed ...string) (uploadBody, error) {
	if len(r.Header.Values("Content-Type")) > 1 || len(r.Header.Values("X-Content-SHA256")) > 1 || len(r.Header.Values("Content-Disposition")) > 1 {
		return uploadBody{}, media.ErrInvalid
	}
	rawType := r.Header.Get("Content-Type")
	ct, params, parseErr := mime.ParseMediaType(rawType)
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(rawType)), "multipart/") {
		if parseErr != nil || ct != "multipart/form-data" {
			return uploadBody{}, media.ErrInvalid
		}
		body, err := a.formUpload(w, r, q, params["boundary"], allowed)
		if err != nil {
			return uploadBody{}, err
		}
		if body.fields.Has("sha256") && len(r.Header.Values("X-Content-SHA256")) != 0 {
			body.close()
			return uploadBody{}, media.ErrInvalid
		}
		body.digest = r.Header.Get("X-Content-SHA256")
		if body.fields.Has("sha256") {
			body.digest = body.fields.Get("sha256")
			if body.digest == "" {
				body.close()
				return uploadBody{}, media.ErrInvalid
			}
		}
		// Option fields have already been checked for duplicate query keys.
		for key, values := range body.fields {
			q[key] = values
		}
		return body, nil
	}
	f, err := filename(r, q)
	if err != nil {
		return uploadBody{}, invalid(w, "filename")
	}
	body, err := a.body(w, r, a.o.MaxUploadBytes)
	if err != nil {
		return uploadBody{}, err
	}
	return uploadBody{reader: body, filename: f, size: max(0, r.ContentLength), digest: r.Header.Get("X-Content-SHA256")}, nil
}

func decodeFormObject(raw string, out any) error {
	return decodeObject([]byte(raw), out)
}
