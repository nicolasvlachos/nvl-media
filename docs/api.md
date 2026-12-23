# Configuration and service API

Use media.New(media.Config{...}) once; Config.Validate performs the same structural validation. See [local storage configuration](local-storage.md) and [HTTP API](http-api.md). It rejects missing repository, owner resolver, authorization or scanner, invalid slot definitions, invalid visibility/disk combinations, unsafe paths and duplicate conversions. Core uses a standard-library dependency set.

## Owner and slot handles

`svc.For(product).Slot("gallery")` captures a stable reference. Its `Upload`, `Replace`, `Attach`, `Detach`, `Describe`, `List`, `Open` and `Conversion` operations still require a context and verified actor. The original methods remain available for explicit placement options. See the [decision guide](cookbook.md#choose-the-operation) and [library policy](client-api.md#library).

## Configuring infrastructure

`Config.Observe` accepts an optional callback for [service and repository measurements](maintenance.md). Implement `ScannerChecker` or `StorageChecker` on adapters that can probe readiness without publishing content. Doctor gates these checks on WorkerAction.

- **Repo:** memory.New() for tests; postgres.New(db) for a registered database/sql PostgreSQL driver. Call repo.Migrate(ctx) once (unless Laravel owns migrations). Back up schema and objects together.
- **Disks:** name -> Store/Prefix/AllowPublic/AllowPrivate/PhysicallyPrivate. A private disk must genuinely be private; a boolean is not a cloud access control. Direct URL requires a public-only HTTPS base. Provider links require explicit opt-in and a capable Store.
- **Slots:** owner alias -> slice of named rules. Rules must be compatible for reuse. Maximum files applies to the whole owner slot, not each locale. MaxBytes bounds each upload (up to 1 GiB). No empty MIME list. Folder supports model type/id/slot placeholders only. Custom Accept runs on prepared bytes.
- **Auth and Owners:** trusted actor and real owner admission callbacks. Never accept these policies, actor identity, visibility, disk or key from client JSON.
- **Scanner:** fail closed on errors; use a live scanner and production content policy. There is no default. See [policies and scanning](#policies-and-scanning).
- **Types / Fetcher / OnEvent:** optional [file types](#file-types), [URL downloads](cookbook.md#add-a-file-from-a-url) and [event callback](cookbook.md#react-to-changes).
- **BeforeCommit:** optional [hook inside the transaction](cookbook.md#save-something-with-the-change) of each upload, replacement, deletion and placement.
- **Processor:** processor.Image{} for PNG/JPEG; Magick for additional supported delegates. Conversions store recipe snapshots on assets. For slots with conversions, built-in processors validate each configured image input MIME during setup. Custom processors can implement ConversionInputValidator.
- **Clock / StageTTL / WorkLease / TempDir:** injectable testing clock; default staging expiry 1h, worker lease 5m. Private temp directory with capacity planning. StagingDisk must be physically private, private-only, and have no direct/provider links.

## Policies and scanning

Permissions are required because uploads and private files are reachable from the web. These helpers cover the common cases in one line each. Replace any of them with your own function when rules get more specific.

| Setting | Helper | Effect |
|---|---|---|
| `Auth` | `media.AllowSignedIn(worker)` | Any valid actor can read and change media of any owner. Only the listed workers can run maintenance. Suits an admin panel where all users are trusted |
| `Auth` | `media.AllowOwners(can, worker)` | Calls `can(ctx, actor, owner)` to ask whether the actor may manage that owner's files. Suits applications where users have their own files |
| `Owners` | `media.AnyOwner()` | Skips the check that the owner record exists |
| `Scanner` | `media.NoScanning()` | Turns virus scanning off. Use it only when every uploader is trusted. Doctor reports it |

```go
worker := media.Actor{Type: "system", ID: "worker"}
svc, err := media.New(media.Config{
    Repo:    repo,
    Disks:   disks,
    Slots:   slots,
    Auth:    media.AllowSignedIn(worker),
    Owners:  media.AnyOwner(),
    Scanner: media.NoScanning(),
})
```

## File types

A slot accepts only the types it lists in `MIMEs`. The service detects each type from the content, and the extension must match.

| Group | MIME types |
|---|---|
| Images | `image/jpeg`, `image/png`, `image/gif`, `image/webp`, `image/avif`, `image/heic` |
| Video | `video/mp4`, `video/webm`, `video/quicktime` |
| Audio | `audio/mpeg`, `audio/mp4`, `audio/wav`, `audio/ogg`, `audio/flac` |
| Documents | `application/pdf`, `text/plain`, `text/csv`, Word, Excel, PowerPoint and OpenDocument types |
| Archives | `application/zip` |

A ZIP or Office file is identified from its directory without unpacking it. Macro-enabled Office files are rejected. SVG is not included because it can run scripts in the browser.

Add another type with a function that recognizes its first bytes:

```go
Types: []media.FileType{{
    MIME: "image/tiff", Extensions: []string{"tif", "tiff"},
    Match: func(b []byte) bool { return bytes.HasPrefix(b, []byte("II*\x00")) },
}},
```

Browsers always download registered types.

iPhone photos are usually HEIC, which most browsers cannot display. Add recipes to the slot and use `processor.Magick`, so that pages can show a JPEG or WebP thumbnail. `processor.Image` reads JPEG, PNG and GIF only. A thumbnail of an animated GIF shows its first frame.

## Worker readiness

The repository readiness check exercises both scheduler queries and the object journal. The PostgreSQL check verifies the [journal remainder definition](operations.md#database-migrations), including its type, zero default, nullability and validated bounds, even if the due queue is empty. Check migration status separately. Before polling jobs, call `Doctor` with a bounded context and a worker authorized for `WorkerAction`. Check every result even when the call returns a nil error. The [basic example](../examples/basic/main.go) shows this gate.

```go
checks, err := svc.Doctor(ctx, worker)
if err != nil { return err }
for _, check := range checks {
    if !check.Passed {
        return fmt.Errorf("media readiness failed for %s", check.Name)
    }
}
```

Processors can implement `media.FormatChecker` with `CheckFormat(context.Context, media.ImageFormat) error`. Each call to Doctor probes distinct input and output formats for slots with conversions. Magick uses real [codec round trips](operations.md#worker-codecs) and reports names such as `processor.avif`. A processor that also implements `media.SourceChecker` renders a sample of each configured type that recipes cannot produce, such as video, PDF, GIF and HEIC, reported as `processor.video/mp4`. Construction and validation stay independent of these probes.

## Image processing

Both built-in processors accept at most 64 MiB from the caller's current input position, including trailing bytes. The limit applies equally to files and streams. A non-seekable input needs temporary storage. The Go processor also checks the decoded pixel count. The upload slot may accept larger assets, so select a matching slot limit when every upload must be convertible.

Both built-in processors apply JPEG orientation before sizing. The standard `processor.Image` reads orientation 1–8 from the primary EXIF directory. Inspection stops at the first scan or 1 MiB. Missing or invalid orientation leaves the pixels in stored order.

Thumbnails are always sRGB and carry no color profile. Photos from phones often use a wider color space such as Display P3, so both processors convert the colors. `processor.Image` reads RGB profiles made of primaries and curves, which phones and cameras use. `processor.Magick` also reads CMYK and table-based profiles. A damaged or unsuitable profile is ignored, and the thumbnail keeps the stored colors.

| Choice | Output |
|---|---|
| Default or `FitInside` | Preserve aspect ratio without enlargement. Compute the limiting axis once, round the other to the nearest pixel with ties up, and keep at least one pixel. A 22×11 source in a 15×15 box becomes 15×8. |
| `FitCrop` | Crop the oriented source to the target aspect ratio, then resize to the exact target. Floor the cropped dimension to at least one pixel and discard any odd excess on the right or bottom. Small sources can enlarge. |
| JPEG | Composite alpha over white. A half-transparent red area becomes pink. |
| PNG | Preserve transparency. |

Before publishing a new variation, the service requires the requested crop dimensions and checks JPEG and PNG header dimensions against the processor's report. A mismatch returns `ErrConflict` before storage writes. This header check does not fully decode the file. Custom processors are responsible for producing valid bytes, including accurate WebP and AVIF geometry.

Both built-in processors check cancellation before work and between input and output calls. A blocked reader or writer needs its own timeout. Discard partial output on any conversion error.

ImageMagick probes the oriented size for both fitting and cropping and checks the encoded dimensions. Its resampling, color handling and encoding can differ from Go's nearest-neighbor implementation. Pin a processor and runtime for consistent visual output across workers.

`Generate` checks readability and exact byte count before returning an existing variation. This includes the winning object when two workers race. The check reads at most the recorded size plus one byte outside the repository callback. Reuse and concurrent winners verify the live journal digest when present. Confirmed rows migrated without a digest retain the length check. Final job recovery always requires a digest. Restore missing or damaged objects from a trusted backup and retry the original revision and label. Historical pins never fall back to a newer source.

## Service operations

`Asset.Summary()`, owner media, `SessionInfo.ExpiresAt` and `JobInfo.RunAt` use UTC. The PostgreSQL reader normalizes driver timestamps and legacy snapshot offsets, including pin timestamps and worker leases. Normalization preserves instants. The existing microsecond asset clock and nanosecond deadline rules still apply. Use `time.Time.Equal` for comparisons with values from external clocks.

Operations take a context and trusted actor. Returned errors support errors.Is; check ErrInvalid, ErrNotFound, ErrForbidden, ErrConflict, ErrLimit, ErrInUse, ErrStale. Use errors.As with SizeError to read the slot maximum when a file is too large. IDs parsed with ParseAssetID / ParseAttachmentID / ParseJobID / ParseUploadID. Close every returned download body.

| Group | Methods and semantics |
|---|---|
| Upload | Upload (unattached asset); UploadAndAttach (one publication transaction); UploadAndReplaceSingle (atomic single-slot replacement); ExpectedSize and ExpectedSHA256 optional; explicit Deduplicate and SkipConversions |
| Attachments | Attach (idempotent same placement), ReplaceSingle (atomic slot replacement), Sync (complete desired slot set), ClearSlot, Detach, DetachOwner, Reorder, ListSlot, ListSlotMedia (effective revision and variants), DescribeSlot (safe constraints) |
| Catalog | ReadAsset, Catalog (public reusable visible results, cursor), Usages (reverse references), UpdateMetadata (pointer patch), Copy (new ingestion), Relocate (unused asset only, revalidates) |
| Revisions | ReplaceSource (compare expected revision, optional ExpectedSize/ExpectedSHA256), Generate (current or still-pinned revision and registered label), QueueConversion (current revision) |
| Delete | DeleteUnused (rejects usages and tombstones with purge job), PurgeDeleted (repeatable cleanup), Reconcile (object recovery) |
| Retention | UnusedAssets (lists unattached files, private ones included), PruneUnused (deletes a page of them), PruneRevisions (retires replaced, unpinned sources). All three need an explicit cutoff. See [retention](maintenance.md#pruning-unused-files-and-old-versions) |
| Downloads | OpenDownload by owner+slot+attachment, unambiguous asset, or the current library source with Library, Open convenience, DirectURL public only, OpenPublicDownload opt-in public attachment only, ProviderURL explicit opt-in, LinkSigner.Issue/Open |
| Resumable | BeginMultipart, MultipartStatus, PutPart (1-based), CompleteMultipart, QueueMultipartCompletion (deferred upload and attachment), AbortMultipart, PruneMultipart |
| Operations | RunNext (claim/process one job), ReadJob (safe status), RetryJob (failed jobs only), Doctor (configuration, repository, optional storage and codec checks) |

Complete typed signatures are generated in [service-api.json](service-api.json); use Go documentation for fields and errors.

```go
attachments, err := svc.ListSlot(ctx, actor, website, "logo")
if err != nil { return err }
if len(attachments) == 0 { return media.ErrNotFound }
d, err := svc.OpenDownload(ctx, actor, media.DownloadRequest{
    Owner: website, Slot: "logo", AttachmentID: attachments[0].ID,
})
if err != nil { return err }
defer d.Body.Close()
```

Choose the exact attachment when an asset may be attached multiple ways. Supply a label only when the exact requested variation is expected to exist; there is no fallback to another revision or original.

For metadata see Presentation, Translation, MetadataPatch. A nil patch field leaves the previous value; an explicitly empty slice/map clears it. Attachment metadata is separate. To change a pinned relationship into a dynamic one explicitly detach and reattach. Pin a revision for issued invoices; store the asset and attachment identity, not a URL.

Attach, ReplaceSingle and Sync accept PinRevision on new and existing placements. A matching dynamic placement retains its ID and captures the current filename, presentation, update time and source revision. Further requests cannot refresh the pin. Sync still replaces position and attachment metadata for every submitted row. ListSlotMedia returns the effective summary and matching variations. ReadAsset returns the current library record.

An identical retry against an existing pin checks its frozen source and conversion definitions for slot compatibility. For example, an invoice that accepts only PNG can keep its pinned PNG after the website switches to JPEG. New placements and dynamic promotions must accept the current source. The host checks current owner, attachment and reuse permissions on every replay.

Deduplication returns the current asset selected in the transaction, including concurrent metadata edits. If a deduplicated `UploadAndReplaceSingle` would leave a pin pointing to different content, it returns `ErrConflict` and preserves the placement. For an identical-content historical pin, the service verifies the pinned object's size and SHA-256 outside the transaction and rechecks the placement and revision at commit. A missing object, changed bytes or a stale placement fails the request. To intentionally replace that placement with a distinct asset, submit the upload with deduplication disabled.

On a reuse hit, an `AutoConvert` slot queues missing conversions for the effective revision, including a historical pin. An existing variation or a pending or running job for the same asset, revision and label suppresses automatic scheduling. `SkipConversions` skips this scheduling without canceling prior work. Explicit `QueueConversion` calls remain independent. On source replacement the origin and dynamic placements contribute their enabled recipes. The new revision gets at most one automatic job per label. Pinned consumers stay on their original revisions.

`ReplaceSource`, `Relocate` and `UpdateMetadata` use the later of the commit-time clock and the current asset timestamp. The service truncates asset creation and modification times to UTC microseconds to match PostgreSQL. Timestamps can tie. Use `ExpectedRevision` to guard source replacement.

QueueMultipartCompletion(ctx, actor, uploadID, placement) returns a JobID for a fully staged session. The placement is required. Equivalent retries return the same ID. Omitting the collection selects the slot name. Empty and absent metadata match. A nil placement remains distinct from an empty placement. Changing the request or attempting synchronous completion of a reserved upload returns ErrConflict. Use MultipartStatus for the uploader and ReadJob for an authorized operator. A finished upload can be replayed through CompleteMultipart with the same effective placement and current view rights. After source replacement the returned asset identifies the original upload at revision 1. Access to the current asset, its association when present and the historical source is required. The association reflects its current state. Use ReadAsset for the latest source. See [owner transactions](laravel-go.md#owner-transactions) for commit and retry behavior.

For private folder routing, configure Folder: "{model_type}/{model_id}/{slot}"; the generated storage key starts under that folder and includes immutable IDs. To move an asset to another disk/owner slot use Relocate only when unused. Use Copy for new independent content.

`Copy` checks length and SHA-256 against the selected current or pinned original. A variation uses its own length and its journal digest, when available. Any caller-supplied `ExpectedSHA256` must match. Copy closes the source and checks the result before publishing or reusing the destination. A read, close or integrity failure leaves the destination unchanged. `Relocate` preserves concurrent edits to the filename and presentation. If the destination has an `Accept` callback and the filename changed after admission, retry the `ErrStale` result to validate the new name.

### Source ownership and finalization

The caller retains ownership of a supplied upload body. For storage reads owned by the service, `Copy`, `Generate`, `Relocate` and `CompleteMultipart` require a successful close before publishing new bytes. A provider may signal verification failure on close even after EOF. The original read or preparation error takes precedence when both steps fail. A failed part close stops assembly and releases the completion claim for retry when the repository is available. The caller of `OpenDownload` still closes the returned body.

## Download HTTP integration

The optional httpmedia.Handler registers no routes automatically:
```go
mux.Handle("/media/download", httpmedia.Handler(httpmedia.Options{
    Service: svc, Actor: resolveAuthenticatedActor, Signer: signer,
}))
```
GET/HEAD query: owner_type, owner_id, slot, either asset or attachment, optional variation. Signed link route uses grant instead. Private/no-store, CSP and nosniff are set. Local seekable downloads support Range and ETag, and allow explicitly opted-in inline images only. Other formats remain downloads; streaming providers do not advertise range support. Public-only delivery is separately configured. See [HTTP API and middleware](http-api.md). Apply host middleware, TLS, log redaction and request limits.

For streaming GET, the handler reads up to 32 KiB before sending success headers. HEAD and satisfied validators do not read this prefix. An early read failure returns 503. On a later error the handler leaves the declared length intact and stops writing. Clients should discard incomplete transfers. Set `httpmedia.Options.OnStreamError` to record failures without logging the URL, raw error, key or grant. See the [local example](../examples/local-http/main.go).
