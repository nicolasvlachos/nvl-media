# Laravel Go bridge

Module: github.com/nicolasvlachos/nvl-media/adapters/laravel. This integrates with the Go framework (go.laravel.com v0.4.0), not PHP Laravel. Its root dependency is the exact same vanilla Go core.

## Try the complete starter

The [gallery](../adapters/laravel/examples/starter/README.md) includes migrations, session login, PostgreSQL, storage, scanning, a CLI worker and an opt-in editor. Use `Configure(options).WithClientAPI(client)` for [four additional read operations](client-api.md). The editor and client APIs are independent registrations.

## Registration

In your app composition:
```go
import (
    "github.com/nicolasvlachos/nvl-media/media"
    laravelmedia "github.com/nicolasvlachos/nvl-media/adapters/laravel"
    laravel "go.laravel.com"
)

worker := media.Actor{Type: "system", ID: "media-worker"}
bridge := laravelmedia.Configure(laravelmedia.Options{
    Factory: laravelmedia.PostgreSQL(mediaConfig),
    Migrations: true,
    WorkerActor: &worker,
    ScheduleWorker: true,
    DownloadRoute: "/media/download",
    PublicDownloadRoute: "/media/public", // optional; public-only opted-in disks
    APIBase: "/media/api",              // optional; read-only without Mutation
    MaxUploadBytes: 32 << 20,
    MaxFormOverheadBytes: 128 << 10,
    FormTempDir: "/srv/nvl-media/form-tmp",
    Mutation: verifyMutation,          // host CSRF/bearer guard
    InlineImages: true,
    InlinePDFs: true,                  // optional; PDFs download by default
    Actor: laravelmedia.LaravelActor("user"),
})
appOptions := laravel.Options{Packages: []laravel.Package{bridge}}
```
mediaConfig has disks, slots, scanner, authorizer, owner resolver, processor. PostgreSQL supplies the repository from Laravel's primary pool. Either configure Service (already constructed) or Factory, not both. An application retains its first fully initialized service. Factory calls are serialized with a 30-second context timeout. HTTP requests waiting for another initialization can leave as soon as their context ends. A waiting caller cannot cancel the shared factory or change its retry schedule. The initiating call still waits for the bounded factory. Direct service and signer lookups retain compatibility with already-cancelled application scopes. A direct lookup begun with a live context can cancel its wait. A transient factory error fails the request. The next request after a delay of 1, 2, 4, 8, 16 and then 30 seconds can retry. There is no background retry. Wrap permanent configuration errors with `media.ErrInvalid`. These errors, nil results and invalid signer or API configuration require a fresh application. Factories must respect cancellation and clean up partial resources. Management initialization failures return HTTP 503 with JSON `{"error":"media_unavailable"}` and private, no-store caching. File routes keep their own error handling. Apply Laravel migrations before use; they require PostgreSQL and run inside the framework's own migration transaction. Do not call standalone Migrate for the same production schema.

Apply the [database migrations](operations.md#database-migrations) and run `nvl:media:doctor` before starting workers.

Set `Options.OnStreamError` to observe read and transfer failures on both authenticated and public streaming routes. Record counts without logging raw errors, request URLs or grants.

Use the [Laravel Go OpenAPI contract](laravel-openapi.json) for session-based hosts. A mutation can return HTTP 403 with `message` from CSRF middleware or `error` from the package guard. The [core contract](openapi.json) describes the package alone.

## Request limits

The media API route explicitly sets Laravel Go's `Body` and `Uploads` limits. `Body` covers the larger of the JSON and raw upload budgets, including raw replacement and resumable parts. `Uploads` covers file bytes plus the bounded form envelope. Each outer cap includes one extra byte so the media reader can detect overflow and return 413 even on chunked requests. The handler retains independent slot, JSON, part and form constraints.

For example, with `MaxUploadBytes: 4 << 20`, `MaxJSONBytes: 64 << 10` and default overhead, the handler accepts at most 4 MiB of file data and 128 KiB of form overhead. The route overrides framework defaults for this mount only. Configure the bridge explicitly for a stricter host policy. Check proxy caps separately, including the envelope allowance.

## Models and handlers

Go composition replaces PHP traits:
```go
type User struct { ID string }
func (u User) MediaOwner() media.OwnerRef {
    return media.OwnerRef{Type: "user", ID: u.ID}
}
```
Inside a request, svc, err := laravelmedia.Resolve(ctx). Authenticate and resolve a trusted actor (the built-in resolver requires Laravel's authenticated user context; configure auth middleware and policies in the host). Call UploadAndAttach, ListSlot, OpenDownload, etc. from handlers. Do not bind a raw media.Asset or Actor from JSON. The built-in API accepts raw and browser multipart form uploads and source replacement; custom form workflows and resource DTOs can remain app-specific. For signed delivery with a lazy Factory, set Options.Signing to &laravelmedia.SigningOptions{Secret: sharedSecret, MaximumTTL: 5*time.Minute}; Endpoint defaults to DownloadRoute. The secret comes from trusted application configuration (minimum 32 bytes). ResolveSigner(ctx) returns the bound signer. An explicit Service can alternatively use a matching prebuilt Options.Signer; never bind a signer from another service. An absent signer disables signed grants, not authorization.

DownloadMiddleware, PublicMiddleware and APIMiddleware take []web.Middleware and are applied to the corresponding Laravel native routes. Session middleware that loads identity can be used on DownloadRoute, but a middleware requiring an authenticated user would intentionally also block anonymous signed bearer links. Use the independent PublicDownloadRoute only for assets deliberately published for anonymous reads. GET and HEAD are both registered. APIBase mounts the same Go HTTP API; use a host-verified mutation guard and configure request limits. The same browser form contract, private spool limits and whole-envelope validation run inside native Laravel routes. Host middleware must not consume/parse the form before the handler; use a verified CSRF header for cookie sessions. See [API contract](http-api.md) and [local configuration](local-storage.md).

## Jobs / commands

With WorkerActor configured, register commands:
- nvl:media:doctor
- nvl:media:drain
- nvl:media:reconcile
- nvl:media:prune
- nvl:media:rebuild

Run `nvl:media:doctor` in the worker environment before enabling scheduled drains. The command exits unsuccessfully if any check fails. For ImageMagick, look for a passing line for each configured conversion format, including `processor.avif` when used. See [worker codecs](operations.md#worker-codecs). The scheduler does not run this startup gate automatically.

ScheduleWorker registers minute-based drain/reconcile tasks; run the host scheduler. Laravel's DrainJob{} can be dispatched as a wake-up event in the host's configured job system; the durable database queue remains authoritative and the payload contains no identity. Commands process bounded batches. Use the resolved Service.ReadJob and Service.RetryJob for trusted operator tooling; do not expose these global worker operations to ordinary users. The management API uses the same generated OpenAPI contract. The worker must be authorized for WorkerAction, ConvertAction, PurgeAction, MultipartAction and ReconcileAction as needed; don't grant a public user those abilities.

`nvl:media:prune` permanently deletes files past a retention period. Nothing is pruned until you set one with `Options.PruneUnusedAfter`, `Options.PruneRevisionsAfter` or the matching flags. When either option is set, ScheduleWorker also runs the command daily. The worker actor needs ReconcileAction, plus DeleteAction for unused files and PurgeAction for old versions. The command reports denied files and exits unsuccessfully. Start with a preview:

```sh
your-app nvl:media:prune --unused=720h --revisions=2160h --pretend
```

The command never deletes reusable library files. See [retention](maintenance.md#pruning-unused-files-and-old-versions) for the rules.

After changing a slot's thumbnail recipes, `nvl:media:rebuild` queues every file that no longer matches. Drains then render them. The worker needs ConvertAction. Add `--force` to render everything again. The command exits unsuccessfully if files were denied or in conflict. See [the rules](maintenance.md#rebuilding-thumbnails).

```sh
your-app nvl:media:rebuild --slot=product/gallery --pretend
```

The drain command reports `succeeded`, `obsolete`, `retrying` and `failed` separately. It processes up to 100 attempts per invocation. A terminal failure gives the command a nonzero exit after the batch. A scheduled retry alone leaves the command successful. The wake-up handler runs up to 50 attempts and also returns an error on terminal failure. Use the durable job table for monitoring across runs.

## Owner transactions

Use PostgreSQL **READ COMMITTED** for the outer transaction. The bridge checks the actual isolation level before each enlisted read or mutation. Other levels return `media.ErrConflict`. An advisory lock serializes writers, but it cannot update a snapshot that the owner took before another transaction committed. Retrying inside a savepoint keeps that old snapshot. Start a fresh owner transaction at the supported level.

Use `laravelmedia.PostgreSQL(mediaConfig)` and pass the **callback context** from `go.laravel.com/db.Transaction` to each service call. The owner and media rows must use the same primary pool. Apply the [migrations](operations.md#database-migrations) first. A supplied Service or custom factory needs its own implementation of `media.OwnerTransactions` to participate. Outside an owner transaction the media repository commits its own changes.

For an existing asset, issue the invoice and pin its logo in the same transaction. The example assumes an application function that persists the owner change using the given transaction context.

```go
err := db.Transaction(ctx, func(tx context.Context) error {
    if err := issueInvoice(tx, invoice); err != nil {
        return err
    }
    _, err := svc.Attach(tx, actor, media.AttachInput{
        Owner: invoice, Slot: "logo", AssetID: logoID, PinRevision: true,
    })
    return err
})
```

Attach, ReplaceSingle, Sync, ClearSlot, Reorder, Detach, DetachOwner and QueueMultipartCompletion participate. Reads see earlier changes in the same transaction. Each mutation uses a savepoint so a failed multi-row operation can be rolled back even if the caller handles its error. Call DetachOwner before deleting the owner row. Keep transactions short because the PostgreSQL advisory lock remains held until the outer transaction ends. The owner and authorization callbacks must use the supplied context for database lookups.

### Save something with a media change

Set [`BeforeCommit`](cookbook.md#save-something-with-the-change) to store a row with each upload, replacement, deletion or placement. Its context carries a Laravel transaction on media's own connection, so models and `db.Exec` join it. If your owner transaction rolls back, both changes are undone. A custom repository factory needs its own `media.EventTransactions`.

### New files

Direct publication such as UploadAndAttach conflicts with an active owner transaction. The object journal needs its own committed staging record before any object write. Run other independent media mutations, HTTP file uploads and workers outside owner transactions.

1. With an already admitted owner, use BeginMultipart and PutPart **before** starting the transaction. Configure a physically private StagingDisk. Supply the whole digest and each part digest. A small file can use one part with PartSize set to 65536. Choose a session TTL long enough for worker pickup and retries.
2. Enqueue completion and save the JobID alongside the owner change. In the example, `recordPendingDocument` is an application function using the same transaction. Discard provisional IDs if the transaction fails.

```go
err := db.Transaction(ctx, func(tx context.Context) error {
    jobID, err := svc.QueueMultipartCompletion(tx, actor, session.ID,
        media.Placement{PinRevision: true})
    if err != nil {
        return err
    }
    return recordPendingDocument(tx, owner, session.ID, jobID)
})
```

3. After commit, the worker can claim the durable job. It needs WorkerAction and MultipartAction for the session scope. The service rechecks the original uploader's current owner admission, multipart, upload and placement permissions, verifies the parts, scans the file and publishes the asset and attachment together. Use MultipartStatus to obtain the resulting asset and ListSlotMedia for the attachment. Treat the owner change as pending until publication succeeds.

Rollback removes the reservation and job. The private session remains available to retry or abort until expiry. An equivalent request returns the same job ID after commit. Default collection and empty metadata representations are interchangeable. An altered placement or an attempt to complete a pending reservation synchronously returns ErrConflict. Authorize workers using persisted policy, since the originating web request is gone. Allow for a later rejection if the owner, permissions, slot capacity or scan result changes. Repair a failed job with RetryJob while the session is valid. An expired or aborted session needs a new upload. Schedule pruning and reconciliation even when the worker queue is empty.

The native tests exercise Laravel Go registration, routes, scheduler registration, command results, migrations, savepoints, rollback, commit and replay on PostgreSQL. Verify the consuming application's policies and external services separately.

## Application tests

Use Go 1.27+, Python 3.9+, `psql`, `redis-server` and an isolated PostgreSQL URL without a search path. The test login must be able to create and drop a schema. Leave loopback port 18495 free. Run `make laravel-host` from the checkout root with `NVL_TEST_POSTGRES_DSN` set. The launcher creates a private Redis Unix socket, temporary disks and independent schemas. It cleans up the fixture when the run finishes. Set `NVL_HOST_RESULTS` to a new CSV path for per-check results.

Install ImageMagick 7 with JPEG, PNG, WebP and AVIF for the catalog. Set `NVL_TEST_MAGICK` to an absolute executable or put `magick` on PATH. Set `NVL_MAGICK_POLICY` to the worker's custom policy directory when applicable. Both the catalog worker and the independent image checks use it. The application targets fail if the required worker is unavailable. Prepare the test interpreter once from the checkout root. Keep `PYTHON` exported for the direct and HTTPS targets. On macOS, use a Python installation that trusts the local Herd certificate with the configured CA.

```sh
python3 -m venv "$HOME/.venvs/nvl-media-tests"
export PYTHON="$HOME/.venvs/nvl-media-tests/bin/python"
"$PYTHON" -m pip install -r internal/scripts/requirements-host.txt
export NVL_TEST_MAGICK=/absolute/path/to/magick
make worker-check
```

The migration checks exercise all seven steps, including failed backfill, retry, conflicting indexes, quoted identifiers and a prior five-entry ledger with a nullable remainder. The baseline checks 289 management responses against the Laravel Go schema, with 279 named checks and ten inline checks.

Every application target runs 1,345 checks. The first [831 named checks](../test/integration/laravel/checks.csv) cover the framework and HTTP contract. The host uses production framework settings, a fixture user provider, real login and logout, LaravelActor, session middleware, the mutation guard, a separate Redis worker and the package's PostgreSQL migrations. It verifies restart persistence and all 21 operations against the generated HTTP catalog. Each operation requires a successful response. Only synthetic files are used. The direct HTTP path uses a test scanner and a programmatic cookie jar. Use the HTTPS path to check the proxy, secure session and real scanner together.

The [424 catalog checks](../test/integration/laravel/catalog-checks.csv) use the [edition workflow](../test/integration/laravel/catalog.go) in a separate schema. The application adds its own business table, pins a public cover and reserves a private manuscript in one database transaction. The tests cover early and late rollback, a worker restart, concurrent part retries, competing revision changes, and all four downloaded image formats. The original 276 scenarios are joined by 144 file delivery cases and four queue recovery checks. A second disposable Redis instance restores a session snapshot taken before dispatch, so the notification is lost while the durable job remains. A command drain must complete those jobs. A separate duplicate notification must leave a single published result. Install both `redis-server` and `redis-cli`.

The catalog host runs in Asia/Kathmandu. Timestamp schema checks require UTC and an unchanged multipart retry must reproduce the original response. The runner checks each case name, operation and expected status, including both possible race winners. The manifest separates local and R2 status expectations. A private range crossing two parts returns the requested bytes with 206 locally and the complete verified stream with 200 on R2.

The [error matrix](../test/integration/laravel/response-cases.csv) adds 96 requests with matching schema assertions. It exercises a failing factory, disabled mutations, absent records, a hidden catalog and host policy responses. A quota or conflict on a read may require an explicit policy outcome. These tests establish how the host maps such errors to the wire. They do not imply every read has a request body. The runner compares observed responses with all 182 operation/status combinations in the generated Laravel contract.

The [90 editor checks](../test/integration/laravel/client-checks.csv) exercise all four additional reads with session authentication, including owner mismatches, server-selected tenant scope, query errors, pagination, pending and completed jobs, and actual original and variant downloads from placements and the library. They run against both local storage and R2. The 32 new operation/status pairs and the original 182 combinations are required independently.

## Herd over HTTPS

On macOS, ensure `nvl-media.test` is unused and Docker is running. Use a temporary proxy on a development machine. The Herd target starts a disposable loopback clamd with the harmless test signature. It checks the proxy header and verifies the host certificate against the local CA. Choose a Python interpreter that accepts your development certificate, or renew the certificate if your client rejects it. Keep certificate verification enabled.

```sh
(
  set -e
  export HERD_CA="$HOME/Library/Application Support/Herd/config/valet/CA/LaravelValetCASelfSigned.pem"
  herd proxy nvl-media http://127.0.0.1:18495 --secure
  trap 'herd unproxy nvl-media' EXIT
  sleep 3
  NVL_HOST_RESULTS=/tmp/media-herd.csv make herd
)
```

For real R2 storage, configure the [test buckets](testing.md#cloudflare-r2-tests) and run `make herd-r2` inside the same proxy lifetime with a fresh results path. The launcher adds the S3 module to a temporary build manifest. The test verifies full-body responses for streaming range requests and checks private staging and public cleanup against the live run prefix.

The consumer checks cookie flags and request outcomes using a Python HTTP client. Validate browser cookie enforcement and production certificate compatibility in the consuming deployment.
