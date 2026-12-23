package httpmedia

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nicolasvlachos/nvl-media/media"
)

// APIOptions configures an opt-in management API relative to its mount point.
// If Mutation is nil the API is read-only. Actor must be host-authenticated.
type APIOptions struct {
	Service        *media.Service
	Actor          ActorResolver
	Mutation       MutationGuard
	Signer         *media.LinkSigner
	MaxJSONBytes   int64
	MaxUploadBytes int64
	// MaxFormOverheadBytes bounds multipart headers, fields and epilogue in
	// addition to MaxUploadBytes (file bytes). Default 128 KiB, max 1 MiB.
	MaxFormOverheadBytes int64
	// FormTempDir is a host-controlled private directory for browser upload
	// staging. Empty uses the OS temporary directory.
	FormTempDir string
}

type api struct{ o APIOptions }

// RequestLimits reports outer limits for mounts that wrap the request body.
// Include one byte beyond each budget so MaxBytesReader can detect overflow,
// including on chunked requests. The handler enforces the individual limits.
func (o APIOptions) RequestLimits() (body, multipart int64, err error) {
	if err := o.normalizeLimits(); err != nil {
		return 0, 0, err
	}
	return max(o.MaxUploadBytes, o.MaxJSONBytes) + 1, o.MaxUploadBytes + o.MaxFormOverheadBytes + 1, nil
}

func (o *APIOptions) normalizeLimits() error {
	if o.MaxJSONBytes == 0 {
		o.MaxJSONBytes = 1 << 20
	}
	if o.MaxUploadBytes == 0 {
		o.MaxUploadBytes = 32 << 20
	}
	if o.MaxFormOverheadBytes == 0 {
		o.MaxFormOverheadBytes = defaultFormOverhead
	}
	if o.MaxFormOverheadBytes < 1024 || o.MaxFormOverheadBytes > 1<<20 {
		return media.ErrInvalid
	}
	if o.MaxJSONBytes < 1 || o.MaxJSONBytes > 16<<20 || o.MaxUploadBytes < 1 || o.MaxUploadBytes > 1<<30 {
		return media.ErrInvalid
	}
	return nil
}

// NewAPI creates a portable net/http handler, no application singleton or
// automatic route registration. Mount it using http.StripPrefix or a bridge.
func NewAPI(o APIOptions) (http.Handler, error) { return newAPI(o, nil) }
func newAPI(o APIOptions, c *ClientOptions) (http.Handler, error) {
	if o.Service == nil || o.Actor == nil || o.Signer != nil && !o.Signer.BoundTo(o.Service) {
		return nil, media.ErrInvalid
	}
	if err := o.normalizeLimits(); err != nil {
		return nil, err
	}
	if c != nil {
		o.MaxUploadBytes = capBytes(o.MaxUploadBytes, c.ScannerBytes)
	}
	a := api{o}
	mux := http.NewServeMux()
	for _, rt := range a.routes() {
		mux.HandleFunc(rt.pattern, a.endpoint(rt.run))
	}
	var next http.Handler = mux
	if c != nil {
		for _, rt := range (clientAPI{a, *c}).routes() {
			mux.HandleFunc(rt.pattern, a.endpoint(rt.run))
		}
		next = withClient(c, mux)
	}
	return SecurityHeaders(Authenticate(o.Actor)(ProtectMutations(o.Mutation)(next))), nil
}

// Size details depend on the operation as well as the limit that failed.
const (
	uploadPattern = "POST /owners/{owner_type}/{owner_id}/slots/{slot}/uploads"
	sourcePattern = "PUT /assets/{asset}/source"
)

type route struct {
	pattern string
	run     operation
}

func (a api) routes() []route {
	const slot = "/owners/{owner_type}/{owner_id}/slots/{slot}"
	return []route{
		{"GET " + slot, a.describe},
		{"GET " + slot + "/attachments", a.list},
		{"GET " + slot + "/media", a.placed},
		{"POST " + slot + "/attachments", a.attach},
		{"PUT " + slot + "/attachments", a.sync},
		{"DELETE " + slot + "/attachments/{attachment}", a.detach},
		{"PUT " + slot + "/order", a.reorder},
		{uploadPattern, a.upload},
		{"POST " + slot + "/links", a.link},
		{"POST " + slot + "/multipart", a.begin},
		{"GET /assets", a.catalog},
		{"GET /assets/{asset}", a.asset},
		{"PATCH /assets/{asset}", a.metadata},
		{"DELETE /assets/{asset}", a.deleteAsset},
		{"GET /assets/{asset}/usages", a.usages},
		{sourcePattern, a.replaceSource},
		{"POST /assets/{asset}/conversions/{label}", a.conversion},
		{"GET /multipart/{session}", a.session},
		{"PUT /multipart/{session}/parts/{number}", a.part},
		{"POST /multipart/{session}/complete", a.complete},
		{"DELETE /multipart/{session}", a.abort},
	}
}

// APIEndpoint describes an endpoint relative to the configured mount.
type APIEndpoint struct {
	Method  string `json:"method"`
	Path    string `json:"path"`
	Mutates bool   `json:"mutates"`
}

func APIEndpoints() []APIEndpoint {
	return endpoints((api{}).routes())
}
func endpoints(routes []route) []APIEndpoint {
	out := make([]APIEndpoint, 0, len(routes))
	for _, r := range routes {
		method, path, _ := strings.Cut(r.pattern, " ")
		out = append(out, APIEndpoint{method, path, method != http.MethodGet && method != http.MethodHead})
	}
	return out
}

type errorBody struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func writeError(w http.ResponseWriter, status int, code string) {
	if cw, ok := w.(*clientWriter); ok && cw.detailed && (status == 400 || status == 413) {
		if cw.details == nil {
			explain(w, "request", code, 0)
		}
		writeJSON(w, status, map[string]any{"error": code, "field": cw.field, "details": cw.details})
		return
	}
	writeJSON(w, status, errorBody{code})
}

type operation func(http.ResponseWriter, *http.Request, media.Actor) error

func (a api) endpoint(fn operation) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := ActorFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthenticated")
			return
		}
		// Stop before parsing a body or entering the service when the client
		// has already disconnected or the request deadline has passed.
		if err := r.Context().Err(); err != nil {
			methodError(w, err)
			return
		}
		e := proxyLimit(w, r)
		if e == nil {
			e = fn(w, r, actor)
		}
		if e != nil {
			a.explainSize(w, r, actor, e)
			methodError(w, e)
		}
	}
}
func (a api) json(w http.ResponseWriter, r *http.Request, v any, nullable ...string) error {
	ct, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || ct != "application/json" {
		return media.ErrInvalid
	}
	if r.ContentLength > a.o.MaxJSONBytes {
		return &http.MaxBytesError{Limit: a.o.MaxJSONBytes}
	}
	r.Body = http.MaxBytesReader(w, r.Body, a.o.MaxJSONBytes)
	data, e := io.ReadAll(r.Body)
	if e != nil {
		return normalizeJSONError(e)
	}
	return decodeObject(data, v, nullable...)
}

func normalizeJSONError(e error) error {
	// Preserve MaxBytesError for 413; don't expose parser errors in responses.
	if _, ok := e.(*http.MaxBytesError); ok {
		return e
	}
	return media.ErrInvalid
}
func scope(r *http.Request) (media.OwnerRef, string) {
	return media.OwnerRef{Type: r.PathValue("owner_type"), ID: r.PathValue("owner_id")}, r.PathValue("slot")
}
func assetID(r *http.Request) (media.AssetID, error) { return media.ParseAssetID(r.PathValue("asset")) }
func sessionID(r *http.Request) (media.UploadID, error) {
	id := media.UploadID(r.PathValue("session"))
	if !id.Valid() {
		return "", media.ErrInvalid
	}
	return id, nil
}
func noQuery(r *http.Request) error { _, e := strictQuery(r.URL); return e }

type attachmentDTO struct {
	ID             media.AttachmentID `json:"id"`
	AssetID        media.AssetID      `json:"asset_id"`
	OwnerType      string             `json:"owner_type"`
	OwnerID        string             `json:"owner_id"`
	Slot           string             `json:"slot"`
	Collection     string             `json:"collection"`
	Locale         string             `json:"locale,omitempty"`
	Position       int                `json:"position"`
	PinnedRevision media.Revision     `json:"pinned_revision,omitempty"`
	Metadata       map[string]string  `json:"metadata,omitempty"`
}

func attachment(v media.Attachment) attachmentDTO {
	return attachmentDTO{v.ID, v.AssetID, v.Owner.Type, v.Owner.ID, v.Slot, v.Collection, v.Locale, v.Position, v.PinnedRevision, v.Metadata}
}
func attachments(v []media.Attachment) []attachmentDTO {
	out := make([]attachmentDTO, 0, len(v))
	for _, u := range v {
		out = append(out, attachment(u))
	}
	return out
}

type uploadDTO struct {
	Asset      media.Summary  `json:"asset"`
	Attachment *attachmentDTO `json:"attachment,omitempty"`
}

func uploaded(v media.UploadResult) uploadDTO {
	o := uploadDTO{Asset: v.Asset.Summary()}
	if v.Attachment.ID != "" {
		u := attachment(v.Attachment)
		o.Attachment = &u
	}
	return o
}

type placementBody struct {
	Collection  string            `json:"collection,omitempty"`
	Locale      string            `json:"locale,omitempty"`
	Position    int               `json:"position,omitempty"`
	PinRevision bool              `json:"pin_revision,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

func (p placementBody) placement() media.Placement {
	return media.Placement{Collection: p.Collection, Locale: p.Locale, Position: p.Position, PinRevision: p.PinRevision, Metadata: p.Metadata}
}

type attachBody struct {
	AssetID media.AssetID `json:"asset_id"`
	placementBody
}

func (b attachBody) input(o media.OwnerRef, slot string) media.AttachInput {
	return media.AttachInput{Owner: o, Slot: slot, AssetID: b.AssetID, Collection: b.Collection, Locale: b.Locale, Position: b.Position, PinRevision: b.PinRevision, Metadata: b.Metadata}
}
func (a api) describe(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	o, slot := scope(r)
	v, e := a.o.Service.DescribeSlot(r.Context(), actor, o, slot)
	if e != nil {
		return e
	}
	writeJSON(w, 200, v)
	return nil
}
func (a api) list(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	o, slot := scope(r)
	v, e := a.o.Service.ListSlot(r.Context(), actor, o, slot)
	if e != nil {
		return e
	}
	writeJSON(w, 200, attachments(v))
	return nil
}
func (a api) placed(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	o, slot := scope(r)
	rows, e := a.o.Service.ListSlotMedia(r.Context(), actor, o, slot)
	if e != nil {
		return e
	}
	type item struct {
		Attachment attachmentDTO            `json:"attachment"`
		Asset      media.Summary            `json:"asset"`
		Variations []media.VariationSummary `json:"variations"`
	}
	out := make([]item, 0, len(rows))
	for _, v := range rows {
		out = append(out, item{attachment(v.Attachment), v.Asset, v.Variations})
	}
	writeJSON(w, 200, out)
	return nil
}
func (a api) attach(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	q, e := strictQuery(r.URL, "replace")
	if e != nil {
		return e
	}
	replace, e := boolean(q, "replace")
	if e != nil {
		return e
	}
	var b attachBody
	if e = a.json(w, r, &b); e != nil {
		return e
	}
	o, slot := scope(r)
	var v media.Attachment
	if replace {
		v, e = a.o.Service.ReplaceSingle(r.Context(), actor, b.input(o, slot))
	} else {
		v, e = a.o.Service.Attach(r.Context(), actor, b.input(o, slot))
	}
	if e != nil {
		return e
	}
	writeJSON(w, 200, attachment(v))
	return nil
}
func (a api) sync(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	var b struct {
		Attachments *[]attachBody `json:"attachments"`
	}
	if e := a.json(w, r, &b); e != nil {
		return e
	}
	if b.Attachments == nil {
		return media.ErrInvalid
	}
	o, slot := scope(r)
	in := make([]media.AttachInput, 0, len(*b.Attachments))
	for _, u := range *b.Attachments {
		in = append(in, u.input(o, slot))
	}
	v, e := a.o.Service.Sync(r.Context(), actor, o, slot, in)
	if e != nil {
		return e
	}
	writeJSON(w, 200, attachments(v))
	return nil
}
func (a api) detach(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	id, e := media.ParseAttachmentID(r.PathValue("attachment"))
	if e != nil {
		return e
	}
	o, slot := scope(r)
	if e = a.o.Service.Detach(r.Context(), actor, o, slot, id); e != nil {
		return e
	}
	w.WriteHeader(204)
	return nil
}
func (a api) reorder(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	var b struct {
		IDs *[]media.AttachmentID `json:"attachment_ids"`
	}
	if e := a.json(w, r, &b); e != nil {
		return e
	}
	if b.IDs == nil || len(*b.IDs) > 1000 {
		return media.ErrInvalid
	}
	o, slot := scope(r)
	if e := a.o.Service.Reorder(r.Context(), actor, o, slot, *b.IDs); e != nil {
		return e
	}
	w.WriteHeader(204)
	return nil
}
func boolean(q url.Values, k string) (bool, error) {
	if !q.Has(k) {
		return false, nil
	}
	switch q.Get(k) {
	case "true", "1":
		return true, nil
	case "false", "0":
		return false, nil
	default:
		return false, media.ErrInvalid
	}
}
func filename(r *http.Request, q url.Values) (string, error) {
	f := q.Get("filename")
	if h := r.Header.Get("Content-Disposition"); h != "" {
		kind, p, e := mime.ParseMediaType(h)
		if e != nil || kind != "attachment" || q.Has("filename") {
			return "", media.ErrInvalid
		}
		f = p["filename"]
	}
	if f == "" {
		return "", media.ErrInvalid
	}
	return f, nil
}
func (a api) body(w http.ResponseWriter, r *http.Request, n int64) (io.Reader, error) {
	if r.ContentLength > n {
		return nil, &http.MaxBytesError{Limit: n}
	}
	if r.Body == nil {
		return nil, media.ErrInvalid
	}
	// Raw-only transport, including resumable chunks. Browser forms are
	// separately parsed by readUpload.
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))), "multipart/") {
		return nil, media.ErrInvalid
	}
	return http.MaxBytesReader(w, r.Body, n), nil
}
func (a api) upload(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	q, e := strictQuery(r.URL, "filename", "mode", "deduplicate", "pin_revision", "collection", "locale", "position")
	if e != nil {
		return e
	}
	body, e := a.readUpload(w, r, q, "mode", "deduplicate", "pin_revision", "collection", "locale", "position", "sha256", "metadata", "presentation")
	if e != nil {
		return e
	}
	defer body.close()
	dedup, e := boolean(q, "deduplicate")
	if e != nil {
		return invalid(w, "deduplicate")
	}
	pin, e := boolean(q, "pin_revision")
	if e != nil {
		return invalid(w, "pin_revision")
	}
	pos := 0
	if q.Has("position") {
		pos, e = strconv.Atoi(q.Get("position"))
		if e != nil {
			return invalid(w, "position")
		}
	}
	mode := q.Get("mode")
	if mode == "" {
		mode = "attach"
	}
	if mode != "attach" && mode != "asset" && mode != "replace" {
		return invalid(w, "mode")
	}
	if mode == "asset" && (q.Has("pin_revision") || q.Has("collection") || q.Has("locale") || q.Has("position") || q.Has("metadata")) {
		return media.ErrInvalid
	}
	o, slot := scope(r)
	in := media.UploadInput{Owner: o, Slot: slot, Filename: body.filename, Body: body.reader, Deduplicate: dedup, ExpectedSize: body.size, ExpectedSHA256: body.digest}
	p := media.Placement{Collection: q.Get("collection"), Locale: q.Get("locale"), Position: pos, PinRevision: pin}
	if q.Has("metadata") {
		if e = decodeFormObject(q.Get("metadata"), &p.Metadata); e != nil {
			return e
		}
	}
	if q.Has("presentation") {
		if e = decodeFormObject(q.Get("presentation"), &in.Presentation); e != nil {
			return e
		}
	}
	var result media.UploadResult
	switch mode {
	case "asset":
		result.Asset, e = a.o.Service.Upload(r.Context(), actor, in)
	case "replace":
		result, e = a.o.Service.UploadAndReplaceSingle(r.Context(), actor, in, p)
	default:
		result, e = a.o.Service.UploadAndAttach(r.Context(), actor, in, p)
	}
	if e != nil {
		return e
	}
	writeJSON(w, 201, uploaded(result))
	return nil
}
func (a api) link(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	if a.o.Signer == nil {
		return media.ErrNotFound
	}
	var b struct {
		AssetID      media.AssetID      `json:"asset_id"`
		AttachmentID media.AttachmentID `json:"attachment_id"`
		Variation    string             `json:"variation"`
		TTL          int64              `json:"ttl_seconds"`
	}
	if e := a.json(w, r, &b); e != nil {
		return e
	}
	if b.TTL < 1 || b.TTL > 3600 {
		return media.ErrInvalid
	}
	o, slot := scope(r)
	link, e := a.o.Signer.Issue(r.Context(), actor, media.DownloadRequest{Owner: o, Slot: slot, AttachmentID: b.AttachmentID, AssetID: b.AssetID, Label: b.Variation}, time.Duration(b.TTL)*time.Second)
	if e != nil {
		return e
	}
	writeJSON(w, 200, map[string]string{"url": link})
	return nil
}
func (a api) catalog(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	q, e := strictQuery(r.URL, "after", "limit")
	if e != nil {
		return e
	}
	n := 25
	if q.Has("limit") {
		n, e = strconv.Atoi(q.Get("limit"))
		if e != nil {
			return media.ErrInvalid
		}
	}
	v, e := a.o.Service.Catalog(r.Context(), actor, media.AssetID(q.Get("after")), n)
	if e != nil {
		return e
	}
	writeJSON(w, 200, v)
	return nil
}
func (a api) asset(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	id, e := assetID(r)
	if e != nil {
		return e
	}
	v, e := a.o.Service.ReadAsset(r.Context(), actor, id)
	if e != nil {
		return e
	}
	writeJSON(w, 200, v)
	return nil
}
func (a api) metadata(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	id, e := assetID(r)
	if e != nil {
		return e
	}
	var b media.MetadataPatch
	if e = a.json(w, r, &b, "filename", "tags", "metadata", "translations"); e != nil {
		return e
	}
	v, e := a.o.Service.UpdateMetadata(r.Context(), actor, id, b)
	if e != nil {
		return e
	}
	writeJSON(w, 200, v)
	return nil
}
func (a api) deleteAsset(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	id, e := assetID(r)
	if e != nil {
		return e
	}
	if e = a.o.Service.DeleteUnused(r.Context(), actor, id); e != nil {
		return e
	}
	w.WriteHeader(204)
	return nil
}
func (a api) usages(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	id, e := assetID(r)
	if e != nil {
		return e
	}
	v, e := a.o.Service.Usages(r.Context(), actor, id)
	if e != nil {
		return e
	}
	writeJSON(w, 200, attachments(v))
	return nil
}
func (a api) replaceSource(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	id, e := assetID(r)
	if e != nil {
		return e
	}
	q, e := strictQuery(r.URL, "filename", "expected_revision")
	if e != nil {
		return e
	}
	body, e := a.readUpload(w, r, q, "expected_revision", "sha256")
	if e != nil {
		return e
	}
	defer body.close()
	revision, e := strconv.ParseInt(q.Get("expected_revision"), 10, 64)
	if e != nil || revision < 1 {
		return invalid(w, "expected_revision")
	}
	in := media.ReplaceInput{AssetID: id, ExpectedRevision: media.Revision(revision), Filename: body.filename, Body: body.reader, ExpectedSize: body.size, ExpectedSHA256: body.digest}
	v, e := a.o.Service.ReplaceSource(r.Context(), actor, in)
	if e != nil {
		return e
	}
	writeJSON(w, 200, v.Summary())
	return nil
}
func (a api) conversion(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	id, e := assetID(r)
	if e != nil {
		return e
	}
	j, e := a.o.Service.QueueConversion(r.Context(), actor, id, r.PathValue("label"))
	if e != nil {
		return e
	}
	writeJSON(w, 202, map[string]any{"job_id": j.ID, "state": j.State})
	return nil
}

type sessionDTO struct {
	ID        media.UploadID    `json:"id"`
	Size      int64             `json:"size"`
	PartSize  int64             `json:"part_size"`
	Received  []int             `json:"received"`
	ExpiresAt time.Time         `json:"expires_at"`
	State     media.UploadState `json:"state"`
	Result    media.AssetID     `json:"asset_id,omitempty"`
}

func session(v media.SessionInfo) sessionDTO {
	received := v.Received
	if received == nil {
		received = []int{}
	}
	return sessionDTO{v.ID, v.Size, v.PartSize, received, v.ExpiresAt, v.State, v.Result}
}
func (a api) begin(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	var b struct {
		Filename string `json:"filename"`
		Size     int64  `json:"size"`
		PartSize int64  `json:"part_size"`
		SHA256   string `json:"sha256"`
		TTL      int64  `json:"ttl_seconds"`
	}
	if e := a.json(w, r, &b); e != nil {
		return e
	}
	if b.TTL < 60 || b.TTL > 86400 {
		return invalid(w, "ttl_seconds")
	}
	if cw, ok := w.(*clientWriter); ok {
		if n := cw.opts.ScannerBytes; n > 0 && b.Size > n {
			if own, ok := a.slotMaximum(r, actor); ok {
				n = min(n, own)
			}
			explain(w, "size", "too_large", n)
			return media.ErrInvalid
		}
		if n := capBytes(min(a.o.MaxUploadBytes, 16<<20), cw.opts.ProxyBodyBytes); min(b.Size, b.PartSize) > n {
			explain(w, "part_size", "too_large", n)
			return media.ErrInvalid
		}
	}
	o, slot := scope(r)
	v, e := a.o.Service.BeginMultipart(r.Context(), actor, media.BeginUpload{Owner: o, Slot: slot, Filename: b.Filename, Size: b.Size, PartSize: b.PartSize, SHA256: b.SHA256, TTL: time.Duration(b.TTL) * time.Second})
	if e != nil {
		return e
	}
	writeJSON(w, 201, session(v))
	return nil
}
func (a api) session(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	id, e := sessionID(r)
	if e != nil {
		return e
	}
	v, e := a.o.Service.MultipartStatus(r.Context(), actor, id)
	if e != nil {
		return e
	}
	writeJSON(w, 200, session(v))
	return nil
}
func (a api) part(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	id, e := sessionID(r)
	if e != nil {
		return e
	}
	n, e := strconv.Atoi(r.PathValue("number"))
	if e != nil || n < 1 || n > 10000 {
		return invalid(w, "number")
	}
	digests := r.Header.Values("X-Content-SHA256")
	if len(digests) != 1 || digests[0] == "" {
		return invalid(w, "X-Content-SHA256")
	}
	body, e := a.body(w, r, min(a.o.MaxUploadBytes, 16<<20))
	if e != nil {
		return e
	}
	v, e := a.o.Service.PutPart(r.Context(), actor, id, n, digests[0], body)
	if e != nil {
		return e
	}
	writeJSON(w, 200, session(v))
	return nil
}
func (a api) complete(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	id, e := sessionID(r)
	if e != nil {
		return e
	}
	var b struct {
		Placement *placementBody `json:"placement"`
	}
	if e = a.json(w, r, &b, "placement"); e != nil {
		return e
	}
	var p *media.Placement
	if b.Placement != nil {
		v := b.Placement.placement()
		p = &v
	}
	out, e := a.o.Service.CompleteMultipart(r.Context(), actor, id, p)
	if e != nil {
		return e
	}
	writeJSON(w, 200, uploaded(out))
	return nil
}
func (a api) abort(w http.ResponseWriter, r *http.Request, actor media.Actor) error {
	if e := noQuery(r); e != nil {
		return e
	}
	id, e := sessionID(r)
	if e != nil {
		return e
	}
	if e = a.o.Service.AbortMultipart(r.Context(), actor, id); e != nil {
		return e
	}
	w.WriteHeader(204)
	return nil
}
