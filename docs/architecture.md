# Architecture and invariants

The core package depends on ports, not infrastructure. Service coordinates repository transactions, authorization, owner admission, validation, storage, conversion and scanning. Dependency assembly belongs to the host. The Laravel bridge registers the same concrete service.

Paths are relative to `media/`.

| Area | Source |
|---|---|
| Domain and policy contracts | `model.go`, `interfaces.go`, `config.go`, `presentation.go`, `policies.go` |
| Ingestion and publication | `upload.go`, `journal.go`, `multipart.go`, `upload_queue.go`, `import.go` |
| Relationships | `attachments.go`, `owner.go`, `service.go` |
| Library/version lifecycle | `library.go`, `assets.go`, `maintenance.go` |
| Generation and worker | `conversions.go`, `jobs.go`, `rebuild.go`, `responsive.go` |
| Delivery | `delivery.go`, `links.go`, `httpmedia/` |
| Infrastructure | `database/`, `storage/`, `scanner/`, `processor/`, `fetch/`, and `adapters/` in the repository root |

## Relationships and paths

Owner identity is a host-registered stable alias and safe ID; do not use Go type names or arbitrary table names. Slot definitions determine disk, prefix, folder, allowed MIME, size, maximum usages, reuse and conversion recipe. Model folders support {model_type}/{model_id}/{slot}; keys include generated IDs and immutable source/variation identities, never a request-supplied path. Filenames are presentation data. Public/private states are distinct from reuse and provider transport.

Asset IDs, attachment IDs, upload IDs, job IDs and revision numbers are distinct types. Public reuse creates an attachment, not a second upload. Private attachments are restricted to their origin owner/slot. Explicit dedup checks digest and candidate eligibility/authorization; this is opportunistic reuse, not global content-addressing or a uniqueness promise. A dedup hit returns the existing asset/presentation, not an update to its metadata.

Replacement compares the expected revision and publishes a new immutable blob. Dynamic placements follow the current source and metadata. A pin combines the immutable revision with a per-attachment snapshot of filename, presentation and update time. Two invoices can therefore pin the same bytes with different approved titles. Attachment metadata and ordering remain independently editable. Pin promotion is one-way for an existing placement ID.

ListSlot and ListSlotMedia read ordered attachments and batch current assets in one repository snapshot. Rich reads also batch historical sources and variations for the effective revision of each placement. Every placement is checked against its canonical asset. A denial fails the entire read. 

Generate accepts the current source or a historical source with at least one active pin. It checks conversion permission on the current and historical records, uses the recipe stored with the source, then rechecks the pin and source identity at publication. Missing variations never fall back to newer bytes. Source history remains until asset purge or permitted unused relocation.

## Transaction and object lifecycle

The service finishes store reads before staging a derived, copied or relocated object. It verifies source size and digest and checks each reader's close result. Multipart assembly closes each verified part before moving on. An unsuccessful read or close prevents publication, so a retry never has to guess whether a close error occurred after commit.

1. Validate actor/owner/slot, prepare and hash bounded temporary bytes, scan and validate.
2. Persist a staging record with a generated exclusive key **before** the provider write.
3. Put must create, never overwrite. Only a successful exclusive write permits a separate transaction to record write confirmation and the expected SHA-256. Verify the persisted bytes with a bounded read outside the transaction.
4. Atomically publish the asset/revision/attachment/variation and promote the object record to live. Queue required jobs in the same repository transaction.
5. On rejection or ambiguous failure, leave the journal for recovery; do not blindly delete a possibly published object.
6. Reconcile only confirmed expired stages, garbage and due removal records. A failed PUT, lost reply or lost confirmation leaves an unconfirmed key. Even a failed transition to protected cannot make it eligible for deletion. Retry with fresh input and a new stage. See [uncertain writes](operations.md#recovering-uncertain-writes).

This is an object/database saga, not a distributed ACID transaction. Do not write to managed prefixes outside this service. A stage TTL must exceed maximum provider write duration. Maintain synchronized clocks and bounded operations, and monitor reconciliation. PostgreSQL mutation callbacks use a transaction-scoped advisory lock across instances: simple correct serialization, with a write-throughput tradeoff. Storage I/O happens outside repository mutation callbacks; likewise keep host policy callbacks bounded, non-recursive and free of cross-lock dependencies. Standalone PostgreSQL reads use repeatable read. Enlisted Laravel reads share the owner transaction and acquire the media lock to see their own writes. Never use memory in a horizontally scaled or durable system.

A deduplicated replacement that would keep an old pin verifies the exact historical object outside locks. The transaction then rechecks the original attachment, effective revision and source. Reuse queues only missing automatic conversions, using the same serialized transaction to check existing variations and pending or running jobs.

## HTTP browser forms

The transport accepts one file per multipart/form-data upload or source replacement. It bounds file and non-file envelope separately, rejects unknown and duplicate fields, streams the file to private temporary storage, verifies the complete MIME envelope, and passes the exact file length and optional SHA-256 to normal domain ingestion. No form parser publishes objects directly. This deliberately uses an additional temporary spool so a late invalid field cannot partially commit an asset. Form uploads are independent of the durable resumable chunk protocol.

## Worker and resumable sessions

Both repositories include work at its exact deadline. PostgreSQL stores the UTC timestamp truncated to microseconds and an integer remainder from 0 to 999 nanoseconds. It uses [row comparisons](https://www.postgresql.org/docs/17/functions-comparisons.html#ROW-WISE-COMPARISON) against a clock split the same way. Object cleanup deadlines use the same split. Confirmed cleanup candidates sort by exact deadline, object key and disk.

Each poll samples at most 32 entries in index order in the same snapshot. A ready running job or eligible upload near the front favors a limited ordered scan. Otherwise PostgreSQL selects running jobs by lease or active uploads by the readiness index and sorts the eligible set. Both paths apply exact timestamp and nanosecond predicates. Receiving uploads qualify at expiry. Completing uploads need both expiry and lease. The sample selects the access path only. It never limits eligibility.

Jobs merge with due pending rows before the final limit in run time and ID order. Uploads use expiry and ID order. [Partial indexes](https://www.postgresql.org/docs/17/indexes-partial.html) exclude terminal records. Long gaps after an eligible head can still cost reads. Many eligible rows after a leased prefix can require a large sort. Validate both distributions on your deployment.

Jobs are persistent rows with state, attempts, run time, lease and fencing token. A worker claims one due job and runs it outside the claim transaction; stale completion cannot change a newly claimed job. Failures retry with backoff and eventually terminate. A missing or deleted asset or a superseded revision with no remaining pin makes conversion work obsolete. Missing bytes for an eligible revision trigger retries. Operators can inspect and retry failed jobs with explicit authorization. Laravel's empty wake-up job drives the same durable queue; framework queue payloads do not set actor identity.

On reclaiming an exhausted lease the worker checks the durable outcome. A final conversion error with a matching committed result also schedules this check. Transient reads have their own persisted retry count. Verification cannot spend another generation attempt. Multipart publication uses the completed session and job identity. Purge requires confirmed removal of the full revision and variation history. A conversion requires a matching live result and digest. Its bounded read runs outside the transaction under a new fencing token without increasing the attempt count. See [recovery](operations.md#recovery-after-an-expired-final-lease).

An overlapping part upload that loses publication reads and verifies the committed winner after marking its own confirmed stage for cleanup. A failed readback leaves the winning record intact.

Multipart sessions have a trusted owner and actor, exact size/whole SHA-256, numbered chunk checksums, private staging and expiry. Completion verifies all parts and re-enters normal upload validation. A failed completion returns its claim to receiving when the repository is reachable and the same lease still owns it; a committed or superseding claim is never reset. The original lease-expiry recovery remains if cleanup fails. A completed replay normalizes placement defaults and resolves the original upload revision and current attachment, only while the result remains in its original owner/slot and passes current view authorization. Abort/prune and reconciliation are required maintenance. This is not the native S3 multipart UploadId API.

## Owner changes and publication

The optional OwnerTransactions port enlists placement changes and queued completion in a host transaction. Laravel uses the same primary pool and a nested savepoint per mutation. The PostgreSQL bridge requires READ COMMITTED so statements after lock acquisition see earlier commits from competing writers. The transaction holds the media advisory lock until the owner commits or rolls back. Keep the transaction short. Without this port the repository uses its own transaction.

QueueMultipartCompletion writes a reservation on a fully staged session and one complete_upload job in the same transaction. The job references only an upload ID for its work. The session holds the original actor, canonical owner and immutable placement request. The worker checks its own scope, then reuses normal multipart validation and publication under the original uploader's current permissions. Both the job lease and the multipart lease must still be valid at publication. If the publication committed but acknowledgement was lost, replay recognizes the finished session. See the [Laravel workflow](laravel-go.md#owner-transactions).

Before marking a queued completion exhausted, the worker checks the session under the job lock. This applies both after the last operation error eligible for retry and when reclaiming an expired last lease. A finished session must match the upload and job, carry a reserved placement and valid result IDs, and pass the worker's multipart authorization. Recovery changes the job status without scanning or writing again. Unfinished sessions still exhaust their attempt budget.

Claims inspect up to two due rows. If the first needs final status recovery and a permission denial, missing session or inconsistent linkage blocks it, another due row permits a 30-second deferral. The pending job retains its exhausted count, drops its lease token and records `recovery_deferred`. Its next claim can only recheck status. A lone blocked claim or an infrastructure failure returns the error and rolls back.

## Extending

New stores implement exclusive creation, streaming read and idempotent delete. Optional provider signing is a separate capability. The standard image processor begins every decode pass at the caller's current position, including the JPEG orientation pass. Non-seekable input is spooled from that position. New processors must produce real, correctly identified bounded image bytes. New repositories must preserve rollback and transaction serialization, deep-copy isolation and the constraints of the reference PostgreSQL schema. All adapter integrations go in nested modules. Never introduce a framework dependency into the root go.mod.

## Local and HTTP boundary

Local roots are independently opened and validated; local serving goes through published associations rather than direct filesystem paths. HTTP endpoints are explicit mounts of the same service, with actor middleware, mutation admission, DTO projections and bounded streaming. Public anonymous delivery is an opt-in route plus public-only disk flag. Laravel uses the same transport and can apply distinct native middleware to each route. See local-storage.md and http-api.md.
