package httpmedia

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

// ClientOptions enables UI-specific reads on an authenticated management API.
// Origins must resolve the tenant from trusted application context. Omit it to
// disable browsing. ProxyBodyBytes is the entire upstream request allowance.
// ScannerBytes applies to a whole file. Zero means no additional known cap.
type ClientOptions struct {
	DownloadPath                 string
	Origins                      func(context.Context, media.Actor) ([]media.OwnerRef, error)
	ProxyBodyBytes, ScannerBytes int64
}

var downloadPath = regexp.MustCompile(`^(/[A-Za-z0-9_-]+)+$`)

func (c ClientOptions) Validate() error {
	if !downloadPath.MatchString(c.DownloadPath) || c.ProxyBodyBytes < 0 || c.ScannerBytes < 0 {
		return media.ErrInvalid
	}
	return nil
}

// NewClientAPI includes all NewAPI routes. Detailed validation errors require
// X-Media-Errors: detailed. No caller-supplied values appear in those errors.
func NewClientAPI(o APIOptions, c ClientOptions) (http.Handler, error) {
	if e := c.Validate(); e != nil {
		return nil, e
	}
	return newAPI(o, &c)
}

type clientAPI struct {
	api
	c ClientOptions
}

func (a clientAPI) routes() []route {
	const slot = "/owners/{owner_type}/{owner_id}/slots/{slot}"
	return []route{
		{"GET /library", a.library},
		{"GET " + slot + "/resources", a.resources},
		{"GET " + slot + "/limits", a.limits},
		{"GET " + slot + "/attachments/{attachment}/conversions/{job}", a.progress},
	}
}

// ClientEndpoints describes the additional routes only.
func ClientEndpoints() []APIEndpoint { return endpoints((clientAPI{}).routes()) }

type clientWriter struct {
	http.ResponseWriter
	opts     *ClientOptions
	detailed bool
	field    string
	details  map[string]any
}

func (w *clientWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func explain(w http.ResponseWriter, field, reason string, maximum int64) {
	if cw, ok := w.(*clientWriter); ok && cw.detailed {
		cw.field = field
		cw.details = map[string]any{"reason": reason}
		if maximum > 0 {
			cw.details["max_bytes"] = maximum
		}
	}
}
func invalid(w http.ResponseWriter, field string) error {
	explain(w, field, "invalid_value", 0)
	return media.ErrInvalid
}
func withClient(c *ClientOptions, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "X-Media-Errors")
		cw := &clientWriter{ResponseWriter: w, opts: c, detailed: r.Header.Get("X-Media-Errors") == "detailed"}
		if c.ProxyBodyBytes > 0 && r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, c.ProxyBodyBytes)
		}
		next.ServeHTTP(cw, r)
	})
}

// proxyLimit rejects a declared size once the route is known, before the body
// is read, so that the reported maximum can take the slot into account.
func proxyLimit(w http.ResponseWriter, r *http.Request) error {
	if cw, ok := w.(*clientWriter); ok && cw.opts.ProxyBodyBytes > 0 && r.ContentLength > cw.opts.ProxyBodyBytes {
		return &http.MaxBytesError{Limit: cw.opts.ProxyBodyBytes}
	}
	return nil
}

// explainSize reports the largest file this operation accepts, not merely the
// first limit it hit. The maximum is omitted when the slot's own limit may be
// lower and the actor cannot see it.
func (a api) explainSize(w http.ResponseWriter, r *http.Request, actor media.Actor, e error) {
	cw, ok := w.(*clientWriter)
	if !ok || !cw.detailed || cw.details != nil {
		return
	}
	var size media.SizeError
	if errors.As(e, &size) {
		explain(w, "body", "too_large", size.MaxBytes)
		return
	}
	var body *http.MaxBytesError
	if !errors.As(e, &body) {
		return
	}
	maximum := body.Limit
	switch r.Pattern {
	case uploadPattern:
		maximum = 0
		if own, ok := a.slotMaximum(r, actor); ok {
			_, raw, form := a.fileLimits(*cw.opts, own)
			maximum = raw
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))), "multipart/") {
				maximum = form
			}
		}
	case sourcePattern:
		// The origin slot is not part of the request or the asset summary.
		maximum = 0
	}
	explain(w, "body", "too_large", maximum)
}

func (a api) slotMaximum(r *http.Request, actor media.Actor) (int64, bool) {
	o, slot := scope(r)
	d, e := a.o.Service.DescribeSlot(r.Context(), actor, o, slot)
	return d.MaxBytes, e == nil
}

// fileLimits returns the whole-file cap and what fits a raw or form request.
func (a api) fileLimits(c ClientOptions, slot int64) (total, raw, form int64) {
	total = capBytes(slot, c.ScannerBytes)
	raw = capBytes(min(total, a.o.MaxUploadBytes), c.ProxyBodyBytes)
	form = raw
	if c.ProxyBodyBytes > 0 {
		form = max(0, min(raw, c.ProxyBodyBytes-a.o.MaxFormOverheadBytes))
	}
	return
}

func (a clientAPI) handle(r *http.Request) media.SlotHandle {
	o, slot := scope(r)
	return a.o.Service.For(o).Slot(slot)
}

type variantResource struct {
	media.VariationSummary
	URL string `json:"url"`
}
type resource struct {
	Attachment attachmentDTO              `json:"attachment"`
	Asset      media.Summary              `json:"asset"`
	URL        string                     `json:"url"`
	Variations map[string]variantResource `json:"variations"`
	Srcsets    map[string]string          `json:"srcsets"`
}

type libraryItem struct {
	Asset      media.Summary              `json:"asset"`
	OwnerType  string                     `json:"owner_type"`
	OwnerID    string                     `json:"owner_id"`
	Slot       string                     `json:"slot"`
	URL        string                     `json:"url"`
	Variations map[string]variantResource `json:"variations"`
	Srcsets    map[string]string          `json:"srcsets"`
}
type libraryPage struct {
	Items []libraryItem       `json:"items"`
	Next  media.LibraryCursor `json:"next,omitempty"`
}

// links builds the original, variation and srcset URLs for one delivery scope.
func (a clientAPI) links(q url.Values, rows []media.VariationSummary) (string, map[string]variantResource, map[string]string, error) {
	original := a.c.DownloadPath + "?" + q.Encode()
	variants := make(map[string]variantResource, len(rows))
	for _, v := range rows {
		q.Set("variation", v.Label)
		variants[v.Label] = variantResource{v, a.c.DownloadPath + "?" + q.Encode()}
	}
	srcsets := map[string]string{}
	for _, v := range rows {
		if v.Set == "" || srcsets[v.Set] != "" {
			continue
		}
		value, e := media.SrcSet(rows, v.Set, func(v media.VariationSummary) (string, error) { return variants[v.Label].URL, nil })
		if e != nil {
			return "", nil, nil, e
		}
		srcsets[v.Set] = value
	}
	return original, variants, srcsets, nil
}

func (a clientAPI) resources(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	rows, e := a.handle(r).List(r.Context(), actor)
	if e != nil {
		return e
	}
	out := make([]resource, 0, len(rows))
	for _, v := range rows {
		u := v.Attachment
		q := url.Values{"owner_type": {u.Owner.Type}, "owner_id": {u.Owner.ID}, "slot": {u.Slot}, "attachment": {string(u.ID)}}
		original, variants, srcsets, e := a.links(q, v.Variations)
		if e != nil {
			return e
		}
		out = append(out, resource{attachment(u), v.Asset, original, variants, srcsets})
	}
	writeJSON(w, 200, out)
	return nil
}

func (a clientAPI) progress(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	result, e := a.handle(r).Conversion(r.Context(), actor, media.AttachmentID(r.PathValue("attachment")), media.JobID(r.PathValue("job")))
	if e != nil {
		return e
	}
	writeJSON(w, 200, result)
	return nil
}

func capBytes(n, limit int64) int64 {
	if limit > 0 {
		return min(n, limit)
	}
	return n
}

type constraints struct {
	Slot         media.SlotDescription `json:"slot"`
	MaxRaw       int64                 `json:"max_raw_bytes"`
	MaxForm      int64                 `json:"max_form_file_bytes"`
	MaxOverhead  int64                 `json:"max_form_overhead_bytes"`
	MaxMultipart int64                 `json:"max_multipart_bytes"`
	MaxPart      int64                 `json:"max_part_bytes"`
	Proxy        int64                 `json:"proxy_body_bytes"`
	Scanner      int64                 `json:"scanner_bytes"`
}

func (a clientAPI) limits(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	slot, e := a.handle(r).Describe(r.Context(), actor)
	if e != nil {
		return e
	}
	total, raw, form := a.fileLimits(a.c, slot.MaxBytes)
	part := capBytes(min(int64(16<<20), a.o.MaxUploadBytes), a.c.ProxyBodyBytes)
	if !slot.Multipart || part < 64<<10 {
		part, total = 0, 0
	} else {
		total = min(total, part*10000)
	}
	writeJSON(w, 200, constraints{slot, raw, form, a.o.MaxFormOverheadBytes, total, part, a.c.ProxyBodyBytes, a.c.ScannerBytes})
	return nil
}

func (a clientAPI) library(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if a.c.Origins == nil {
		return media.ErrForbidden
	}
	q, e := strictQuery(r.URL, "q", "tag", "mime", "order", "from", "before", "unused", "limit", "after")
	if e != nil {
		return invalid(w, "query")
	}
	f := media.LibraryFilter{Text: q.Get("q"), Tag: q.Get("tag"), MIME: q.Get("mime"), Order: media.LibraryOrder(q.Get("order")), After: media.LibraryCursor(q.Get("after"))}
	if f.Unused, e = boolean(q, "unused"); e != nil {
		return invalid(w, "unused")
	}
	if q.Has("limit") {
		if f.Limit, e = strconv.Atoi(q.Get("limit")); e != nil || f.Limit < 1 || f.Limit > 100 {
			return invalid(w, "limit")
		}
	}
	if !f.Order.Valid() {
		return invalid(w, "order")
	}
	if q.Has("after") && !f.After.Valid(f.Order) {
		return invalid(w, "after")
	}
	for key, target := range map[string]*time.Time{"from": &f.From, "before": &f.Before} {
		if q.Has(key) {
			if *target, e = time.Parse(time.RFC3339Nano, q.Get(key)); e != nil || target.IsZero() {
				return invalid(w, key)
			}
		}
	}
	if !f.Before.IsZero() && !f.From.IsZero() && !f.From.Before(f.Before) {
		return invalid(w, "before")
	}
	origins, e := a.c.Origins(r.Context(), actor)
	if e != nil {
		return e
	}
	page, e := a.o.Service.SearchLibrary(r.Context(), actor, origins, f)
	if e != nil {
		return e
	}
	out := libraryPage{Items: make([]libraryItem, 0, len(page.Items)), Next: page.Next}
	for _, v := range page.Items {
		scope := url.Values{"owner_type": {v.Origin.Type}, "owner_id": {v.Origin.ID}, "slot": {v.Slot}, "asset": {string(v.Asset.ID)}, "library": {"1"}}
		original, variants, srcsets, e := a.links(scope, v.Variations)
		if e != nil {
			return e
		}
		out.Items = append(out.Items, libraryItem{v.Asset, v.Origin.Type, v.Origin.ID, v.Slot, original, variants, srcsets})
	}
	writeJSON(w, 200, out)
	return nil
}
