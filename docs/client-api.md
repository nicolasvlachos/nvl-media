# Optional client API

The default management API has 21 operations. Enable this profile to add four authenticated GET operations, validation details on request and the [generated TypeScript client](../media/web/media.d.mts). The [client OpenAPI document](client-openapi.json) describes all 25 operations in a Laravel web group. The [standard](openapi.json) and [Laravel](laravel-openapi.json) profiles remain available.

## Registration

```go
client := httpmedia.ClientOptions{
    Origins: resolveLibraryOwners, // func(context.Context, media.Actor) ([]media.OwnerRef, error)
    ProxyBodyBytes: 12 << 20,
    ScannerBytes: 8 << 20,
}
pkg := laravelmedia.Configure(options).WithClientAPI(client)
```

Configure `APIBase` and the authenticated `DownloadRoute` on the bridge. The builder returns a separate registration and derives the download path from the bridge. For portable HTTP set `client.DownloadPath` to the same-origin authenticated route, then call `httpmedia.NewClientAPI(options, client)`. Mount delivery independently. Leave the existing identity resolver, mutation guard, middleware and request limits in place.

| Path below the API mount | TypeScript method | Result |
|---|---|---|
| `GET S/resources` | `listResources` | Placed media, original URLs and a dictionary of completed variants keyed by label |
| `GET S/limits` | `uploadLimits` | Authorized slot policy and effective budgets in bytes |
| `GET S/attachments/{attachment}/conversions/{job}` | `conversionStatus` | State, label and source revision |
| `GET /library` | `searchLibrary` | Tenant-scoped page of `items` with origin scope, original and variant URLs, plus an optional `next` cursor |

`S` is `/owners/{owner_type}/{owner_id}/slots/{slot}`. All four routes use the same host-authenticated actor as the existing management API. The three slot routes reject query parameters.

## Resources and progress

Resource URLs identify the placement. Each download rechecks delivery permission. They contain no bearer grant or storage key. Changing a dynamic source can change the bytes behind its URL. Only a pin holds a historical revision. Rendering a URL in an image tag assumes same-origin session authentication and a permitted image MIME. For header-based authentication, fetch with the appropriate host credentials.

An explicit conversion returns a `job_id`. Pass it with the attachment to read progress. Slot view permission and a second check on the actual asset and placement are required. No worker lease, failure text or storage reference is exposed.

| State | Meaning |
|---|---|
| `pending` | Queued or waiting for the next attempt |
| `processing` | Worker has claimed the job |
| `ready` | Job succeeded and the requested variation exists for this revision |
| `failed` | Job reached its terminal failure state |
| `obsolete` | Worker retired the job or the placement now follows another revision |

A pin can see only a job for its own revision. A different asset, mismatched placement or unrelated job kind returns 404. A successful job lacking a recorded variant returns 409. Refresh after an editor changes the placement.

Each resource and library item also has `srcsets`, keyed by [responsive set](cookbook.md#serve-responsive-images), and each variation has its `set` and `placeholder` when configured. `srcsets` is empty until a variation of a set is ready.

## Upload budgets

Set `ProxyBodyBytes` to the smallest effective upstream request allowance and `ScannerBytes` to the effective file scan limit. Zero means no extra cap is known. These are host inputs. The package cannot discover a reverse proxy or an external scanner's configuration. Enforce the scanner policy for service calls outside HTTP too.

- `max_raw_bytes` combines API, slot, scanner and proxy caps.
- `max_form_file_bytes` reserves `max_form_overhead_bytes` from the proxy allowance. This conservative budget can be zero. The server validates actual form framing and the entire request independently.
- `max_part_bytes` is bounded by the request budget and 16 MiB. A resumable session uses a nominal part size of at least 64 KiB and at most 10,000 parts. `max_multipart_bytes` accounts for the complete file, scanner, slot and part count. Zero indicates the client should avoid this transport.
- `slot` contains MIME types, file count, original file limit and conversion labels. Actual content, available capacity, permissions and scanner acceptance are checked on write.

## Library

The host callback resolves one to 256 permitted origin owners from verified identity and application state. Use a dedicated reusable-library owner for a large tenant. No callback or an empty list denies access. The service admits each owner and requires `LibraryAction`, then checks `ViewAction` on the assets. The unused filter requires `UsagesAction` on each origin and matching asset. It checks all placements, including those outside the origin. A denied row fails the page. Legacy `GET /assets` still requires the separate global catalog grant. Deny that grant for tenant roles. Likewise check origin ownership whenever receiving an asset ID.

| Parameter | Semantics |
|---|---|
| `q` | Literal filename substring, ASCII case folding, no wildcard syntax |
| `tag`, `mime` | Exact presentation tag and MIME |
| `from`, `before` | Inclusive creation instant and exclusive end in RFC 3339 |
| `unused` | True selects assets without any attachment |
| `order` | `id` (default), `name`, `oldest` or `newest`. Ties use ascending ID |
| `limit`, `after` | 1–100 results, default 30. Supply the returned `next` cursor with the same order and filters |

Each item holds the `asset` summary, its origin as `owner_type`, `owner_id` and `slot`, the original `url` and a dictionary of completed `variations` for the current revision. These links carry `library=1`. They always select the current source at its origin, even when the asset is unattached, pinned or placed there more than once. Each download requires `LibraryAction` on the origin owner and `DownloadAction` on the asset, with no attachment in the policy target. An anonymous public route never serves them. Use the links from `listResources` for a particular placement or a pinned revision.

The cursor is an opaque string holding a sort position. Return it unchanged. It grants no access, and it can include the last filename or creation time that the client already received. Any other value, or a cursor from a different order, returns 400. Pagination uses a fresh snapshot per request. Renaming or deleting the last returned asset does not move the boundary. A file renamed or created during a search can still move to a page you have already read. The PostgreSQL and memory implementations apply tenant and filter predicates before paging. Custom read transactions must implement `media.LibraryReader` for this opt-in feature and return the current variations with the assets. No migration or new index is required. Measure large filename searches with your own data before adding an index.

## Validation details and generated client

Send `X-Media-Errors: detailed` to request `field` and `details` on media 400 and 413 responses. The handler keeps the original status and `error` code. For example, an invalid page limit returns

```json
{"error":"invalid_request","field":"limit","details":{"reason":"invalid_value"}}
```

Use `details.max_bytes` when present. For a slot upload it is the largest file that the slot, server, scanner and proxy all accept in that raw or form request. It is omitted when the actor cannot view the slot, when the failure is not about file size, and when `replaceSource` exceeds a server or proxy limit, because the origin slot may allow less. A domain failure without an unambiguous field uses `request`. Clients must still accept simple errors and upstream responses, including framework CSRF failures. The generated runtime requests details by default. Pass `{detailed: false}` to opt out. Methods accept a single typed argument object with path and query keys, documented headers, `body` and optional `signal`. A browser `File` supplies its filename automatically unless the request already sets a name or content disposition. Boolean query flags also accept native booleans. `replaceSource` requires `expected_revision` with raw bytes. With `FormData`, supply it either as the argument or as a form field, never both. HTTP 204 resolves to `undefined`. Failed HTTP responses throw `MediaError`. Fetch cancellation and network failures propagate. The runtime has no automatic retries and follows no redirects.

Run `make api` after editing the route registry or schemas. `python3 internal/scripts/client.py --check` detects stale generated files. `make web-check` requires Node 22+ and TypeScript with NodeNext support. The [cookbook](cookbook.md) includes a browser upload.

## Optional manager

The [starter](../adapters/laravel/examples/starter/main.go) mounts `mediaweb.Manager` at `/manager/index.html` through `http.StripPrefix("/manager", handler)`. The host chooses the owner, slot and request authorization callback. The callback runs for the page and its assets. Only the embedded page, styles and four scripts are served. The manager uses the same-origin API, the Laravel XSRF cookie when present, and no separate privileged endpoints. The API remains responsible for authorization. The UI offers direct file uploads, single-slot replacement, library browsing, attaching, pinning, detaching, conversion and preview. Images, videos and PDFs show their thumbnails. It offers conversions only for the types in the slot's `conversion_mimes`. Use the generated client directly for multipart and administrative workflows.
