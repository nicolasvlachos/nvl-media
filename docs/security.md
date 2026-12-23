# Security and deployment boundaries

## Library and editor authorization

The global catalog and tenant library are independent. For a tenant role, deny `CatalogAction`. Supply trusted tenant origins and implement `LibraryAction` separately. Authorize the origin and the intended destination when reusing an asset. An attachment URL still invokes normal delivery checks. A conversion's status requires placement and canonical-asset view access. Enabling the [client profile](client-api.md) does not mount a user interface. An editor host must authorize the manager page and assets, authenticate the underlying requests, and enforce mutation protections.

## Host policies

The service is fail-closed with required authorization, owner admission and scanner dependencies. Its trust boundary is the application and object store configuration. It does not authenticate users or discover tenant ownership itself.

| Action | Host should enforce |
|---|---|
| upload, multipart | actor can manage this owner and slot; quota and rate limits |
| attach, reuse, detach | owner write permission and asset reuse policy, including tenant boundary |
| view, catalog, usages | asset visibility, explicit global catalog permission, and separate access to reverse usage |
| library | tenant membership, browsing rights and library downloads for each allowed origin owner |
| download, sign | owner-specific read rights, correct attachment, permissible link delegation |
| metadata, replace, relocate, delete | asset management and business rules |
| publish | explicit declassification authority for copying or relocating private assets into public slots |
| convert, purge, worker, reconcile | trusted worker or explicit admin capability. Pruning uses reconcile once per call, plus delete for each unused asset or purge for each asset with old versions |

Use deny by default for unknown actions. Check ownership from canonical persisted data, not caller fields. The signed bearer grant validates scope and revision on use; it does not reauthenticate the issuing actor. Anyone with a valid grant can use it until expiry, scope change or shared-secret rotation. Provider links are independently valid until expiry; public objects and cached CDN URLs cannot be recalled by this package. Avoid exposing a private bucket by public ACL, custom domain, bypass rules or upstream proxy. Do not publicly serve mixed-visibility disks.
Use `SearchLibrary` for tenant-specific results. Its repository predicates run before pagination. A page cursor is a position and never extends the scope. A `Library` download bypasses placements at the origin, so it requires `LibraryAction` in addition to `DownloadAction`.

Validate actual file content. MIME sniffing is not full format validation, and a scanner is not an assurance of harmless content. Use a live scanner, restrict accepted types, avoid active content and archive formats, sanitize presentation data on rendering, and apply file and request limits before accepting uploads. ClamAV requires live daemon configuration; production use should fail closed and monitor scanner health. The ImageMagick adapter processes untrusted bytes in a bounded child with restricted input coders and resource arguments. Deploy a tested deny-by-default coder/delegate policy, non-root sandbox, no network and limited filesystem; do not rely solely on CLI limits.

A reserved storage key does not establish ownership. Require a successful exclusive write and durable confirmation for cleanup, including after a lost provider or database reply. Restrict access to recorded digests and [review uncertain writes](operations.md#recovering-uncertain-writes) in a maintenance session. Keep managed keys immutable and never reassign removed keys.

Keys and journal records are privileged infrastructure data, not response DTOs. Never serialize raw Asset/UploadSession records indiscriminately to clients. Use Summary/SessionInfo/JobInfo or explicit response fields; authorization still applies. Never log grants, provider signatures, secrets or document bytes. TLS, key rotation, backups, tenant-aware authorization, storage policies and metrics belong to the host.

PostgreSQL schema privileges and database credentials must prevent unauthorized direct mutation. Call DetachOwner while the owner is still resolvable. With the Laravel PostgreSQL factory, pass the active owner transaction context to enlist the detach before deleting the owner. Other hosts need their own coordination unless their repository implements OwnerTransactions. For queued uploads the worker needs WorkerAction and owner-scoped MultipartAction. The original uploader must still pass admission, multipart, upload and placement checks at processing time. Resolve those permissions from trusted persisted identity even when no HTTP request is present. Clock skew, concurrent link revocation and object deletion can race open streams. No claim is made of zero-window revocation or independent security audit.

## Downloads from user URLs

A server that opens addresses chosen by users can be tricked into reading its own network. Imports are therefore off until `Config.Fetcher` is set, and need `ImportAction` in addition to `UploadAction`. `media.AllowSignedIn` and `media.AllowOwners` grant both to every user they accept.

`fetch.New` checks the resolved address of every connection, so redirects and changing DNS answers cannot reach an internal host. It blocks loopback, private, link-local, cloud metadata and reserved ranges in IPv4 and IPv6. It uses HTTPS on port 443, follows up to three redirects, ignores proxy settings and sends no cookies or referrer. Errors never contain the URL. `Options.AllowAddress` replaces these address rules, so use it only for a host you control. Add outbound firewall rules as a second barrier, and a rate limit on any route that accepts URLs.

## Video and PDF tools

FFmpeg and `pdftoppm` read untrusted files with native code. Run them only in workers, in a container without cloud credentials or network access where possible, and keep them updated. The adapters use an absolute program path and pass no application environment variables. They fix the input format, disable network protocols, and limit time, picture size and input size. They also cap single memory allocations and the number of streams, because a tiny video can declare a huge index. These limits do not replace a sandbox. Set a memory limit on the worker process or container.

## HTTP and local storage

Management routes require a verified actor and explicit mutation guard (read-only by default). For cookie sessions use host CSRF protection. This library supplies no login server, CORS policy or rate limiter. Unsafe queries/duplicate parameters are rejected, upload/JSON bodies are bounded, errors are sanitized, and transport DTOs omit object keys. A policy can inspect the canonical Target.Attachment in download/view/detach/sign actions. Actor must not be constructed from unchecked headers or JSON.

Anonymous delivery is separately opted into at the disk and route level and requires an exact active public attachment. Never configure a private or tenant-restricted disk with anonymous delivery. For local storage keep all roots out of the web root and inaccessible to untrusted OS users; OpenLocalDisks rejects overlapping canonical directories. Public-only application delivery does not expose staging files. Avoid serving raw filesystem directories, including public roots, because that bypasses the repository's publication and revocation boundary.

Copy/Relocate require PublishAction when moving private data to a public slot in addition to the existing download/relocate and destination-upload permission. Public-to-private relocation cannot retract an already downloaded or cached copy. Use explicit authorization and retention rules. This does not prevent an authorized human from manually downloading and re-uploading bytes they already possess.

Copy checks source size and SHA-256 for current and pinned originals. A variation uses the digest from the confirmed live journal row. For a migrated row with no digest, supply a trusted `ExpectedSHA256` to detect same-length changes during Copy. Existing variation reuse without a recorded digest can verify length only. Keep immutable storage and coordinated recovery procedures for all variations.

WorkerAction grants global job inspection via ReadJob. RetryJob also requires the operation's permission, either ConvertAction on the eligible source, PurgeAction on the canonical asset or MultipartAction on the reserved session's owner and slot. The default management API exposes neither operator method. The job summary excludes lease tokens. Multipart part writes recheck session and upload permissions. Completion replay requires the current origin, slot and view permission. A worker recording an already finished result must still have multipart permission.

Replaying a pin requires current owner admission and authorization against the canonical asset and existing placement. The frozen revision determines slot compatibility. Run Doctor only as a worker. Its optional codec probes invoke the trusted processor on synthetic data and report a format name and status without disclosing executable paths or raw errors.

Browser multipart forms use a complete bounded MIME-envelope parse before publication, one exclusive private spool file, and the same domain scanner/authorization and journal machinery as raw uploads. Never pre-parse the body in auth or CSRF middleware; use a host-verified CSRF header. Explicit scanner rejection is forbidden; unavailable/unverified scanner is an infrastructure failure. Configure request deadlines, per-actor concurrent upload quotas, and dedicated HTTP/core temp storage. A process crash can leave uncommitted temp files, so run an age-based temp janitor whose retention exceeds your maximum request duration. Never delete live object-store keys as temp cleanup.
