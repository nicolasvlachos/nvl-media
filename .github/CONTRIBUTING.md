# Contributing

Issues and pull requests are welcome.

1. Start with a test that shows the bug or the new behavior. See [testing](../docs/testing.md) for the layout and how to run each suite.
2. Read [architecture](../docs/architecture.md) and [security](../docs/security.md) before changing uploads, permissions, storage or jobs.
3. Run `make check`. For database changes, also run `make integration` against a dedicated PostgreSQL server.
4. Run `make api` after changing a public service method or an HTTP route.
5. Describe any effect on migrations, permissions, concurrency or recovery in the pull request.

## Rules

- The core module uses only the Go standard library and supports Go 1.25. Adapters are separate modules and need Go 1.27.
- Never edit a released migration. Add a new one, with matching PostgreSQL and in-memory behavior.
- Never commit secrets, personal files or real documents.

## Invariants

These must stay true in every change.

- AssetID, AttachmentID, UploadID, JobID, Revision are distinct. Owner alias plus stable ID is polymorphic identity, not reflection.
- Reuse only explicitly reusable public assets and authorize each placement. Private stays in origin owner+slot. No untrusted actor, owner policy, storage key, disk, MIME or visibility.
- Admission and authorization are mandatory and fail closed. Every service path must preserve its action/scope checks. Never grant a broad public-worker role.
- Validate and scan actual bounded bytes before publication. Use generated paths, exclusive storage writes and the object journal. Never delete on an ambiguous transaction failure.
- Attach/detach are relational operations; deletion is explicit, guarded and tombstoned. Pins bind immutable revisions; absent variants do not fall back.
- Keep I/O out of transaction callbacks; no recursive service calls in repository callbacks. Serialize mutations and rollback on failure. Deep-copy mutable data.
- Preserve worker fencing, multipart completion idempotency, exact digest/size checks and private staging.
- Do not expose raw object keys, secrets or grants. Tests use synthetic content only.
- Keep local roots disjoint and never serve the managed filesystem as generic static files. Anonymous delivery requires explicit public-only disk and route opt-in. HTTP writes require a host mutation guard. Browser forms accept exactly one file, bounded envelope and explicit allowlisted fields; finish parsing before domain publication, clean private spools even on error, keep raw resumable parts separate. Private-to-public copy/relocate requires PublishAction.
- Keep docs/http-api.json and docs/openapi.json generated from the same route registry, DTOs scoped and snake_case, and enforce body limits before decoding.

Contributions are licensed under the [MIT license](../LICENSE).
