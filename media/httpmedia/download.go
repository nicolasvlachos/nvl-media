// Package httpmedia contains optional net/http delivery and API handlers.
// The host supplies verified actor resolution, middleware and rate limiting.
package httpmedia

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

type ActorResolver func(*http.Request) (media.Actor, error)
type Options struct {
	Service *media.Service
	Signer  *media.LinkSigner
	Actor   ActorResolver
	// PublicOnly is an explicitly anonymous, public-attachment route. It never
	// falls back to private/authenticated delivery or accepts a bearer grant.
	PublicOnly bool
	// InlineImages shows images that browsers support. Other formats download.
	InlineImages bool
	// InlinePDFs lets browsers open PDFs instead of downloading them.
	InlinePDFs bool
	// OnStreamError receives non-seekable GET failures. After the first
	// write the response is incomplete and its status cannot be changed.
	OnStreamError func(*http.Request, error)
}

// SecurityHeaders applies conservative response defaults. The application
// must separately configure TLS, rate limits, CORS and authentication.
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		next.ServeHTTP(w, r)
	})
}

func strictQuery(u *url.URL, allowed ...string) (url.Values, error) {
	if len(u.RawQuery) > 16384 {
		return nil, media.ErrInvalid
	}
	q, e := url.ParseQuery(u.RawQuery)
	if e != nil {
		return nil, media.ErrInvalid
	}
	for k, values := range q {
		ok := false
		for _, a := range allowed {
			if k == a {
				ok = true
				break
			}
		}
		if !ok || len(values) != 1 {
			return nil, media.ErrInvalid
		}
	}
	return q, nil
}
func parseDownload(q url.Values) (media.DownloadRequest, error) {
	library, e := boolean(q, "library")
	return media.DownloadRequest{Owner: media.OwnerRef{Type: q.Get("owner_type"), ID: q.Get("owner_id")}, Slot: q.Get("slot"), AssetID: media.AssetID(q.Get("asset")), AttachmentID: media.AttachmentID(q.Get("attachment")), Label: q.Get("variation"), Library: library}, e
}

// Handler accepts GET/HEAD with an explicit grant, authenticated resource
// scope, or public attachment on a separately configured public-only route.
func Handler(o Options) http.Handler {
	return SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if o.Service == nil || o.Signer != nil && !o.Signer.BoundTo(o.Service) || o.PublicOnly && (o.Signer != nil || o.Actor != nil) {
			http.Error(w, "media unavailable", http.StatusServiceUnavailable)
			return
		}
		q, e := strictQuery(r.URL, "grant", "owner_type", "owner_id", "slot", "asset", "attachment", "variation", "library")
		if e != nil {
			http.NotFound(w, r)
			return
		}
		request, e := parseDownload(q)
		if e != nil {
			http.NotFound(w, r)
			return
		}
		var d media.Download
		if q.Has("grant") {
			if o.PublicOnly || o.Signer == nil || len(q) != 1 || q.Get("grant") == "" {
				http.NotFound(w, r)
				return
			}
			d, e = o.Signer.Open(r.Context(), q.Get("grant"))
		} else if o.PublicOnly {
			d, e = o.Service.OpenPublicDownload(r.Context(), request)
		} else {
			if o.Actor == nil {
				http.Error(w, "authentication required", http.StatusUnauthorized)
				return
			}
			actor, err := o.Actor(r)
			if err != nil || !actor.Valid() {
				http.Error(w, "authentication required", http.StatusUnauthorized)
				return
			}
			d, e = o.Service.OpenDownload(r.Context(), actor, request)
		}
		if e != nil {
			switch {
			case errors.Is(e, media.ErrNotFound), errors.Is(e, media.ErrForbidden), errors.Is(e, media.ErrStale), errors.Is(e, media.ErrInvalid), errors.Is(e, media.ErrConflict):
				http.NotFound(w, r)
			default:
				http.Error(w, "media unavailable", http.StatusServiceUnavailable)
			}
			return
		}
		if err := serveDownload(w, r, d, o.InlineImages && inlineImage(d.MIME) || o.InlinePDFs && d.MIME == "application/pdf"); err != nil && o.OnStreamError != nil {
			o.OnStreamError(r, err)
		}
	}))
}

// Clear representation metadata before committing an error response.
func unavailableDownload(w http.ResponseWriter) {
	for _, k := range []string{"Content-Type", "Content-Disposition", "Content-Length", "ETag"} {
		w.Header().Del(k)
	}
	http.Error(w, "media unavailable", http.StatusServiceUnavailable)
}

// checkedContent validates the length during ServeContent's own sizing seek.
// Multipart responses can seek from a goroutine after headers are committed.
type checkedContent struct {
	io.ReadSeeker
	size   int64
	failed atomic.Bool
}

func (c *checkedContent) Seek(offset int64, whence int) (int64, error) {
	n, err := c.ReadSeeker.Seek(offset, whence)
	if err != nil || (whence == io.SeekEnd && offset == 0 && n != c.size) || (whence == io.SeekStart && n != offset) {
		c.failed.Store(true)
		return 0, io.ErrUnexpectedEOF
	}
	return n, nil
}

// ServeContent reports a failed sizing seek as 500 and a failed range seek
// as 416. Replace those responses before commitment, including the error body.
type seekResponse struct {
	http.ResponseWriter
	content      *checkedContent
	cacheControl string
	replaced     bool
}

func (w *seekResponse) WriteHeader(status int) {
	if (status == http.StatusInternalServerError || status == http.StatusRequestedRangeNotSatisfiable) && w.content.failed.Load() {
		w.replaced = true
		if w.cacheControl != "" {
			w.Header().Set("Cache-Control", w.cacheControl)
		}
		w.Header().Del("Content-Range")
		w.Header().Del("Accept-Ranges")
		unavailableDownload(w.ResponseWriter)
		return
	}
	if status == http.StatusRequestedRangeNotSatisfiable {
		// ServeContent drops cache policy on errors. Keep the unsatisfied
		// length but never present the error text as the requested file.
		if w.cacheControl != "" {
			w.Header().Set("Cache-Control", w.cacheControl)
		}
		w.Header().Del("Content-Disposition")
		w.Header().Del("ETag")
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *seekResponse) Write(p []byte) (int, error) {
	if w.replaced {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

// byteRange canonicalizes the unit and discards unsatisfiable zero suffixes.
// Translate an all-zero set into an ordinary out-of-bounds range so that
// ServeContent still evaluates If-Match, If-None-Match and If-Range first.
func byteRange(value string, size int64) string {
	unit, spec, ok := strings.Cut(value, "=")
	if !ok {
		return value
	}
	if !strings.EqualFold(unit, "bytes") {
		return ""
	}
	if strings.Contains(spec, "0") && (strings.Contains(spec, ",") || strings.HasPrefix(strings.TrimSpace(spec), "-")) {
		var kept strings.Builder
		for member := range strings.SplitSeq(spec, ",") {
			member = strings.TrimSpace(member)
			// Match the optional whitespace and leading plus accepted by
			// ServeContent's integer parser, including on earlier Go versions.
			if suffix, ok := strings.CutPrefix(member, "-"); ok {
				digits := strings.TrimPrefix(strings.TrimSpace(suffix), "+")
				if digits != "" && strings.TrimLeft(digits, "0") == "" {
					continue
				}
			}
			if member == "" {
				continue
			}
			if kept.Len() != 0 {
				kept.WriteByte(',')
			}
			kept.WriteString(member)
		}
		if kept.Len() == 0 {
			return "bytes=" + strconv.FormatInt(size, 10) + "-"
		}
		spec = kept.String()
	} else if unit == "bytes" {
		return value
	}
	return "bytes=" + spec
}

func inlineImage(mime string) bool {
	switch mime {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "image/avif":
		return true
	}
	return false
}

func serveDownload(w http.ResponseWriter, r *http.Request, d media.Download, inline bool) error {
	defer d.Body.Close()
	w.Header().Set("Content-Type", d.MIME)
	disposition := "attachment"
	if inline {
		disposition = "inline"
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": d.Filename}))
	// ServeContent reads a single field line per validator. Combine repeated
	// lists, and strip GET-only ranges from HEAD without mutating the caller.
	seeker, seekable := d.Body.(io.ReadSeeker)
	original := r.Header.Get("Range")
	var requested string
	if seekable && r.Method == http.MethodGet && original != "" {
		requested = byteRange(original, d.Size)
	}
	if requested != original || len(r.Header.Values("If-Match")) > 1 || len(r.Header.Values("If-None-Match")) > 1 {
		r = r.Clone(r.Context())
		if requested == "" {
			r.Header.Del("Range")
		} else {
			r.Header.Set("Range", requested)
		}
		for _, name := range []string{"If-Match", "If-None-Match"} {
			if values := r.Header.Values(name); len(values) > 1 {
				r.Header.Set(name, strings.Join(values, ","))
			}
		}
	}
	tag := strconv.Quote(d.ETag)
	w.Header().Set("ETag", tag)
	if seekable {
		// ServeContent performs the size check and rewind once. Track storage
		// failures separately from a client's unsatisfiable range.
		content := &checkedContent{ReadSeeker: seeker, size: d.Size}
		response := &seekResponse{ResponseWriter: w, content: content, cacheControl: w.Header().Get("Cache-Control")}
		http.ServeContent(response, r, d.Filename, time.Time{}, content)
		return nil
	}
	// A streaming source cannot seek. Apply the same entity-tag precedence
	// as ServeContent before opening the response body (RFC 9110 §13.2.2).
	if v := r.Header.Get("If-Match"); v != "" && !matchesEntityTag(v, tag, false) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return nil
	}
	if matchesEntityTag(r.Header.Get("If-None-Match"), tag, true) {
		w.Header().Del("Content-Type")
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	w.Header().Set("Content-Length", strconv.FormatInt(d.Size, 10))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return nil
	}
	// Check a bounded prefix before committing success headers. Once the
	// transfer starts, leave Content-Length intact so clients detect truncation.
	prefix := make([]byte, min(d.Size, 32<<10))
	if _, err := io.ReadFull(d.Body, prefix); err != nil {
		unavailableDownload(w)
		return err
	}
	if n, err := w.Write(prefix); err != nil {
		return err
	} else if n != len(prefix) {
		return io.ErrShortWrite
	}
	_, err := io.CopyN(w, d.Body, d.Size-int64(len(prefix)))
	return err
}

// matchesEntityTag compares against our strong validator. An opaque tag
// can contain commas. A weak candidate can only satisfy If-None-Match.
func matchesEntityTag(list, tag string, allowWeak bool) bool {
	list = strings.TrimSpace(list)
	if list == "*" {
		return true
	}
	for {
		list = strings.TrimLeft(list, " ,\t")
		if list == "" {
			return false
		}
		rest, weak := strings.CutPrefix(list, "W/")
		if !strings.HasPrefix(rest, `"`) {
			return false
		}
		end := strings.IndexByte(rest[1:], '"')
		if end < 0 {
			return false
		}
		candidate := rest[:end+2]
		list = strings.TrimLeft(rest[end+2:], " \t")
		if list != "" && list[0] != ',' {
			return false
		}
		if (allowWeak || !weak) && candidate == tag {
			return true
		}
	}
}
