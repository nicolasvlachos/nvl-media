# nvl-media

[![Go Reference](https://pkg.go.dev/badge/github.com/nicolasvlachos/nvl-media/media.svg)](https://pkg.go.dev/github.com/nicolasvlachos/nvl-media/media)

A framework-independent reusable media library for Go. Store a company logo once, attach it to many owners, discover every usage, and preserve historical invoice media while the website follows the current source revision. Keep private user documents isolated in independently configured storage.

**v1.0.0** · MIT · Go 1.25+ core, standard library only. Optional modules require Go 1.27+ and use AWS SDK v2 or Laravel Go v0.4.0. PostgreSQL is the durable reference repository. Use memory for tests and development.

## Install

```sh
go get github.com/nicolasvlachos/nvl-media@v1.0.0
go get github.com/nicolasvlachos/nvl-media/adapters/laravel@v1.0.0 # optional
go get github.com/nicolasvlachos/nvl-media/adapters/s3@v1.0.0      # optional
```

## Start with a gallery

Run the [Laravel Go starter](adapters/laravel/examples/starter/README.md) to sign in, upload an image and generate a preview. For a service-only example, run `go run ./examples/basic` from this checkout.

```go
gallery := svc.For(product).Slot("gallery")
saved, err := gallery.Upload(ctx, actor, "front.jpg", file)
if err != nil { return err }
fmt.Println(saved.Attachment.ID)
items, err := gallery.List(ctx, actor)
```

- [Choose an operation](docs/cookbook.md#choose-the-operation) for a single logo replacement, a shared source change or an invoice pin.
- [Browse the cookbook](docs/cookbook.md) for Go and TypeScript examples.
- [Enable the client API](docs/client-api.md) for owner-scoped resources, upload budgets, progress and tenant library search. The default 21 routes stay unchanged. Four GET routes and the [media manager](media/web/manager.go) are opt-in.
- [Deploy it](docs/operations.md) with the migration, worker and recovery guide.

## Model

```mermaid
erDiagram
 ASSET ||--o{ ATTACHMENT : used_by
 ASSET ||--|{ REVISION : versions
 REVISION ||--o{ VARIATION : converts_to
 OWNER ||--o{ ATTACHMENT : has
 ATTACHMENT }o--o| REVISION : optionally_pins
```

A blob is not a relationship. Assets have independent identities and immutable source revisions. Attachments have their own owner aliases, slots, collections, locale, ordering and optional revision pins. Removal of one usage does not delete the bytes. Reuse is explicitly permitted only for public reusable assets; private uploads can attach only to their origin owner and slot.

## Quick start (from checkout)

```sh
go run ./examples/basic
go run ./examples/local-http
go test -race ./...
```

The basic example attaches a transparent PNG logo to a website, pins it to an invoice and fits the 22×11 source into a 15×15 box. The resulting JPEG measures 15×8. Replace its fixture scanner before deployment.

```go
import "github.com/nicolasvlachos/nvl-media/media"

// svc is configured once, actor comes from authentication.
website := media.OwnerRef{Type: "website", ID: "main"}
invoice := media.OwnerRef{Type: "invoice", ID: "invoice-42"}

stored, err := svc.UploadAndAttach(ctx, actor, media.UploadInput{
    Owner: website, Slot: "logo", Filename: "brand.png", Body: reader,
}, media.Placement{})
if err != nil { return err }

_, err = svc.Attach(ctx, actor, media.AttachInput{
    Owner: invoice, Slot: "logo", AssetID: stored.Asset.ID, PinRevision: true,
})
if err != nil { return err }
usages, err := svc.Usages(ctx, actor, stored.Asset.ID)
```

Register explicit slots with compatible rules.

```go
logo := media.Slot{
    Name: "logo", Disk: "public", Folder: "library/logos",
    Visibility: media.Public, Reusable: true, MaxFiles: 1,
    MaxBytes: 5 << 20, MIMEs: []string{"image/png", "image/jpeg"},
    AutoConvert: true,
    Conversions: []media.Conversion{
        {Label: "thumb", MaxWidth: 256, MaxHeight: 256,
         Format: media.PNG, Quality: 85, Fit: media.FitInside},
    },
}
documents := media.Slot{
    Name: "documents", Disk: "private",
    Folder: "{model_type}/{model_id}/{slot}",
    Visibility: media.Private, MaxFiles: 20,
    MaxBytes: 25 << 20, MIMEs: []string{"application/pdf"},
}
// Config.Slots: map[string][]media.Slot{
//     "website": {logo}, "invoice": {logo}, "user": {documents},
// }
```

No reflection, ORM model inheritance, global singleton or mandatory web framework. A model may implement MediaOwner() media.OwnerRef or construct the reference directly.

## Features

| Capability | Implementation |
|---|---|
| Typed IDs, immutable revisions, metadata/tags/translations | Core |
| Shared library, reverse usage, explicit public dedup, copy and relocation | Core |
| Attach, replace, sync, remove, order, collection and locale | Core |
| Images, video, audio, PDF, Office, CSV, ZIP and [your own types](docs/api.md#file-types) | Core |
| [Ready-made policies](docs/api.md#policies-and-scanning) for signed-in users, owners and trusted files | Core |
| [Add a file from a URL](docs/cookbook.md#add-a-file-from-a-url) with internal addresses blocked | Core + `fetch` |
| [Fallback pictures](docs/cookbook.md#show-a-fallback) and [application events](docs/cookbook.md#react-to-changes) | Core |
| Multiple storage disks, safe model-specific paths | Local + optional S3/R2 |
| MIME sniffing, bounded streams, checksum, scanner and slot validation | Core; ClamAV adapter |
| Source replacement, pins that preserve presentation, conversions for current and pinned revisions | Core |
| JPEG/PNG processing | Standard library, including JPEG EXIF rotation and reflection before resizing |
| [Responsive image sets](docs/cookbook.md#serve-responsive-images) with `srcset` and blurred placeholders | Core + optional client API |
| [Video and PDF thumbnails](docs/cookbook.md#make-video-and-pdf-thumbnails) | Optional FFmpeg and `pdftoppm` on the worker |
| [Bulk thumbnail rebuilds](docs/maintenance.md#rebuilding-thumbnails) after a recipe change | Core; Laravel Go command |
| WebP and optional AVIF | ImageMagick 7 with configured codec checks in Doctor |
| Durable conversion, purge and staged upload jobs with operator inspection and retry | PostgreSQL |
| Browser multipart/form-data + raw uploads | Optional net/http; bounded private form staging |
| Resumable chunk uploads | Private application-proxied staging |
| Authenticated downloads, app-signed URLs, opt-in public attachment delivery, local byte ranges | Core + net/http |
| Authenticated management API, token/CSRF mutation guard and request bounds | Optional net/http |
| Native Laravel Go package | Optional module, routes, migrations, owner transactions, commands, queue, scheduler |

## Documentation

| Guide | Covers |
|---|---|
| [Cookbook](docs/cookbook.md) | Common tasks in Go and TypeScript |
| [Configuration and Go API](docs/api.md) | Slots, policies, file types and service methods |
| [HTTP API](docs/http-api.md) · [Client API](docs/client-api.md) | Routes, middleware, uploads and downloads |
| [Laravel Go](docs/laravel-go.md) · [S3 and Cloudflare R2](adapters/s3/README.md) · [Local storage](docs/local-storage.md) | Integrations |
| [Architecture](docs/architecture.md) · [Security](docs/security.md) | How it works and what it protects |
| [Operations](docs/operations.md) · [Maintenance](docs/maintenance.md) | Migrations, workers, metrics, pruning and recovery |
| [Testing](docs/testing.md) · [Compatibility](docs/compatibility.md) · [Changelog](CHANGELOG.md) | Development and releases |

OpenAPI 3.1 contracts: [management](docs/openapi.json), [Laravel Go](docs/laravel-openapi.json) and [client](docs/client-openapi.json).

## Layout

| Folder | Contents |
|---|---|
| `media/` | The library |
| `media/database/`, `media/storage/` | PostgreSQL and in-memory records, files on local disks |
| `media/processor/`, `media/scanner/`, `media/fetch/` | Thumbnails, virus scanning, downloads from URLs |
| `media/httpmedia/`, `media/web/` | The HTTP API, the TypeScript client and the optional manager |
| `adapters/` | Laravel Go and S3, each a separate module |
| `docs/`, `examples/` | Guides and runnable examples |
| `internal/`, `test/` | Private helpers, scripts and tests |

## Scope

The library does not include provider-native multipart uploads, full-text search, CDN purging, video transcoding or arbitrary format conversion. The Laravel adapter targets [Laravel Go](https://go.laravel.com), not PHP Laravel. Your application supplies sign-in, permissions, quotas and backups.

## Contributing

See [contributing](.github/CONTRIBUTING.md) and [security](.github/SECURITY.md). Released under the [MIT license](LICENSE).
