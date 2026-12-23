# Optional net/http management API

All domain functionality stays in the Go service. The HTTP adapter is an optional REST-oriented transport; it exposes no raw keys and supports vanilla net/http, other frameworks that mount http.Handler, and Laravel Go.

After authentication and mutation checks, an already cancelled or expired management request stops before parsing the body or entering the service. When the connection is still writable the response uses the existing 503 `media_unavailable` contract. A disconnect after a commit cannot undo that commit. Check the persisted revision or session state before retrying.

In Laravel Go, an unavailable service during management initialization returns HTTP 503 with the same JSON error code as other availability failures. The [application tests](laravel-go.md#application-tests) check every declared operation/status pair, including errors supplied by host policies.

## Mount and middleware

```go
api, err := httpmedia.NewAPI(httpmedia.APIOptions{
    Service: svc,
    Actor: resolveAuthenticatedActor,
    Signer: signer,
    Mutation: verifyMutationRequest,
    MaxJSONBytes: 1 << 20,
    MaxUploadBytes: 32 << 20,
    MaxFormOverheadBytes: 128 << 10,
    FormTempDir: "/srv/nvl-media/form-tmp", // private, host-provisioned directory
})
if err != nil { return err }
mux.Handle("/media/api/", http.StripPrefix("/media/api", api))
mux.Handle("/media/download", httpmedia.Handler(httpmedia.Options{
    Service: svc, Actor: resolveAuthenticatedActor, Signer: signer,
}))
```

Actor resolution must be a host-verified authentication mechanism, never from request JSON, a self-asserted header or unchecked query parameter. NewAPI installs SecurityHeaders, Authenticate and ProtectMutations. With no Mutation guard, writes are disabled (405). Cookie-based clients need proper CSRF verification; token-based hosts must authenticate a genuine non-cookie bearer credential. Use host rate limiting, CORS allowlists, TLS, per-actor quotas and request timeouts; the package does not implement session authentication or an identity provider. A guard may be called for any non-GET/HEAD request.

SecurityHeaders, Authenticate, ActorFromContext/ContextActor and ProtectMutations can also be composed independently. Mount delivery separately from the API because signed bearer grants and opt-in anonymous public delivery intentionally have different authentication semantics. Do not mount PublicOnly as an attempted fallback for denied authenticated requests.

The catalog and asset-level management routes obey the origin asset's authorizer. The owner-scoped /media endpoint returns attachment + safe asset summary for its effective revision + available variation metadata. This is preferable for rendering a used shared asset (e.g. an invoice) without requiring an origin-model management grant.

## Optional client profile

The [client profile](client-api.md) adds four GET operations and negotiated validation details to a separately configured API. Its [OpenAPI document](client-openapi.json) also describes the original operations. The two default contracts below remain unchanged.

## Contract

All management response timestamps (`created_at`, `updated_at` and `expires_at`) are RFC 3339 UTC strings ending in `Z`. The fractional part can contain up to nine digits. For example, a stored `2026-01-01T00:01:02.123456+05:30` is returned as `2025-12-31T18:31:02.123456Z`. Reading from a different host timezone leaves the representation unchanged. Compare parsed instants when upgrading clients that cache pre-v1 responses.

Send exactly one JSON object wherever the route expects an object. A top-level `null` returns HTTP 400 before any change. For multipart completion, `{}` and `{"placement":null}` publish an unattached asset and `{"placement":{}}` also attaches it. A nullable metadata patch field such as `{"tags":null}` leaves that field unchanged. Use `{"tags":[]}` to clear it.

Paths below are relative to the API mount. Let S = /owners/{owner_type}/{owner_id}/slots/{slot}. JSON requests require application/json, unknown fields and extra JSON documents are rejected, and query parameters are allowlisted/single-valued. Initial upload and source replacement accept raw file bytes or browser multipart/form-data. Raw uploads require a filename query parameter or Content-Disposition attachment; filename—not both. The private resumable-session chunk endpoint remains raw-only. Content-Type is not trusted to identify file bytes. Default max JSON size is 1 MiB and max file size 32 MiB; slot limits, part limits and scanner policy still apply. JSON output uses snake_case.

| Method | Path | Input / result |
|---|---|---|
| GET | S | Safe slot description |
| GET | S/attachments | Association list |
| GET | S/media | Enriched effective history-aware media and variations |
| POST | S/attachments | asset_id, collection, locale, position, pin_revision, metadata (optional replace=true query) |
| PUT | S/attachments | {"attachments":[…]} replaces desired placements; explicit empty array clears |
| DELETE | S/attachments/{attachment} | Detach only |
| PUT | S/order | {"attachment_ids":[…]} exact full ordering |
| POST | S/uploads | Raw body with filename or multipart form with file; mode=attach (default)/asset/replace, optional deduplicate, pin_revision, collection, locale, position; X-Content-SHA256 or form sha256; form metadata/presentation JSON |
| POST | S/links | asset_id or attachment_id, variation, ttl_seconds; returns signed URL |
| POST | S/multipart | filename, size, part_size, sha256, ttl_seconds; creates private staging session |
| GET | /assets | Public reusable catalog; after, limit |
| GET | /assets/{asset} | Safe asset summary |
| PATCH | /assets/{asset} | filename, tags, metadata, translations pointer patch |
| DELETE | /assets/{asset} | Tombstones unused asset; background purge |
| GET | /assets/{asset}/usages | Reverse usage list, privileged global grant |
| PUT | /assets/{asset}/source | Raw body with filename or multipart form with file; expected_revision in query or form; X-Content-SHA256 or form sha256 optional |
| POST | /assets/{asset}/conversions/{label} | Queue job; compact job ID/state |
| GET | /multipart/{session} | Session status |
| PUT | /multipart/{session}/parts/{number} | One-based raw part with exactly one X-Content-SHA256 header |
| POST | /multipart/{session}/complete | {"placement":{…}} or {"placement":null} |
| DELETE | /multipart/{session} | Abort |

Laravel Go applications with CSRF middleware should use the [Laravel Go contract](laravel-openapi.json). Its mutation responses cover both the framework's `message` and the package's `error` on HTTP 403.

See [generated OpenAPI 3.1 contract](openapi.json) and [generated route catalog](http-api.json), generated from the same route registry that NewAPI registers, and [service signatures](service-api.json). Operator-only worker inspection/retry, processing, purge, reconciliation, storage relocation and copy operations are available on the Go service, not exposed by this default web API. Build explicitly authorized application-specific endpoints if these are needed. Do not pass client-controlled worker identity.

Property names in request schemas use their exact lowercase spelling. JSON objects, including form `metadata` and `presentation`, require unique decoded keys and valid Unicode. Duplicate names, case aliases for schema properties, malformed UTF-8 and lone surrogate escapes return 400 before mutation. Metadata and locale map keys remain case-sensitive.

JSON and form objects reject null in non-nullable properties, array items and map values. PATCH permits null for the top-level `filename`, `tags`, `metadata` and `translations` fields to leave those fields unchanged. Completion permits a null `placement`. Invalid nested nulls and repeated part checksum headers return HTTP 400 before mutation.

Both sequential and overlapping retries verify the committed part against its recorded size and digest. If it is unavailable or changed, restore it from a trusted backup or abort and start a fresh upload.

A repeated attachment request with `pin_revision=true` promotes an existing dynamic placement in place. Slot media and downloads use the filename and presentation captured at pin time. Use the exact attachment ID. A variation may still be pending and returns 404 until generated for that revision.

An upload with `deduplicate=true` returns the library asset as selected at commit. With `mode=replace`, an existing historical pin that would serve different bytes causes HTTP 409 and keeps its original attachment. An equal digest also requires the pinned object to be present and readable. A missing pinned object returns 404. A changed or truncated object returns 409. Send `deduplicate=false` when you intend to create a new asset and replace that placement.

A host can reserve a fully staged session with the Go-only [QueueMultipartCompletion](laravel-go.md#owner-transactions) method. Synchronous completion of a pending reservation returns 409. Poll session status for publication. A completed retry accepts an omitted collection or its slot name, and treats missing and empty metadata as equivalent. A missing or null placement still differs from an empty placement object. After source replacement the response identifies revision 1 and the current association, subject to current and historical view rights. Fetch the asset endpoint separately for the latest revision. The worker and job controls have no new HTTP routes.

## Browser multipart/form-data

Both upload and replacement endpoints accept an ordinary multipart form with **exactly one** file part named `file`. For multiple files, send separate requests, respecting slot limits. This API intentionally does not promise atomic bulk upload.

- Filename comes from the file part; do not send a filename query parameter or a top-level Content-Disposition with a form. Paths embedded in filenames are rejected.
- Upload fields: `mode`, `deduplicate`, `pin_revision`, `collection`, `locale`, `position`, optional `sha256`, `metadata` (attachment metadata JSON object), and `presentation` (asset presentation JSON object containing tags, metadata and translations).
- Source replacement fields: `expected_revision` (required as query or form field), optional `sha256`. SHA-256 describes the exact file bytes, not the MIME envelope. Never send both the checksum header and form checksum.
- The six ordinary upload options and expected_revision may occur in the query string instead, but never in both query and form. Unknown/duplicate fields, extra file parts, path-like filenames, nested file field names, transfer encodings, empty files, malformed framing and limit violations are rejected. Boolean values use true/false or 1/0. Mode asset cannot include placement options or attachment metadata.
- Fields can precede or follow the file. The adapter streams to an exclusive 0600 temporary file, validates the complete envelope (including trailing data), then re-enters normal domain ingestion for bounded MIME checks, checksums and scanning. The multipart spool is removed after success or failure. There is deliberately no side effect before the entire envelope is accepted.
- `MaxUploadBytes` bounds file bytes. `MaxFormOverheadBytes` bounds non-file headers, fields and epilogue (default 128 KiB, configurable 1 KiB–1 MiB); total wire limit is their sum. Ordinary fields are capped at 4 KiB, JSON fields also respect MaxJSONBytes and aggregate overhead. `FormTempDir` controls the private HTTP spool; core Config.TempDir controls the separate domain ingestion spool. Provision capacity for both under concurrent uploads. Files remain out of web roots. Request-time cleanup is not crash cleanup: provision dedicated temp directories and an age-based janitor longer than maximum request duration.
- Mount the API behind host authentication, quota/rate limits, read deadlines and a verified mutation guard. For a cookie-session browser use a host-validated CSRF request header. Do not have middleware call ParseMultipartForm/FormValue or consume the request body before the handler. Hidden extra CSRF form fields are not part of this strict API; use the host's verified header/JavaScript form submission.

### Browser example

```js
const form = new FormData();
form.append("file", fileInput.files[0]);
form.append("mode", "attach");
form.append("collection", "documents");
form.append("metadata", JSON.stringify({ category: "legal" }));

const response = await fetch(
  "/media/api/owners/user/USER_ID/slots/documents/uploads",
  {
    method: "POST",
    credentials: "same-origin",
    headers: { "X-CSRF-Token": csrfToken }, // your host's verified CSRF header
    body: form
  }
);
if (!response.ok) throw new Error("Upload failed: " + response.status);
const uploaded = await response.json();
```

Do not manually set Content-Type for browser FormData; the browser provides the boundary.

### cURL browser-form equivalent

```sh
curl -X POST 'https://app.example/media/api/owners/website/main/slots/logo/uploads' \
  -H "Authorization: Bearer $APP_TOKEN" \
  -F 'file=@logo.png' -F 'mode=replace' -F 'pin_revision=true'

curl -X PUT 'https://app.example/media/api/assets/ASSET_ID/source' \
  -H "Authorization: Bearer $APP_TOKEN" \
  -F 'file=@new-logo.png' -F 'expected_revision=1'
```

For browser use the exact form contract in [OpenAPI](openapi.json). The raw and resumable alternatives are still available.

## Raw request examples

Assuming the host authenticates the example credential using its configured bearer resolver and admits the specific website slot:

```sh
curl -X POST 'https://app.example/media/api/owners/website/main/slots/logo/uploads?filename=logo.png&mode=replace' \
  -H "Authorization: Bearer $APP_TOKEN" \
  -H 'Content-Type: image/png' \
  --data-binary @logo.png

curl 'https://app.example/media/api/owners/website/main/slots/logo/media' \
  -H "Authorization: Bearer $APP_TOKEN"
```

Mode replace is atomic for a single-file slot: if upload or authorization fails, previous association remains. Former assets remain until explicit deletion or [pruning](maintenance.md#pruning-unused-files-and-old-versions). Mode asset creates an unattached library asset; mode attach publishes asset and placement in one transaction. Idempotent attachment uses the existing ID if the same placement exists.

API route errors contain a small JSON error code, not internal error strings. Statuses: 400 invalid_request; 401 unauthenticated; 403 forbidden/mutation_denied; 404 not_found; 405 writes_disabled or wrong method; 409 conflict/asset_in_use/stale_revision; 413 limit_exceeded; 503 media_unavailable. Unmatched net/http routes follow standard 404/405 behavior. Scanners/host policies can use media.ErrInvalid or media.ErrForbidden for an explicitly rejected input, while unexpected infrastructure failures are not exposed.

## Download conditions

Use the GET/HEAD handler for authorized delivery and the separate public-only handler when explicitly enabled. Application grants are bearer credentials. Redact grant query strings from logs and avoid leaking URLs.

After authorization, both seekable and streaming responses evaluate `If-Match` first using strong ETag comparison. A stale or weak-only match returns 412. A subsequent weak match on `If-None-Match` returns 304. Both preconditions accept a wildcard or tag lists, including repeated header lines. Neither response serves file bytes.

HEAD ignores Range. A successful HEAD returns 200 with the full Content-Length, no Content-Range and no body. A seekable GET supports byte ranges, including suffix ranges, and can return 206 or 416. The bytes unit is case insensitive. Unknown units are ignored. A zero-length suffix is unsatisfiable and is discarded when other members are present. If no member is satisfiable, the server can return 416 with `Content-Range: bytes */N`, private no-store caching and no file disposition or ETag. Go can ignore multi-range requests and send the full representation. A stale If-Range validator selects the full representation. Streaming GET ignores Range and sends the full representation when conditions pass.

Application grants expire at the exact issuance time plus the requested lifetime. Existing whole-second grants retain their original expiry. Treat the signed value as opaque.

For a seekable response, `ServeContent` checks the recorded size and rewinds once before sending content. A failed size check, rewind or single-range seek returns 503 before commitment. A range outside the file still returns 416. A streaming GET reads up to 32 KiB before sending HTTP 200. If either preflight fails, the server returns 503 after removing the file Content-Disposition, ETag, MIME type and length. Later failures leave a short body. Compare the received length with Content-Length, discard partial files and retry as appropriate. The optional `OnStreamError` hook reports streaming read and transfer errors. Keep request URLs, grants and provider details out of logs.

## Test

```sh
go test ./test/httpapi ./media/httpmedia
make fuzz
go run ./examples/local-http
```
