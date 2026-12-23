# Changelog

This project follows [semantic versioning](https://semver.org).

## v1.0.0 · 2026-12-24

The first release. It replaces the withdrawn `nvl-media-go` module.

- Add owner and slot handles, tenant library search, and placement-scoped conversion progress.
- Page the tenant library with an opaque cursor, so renaming or deleting a file cannot skip results. Return each item with its origin, current variations and authenticated download links. Name the conversion states and library orders as Go types.
- Report the slot's actual size limit when an upload is too large, and match it in Go with `media.SizeError`. Require `expected_revision` for raw source replacements in the TypeScript client.
- Add `UnusedAssets`, `PruneUnused` and `PruneRevisions` to find and remove unattached files, private ones included, and old source versions that nothing pins. Laravel Go adds the opt-in `nvl:media:prune` command. Detaching an asset's last use now sets its `UpdatedAt`, which starts the grace period.
- Accept video, audio, Office, OpenDocument, CSV and ZIP files as well as images, PDF and text. Accept iPhone photos (HEIC) and make thumbnails of them with ImageMagick, and of GIFs with either processor. Register further types with `Config.Types`. Macro-enabled Office files are rejected.
- Add ready-made policies: `AllowSignedIn`, `AllowOwners`, `AnyOwner` and `NoScanning`. Nothing is allowed by default. Doctor reports when scanning is off.
- Add responsive image sets with `Responsive`, `SrcSet` and an optional blurred `Placeholder`. Variations report their set, and the client API returns ready `srcsets`.
- Make thumbnails of videos and PDFs with `processor.Previews`, using FFmpeg and `pdftoppm` when the worker provides them. Doctor renders a sample of each configured type.
- Make all automatic thumbnails of an upload in one job, which reads the source once. A video frame, PDF page or large photo is prepared once for every size. A failed thumbnail no longer holds back or repeats the others. Processors can implement the optional `SourcePreparer`.
- Convert thumbnail colors to sRGB from the photo's own profile, so iPhone photos no longer look dull.
- Add `InlinePDFs` to open PDFs in the browser. The slot endpoint lists `conversion_mimes`. The manager shows video and PDF thumbnails, picks a suitable size and names file types in plain words.
- Add `RebuildConversions` and the Laravel Go command `nvl:media:rebuild` to apply changed recipes to existing files. Old thumbnails stay available until the new ones are ready, and their files are kept for `Config.ThumbnailGrace`. A rebuild skips files that would lose a thumbnail another slot needs.
- Add `Import` to store a file from a URL. The `fetch` package blocks internal addresses on every connection, including redirects. Imports need the `ImportAction` and have no HTTP route.
- Add `Slot.Fallbacks` with `SlotHandle.URL`, and `Config.OnEvent` for committed uploads, replacements, deletions and conversions.
- Add `Config.BeforeCommit` to store a row in the same transaction as an upload, replacement, deletion, attachment or detachment. An error undoes the change. Custom repositories need the optional `EventTransactions` only for this hook.
- Custom repositories need the optional `ConversionReader` and `ConversionWriter` only for rebuilds, and must keep `Variation.Placeholder`.
- Add 21 management HTTP operations and four optional reads, negotiated validation fields, an independent OpenAPI profile and a generated TypeScript client.
- Ship an authenticated gallery starter for Laravel Go, an optional embedded manager, a browser journey and a task-oriented cookbook.
- Let expired requests leave a Laravel initialization wait. Stop cancelled management requests before reading the body.
- Enforce the 64 MiB conversion input budget on seekable sources. Reject malformed custom worker policies.
- Report `partial` and `failed` cleanup outcomes while preserving per-object counts and retry behavior.
- Reject incorrect crop dimensions and mismatched JPEG or PNG headers before writing variations. Stop conversion I/O promptly after cancellation.
- Require a nonempty regular `policy.xml` when `Magick.PolicyDir` is set. Treat a missing policy as a retryable worker error.
- Return UTC timestamps for asset summaries, historical pins, multipart expiry and operator job status. Offset-bearing PostgreSQL rows and older JSON snapshots retain their original instants and subsecond precision.
- Limit concurrent PostgreSQL writers per repository with `NewWithWriterLimit`.
