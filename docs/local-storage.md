# Local storage: production configuration and examples

Local storage is a first-class Store, not a development-only shortcut. You may pair it with the PostgreSQL repository for persistent production use. The memory repository remains process-local and loses media metadata on restart, so use it only in examples/tests.

A crash between exclusive creation and journal confirmation can leave a file for [operator review](operations.md#recovering-uncertain-writes). Avoid sweeping local files by age.

When a registered thumbnail disappears, `Generate` reports the missing object. Restore the exact file for that revision from a coordinated backup and retry the job. See [worker recovery](operations.md#recovery-after-an-expired-final-lease) for the readback and retry rules.

## Configure independent storage roots

```go
import (
    "github.com/nicolasvlachos/nvl-media/media"
    "github.com/nicolasvlachos/nvl-media/media/storage"
)

local, err := storage.OpenLocalDisks(map[string]storage.LocalDiskConfig{
    "public": {
        Directory: "/srv/nvl-media/public",
        Visibility: media.Public,
        AllowAnonymousRead: true, // explicitly allow public attachment delivery
    },
    "private": {
        Directory: "/srv/nvl-media/private",
        Visibility: media.Private,
    },
    "staging": {
        Directory: "/srv/nvl-media/staging",
        Visibility: media.Private,
    },
})
if err != nil { return err }
defer local.Close() // at application shutdown, not per request
```

OpenLocalDisks creates directory roots (0700 for new directories), opens os.Root handles, canonicalizes symlinks, and rejects overlapping roots including nested directories. Individual files are created with 0600 and exclusive create. Missing objects normalize to media.ErrNotFound. Short or oversized writes fail and remove the incomplete file. Storage checks are non-mutating readiness probes, not a substitute for write/read/delete monitoring or disk-capacity monitoring.

Do not expose these directories through a generic static file server. Public delivery should resolve published media associations using the service. This keeps unpublished uploads, arbitrary keys, migrated/retired files and private content outside the serving contract. If a deliberately managed external public-only CDN is needed, configure PublicBaseURL on that disk separately and accept its own caching/revocation semantics.

## Slots

```go
cfg := media.Config{
    Repo: repository, // postgres.New(db) with registered database/sql driver
    Auth: authorizer,  // application's canonical authorization
    Owners: ownerResolver,
    Scanner: actualScanner, // e.g. scanner.ClamAV configured for a live daemon
    Processor: processor.Image{},
    Disks: local.Disks,
    StagingDisk: "staging",
    Slots: map[string][]media.Slot{
        "user": {{
            Name: "documents", Disk: "private",
            Folder: "{model_type}/{model_id}/{slot}",
            Visibility: media.Private, MaxFiles: 20,
            MaxBytes: 25 << 20, MIMEs: []string{"application/pdf"},
        }},
        "website": {{
            Name: "logo", Disk: "public", Folder: "library/logos",
            Visibility: media.Public, Reusable: true, MaxFiles: 1,
            MaxBytes: 5 << 20, MIMEs: []string{"image/png", "image/jpeg"},
            Conversions: []media.Conversion{{
                Label: "thumb", Format: media.PNG, Quality: 85,
                MaxWidth: 256, MaxHeight: 256, Fit: media.FitInside,
            }},
            AutoConvert: true,
        }},
    },
}
if err := cfg.Validate(); err != nil { return err }
svc, err := media.New(cfg)
```

Config.Validate performs the same structural checks as New but no provider probe. It rejects missing and typed-nil dependencies, empty disk/slot registries, unknown disks, unsafe paths, conflicting visibility, duplicate MIME/conversion definitions, missing processors for configured conversions, and unsupported recipes when the processor provides ConversionValidator. Use a different processor (e.g. Magick) for output types that processor.Image does not support. Hosts should configure a private temporary directory and file/scanner timeouts. No disk is implicitly public.

An owner type "user" with a UUID and slot "documents" stores a generated immutable filename beneath user/<UUID>/documents/ inside the selected private root. Files are not named by user-supplied filename. See the attachment and revision APIs for replacement semantics.

## Application-mediated delivery

```go
mux.Handle("/media/private", httpmedia.Handler(httpmedia.Options{
    Service: svc, Actor: resolveAuthenticatedActor, Signer: signer,
}))
mux.Handle("/media/public", httpmedia.Handler(httpmedia.Options{
    Service: svc, PublicOnly: true, InlineImages: true,
}))
```

A public URL uses a registered owner, slot and exact attachment ID, not a raw path:

    /media/public?owner_type=website&owner_id=main&slot=logo&attachment=UUID&variation=thumb

PublicOnly never attempts private or signed delivery. It is an explicit anonymous route, not a fallback from failed authentication. The disk must be public-only and opt into AllowAnonymousRead. An active attachment is required; unattached/public-catalog assets are not exposed by this route. Owner admission still runs. For restricted tenant media leave this option disabled.

Private downloads require authentication or a scoped, expiring application grant. All responses are no-store by default. Local GET supports byte ranges (206/416). A 416 retains the no-store policy and unsatisfied length and removes the file name. HEAD ignores ranges and returns full length on success. Seekable and streaming handlers share [ETag preconditions](http-api.md#download-conditions). Streaming stores omit range support. InlineImages is off by default. Enabling it permits recognized image MIME types only. PDFs and other content remain attachments. Production scanners and acceptors must validate actual content.

## Runnable demonstration

```sh
go run ./examples/local-http
```

It creates isolated local roots, mounts a real loopback HTTP server, uploads a synthetic PNG as a browser-style multipart form through the management API, and reads an eight-byte range through the public attachment route. It removes the temporary files on exit and uses a randomly generated demo-only bearer credential. Do not copy its fixture scanner to an untrusted production server.

For durable local deployments, mount persistent volumes, coordinate object and database backups, monitor storage and temp capacity, and run job/reconciliation workers. A local disk is not automatically shared across processes on different machines: use an appropriately configured shared persistent filesystem or S3/R2.
