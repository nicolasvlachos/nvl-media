# S3 / Cloudflare R2 adapter

Implements the core Store and optional ProviderSigner using the official AWS SDK v2. Each configured disk gets a distinct client/bucket/prefix as appropriate. The host supplies credentials and constructs the client, region, endpoint and path-style options. For R2 use the account-specific S3 API endpoint, region "auto" and credentials scoped to the intended bucket; confirm compatibility with your SDK version and deployment.

```go
store, err := s3store.New(s3Client, bucket)
if err != nil { return err }
disk := media.Disk{
    Store: store, Prefix: "media", AllowPrivate: true,
    PhysicallyPrivate: true, // assert only after verifying bucket configuration
}
```

Provider signing is not enabled just by constructing a store. Opt in using AllowProviderLinks and MaximumTTL; provider URLs cannot be revoked by detaching an asset until expiry. Public storage can optionally use a separate HTTPS CDN base; never configure private storage with one.

`PutObject` sets `If-None-Match: *` for exclusive creation. The adapter preserves the SDK error for `errors.As` and exposes two outcomes through `errors.Is`.

| Provider response | Core error | Handling |
|---|---|---|
| 412 PreconditionFailed | `media.ErrObjectExists` | Treat as an existing object. Leave the key protected. |
| 409 ConditionalRequestConflict | `media.ErrWriteConflict` | Retry the operation with a fresh body and a new journaled key after backoff. |

When XML is absent or the error code is generic, the adapter also checks the HTTP status of the conditional PUT. The mapping above applies to bare 409 and 412 replies. An unacknowledged PUT remains unconfirmed even if a subsequent database update fails. Follow the [journal recovery guide](../../docs/operations.md#recovering-uncertain-writes).

The adapter never rewinds the supplied reader. The core protects both keys from reconciliation because ownership is uncertain. Durable conversion retries generate a new stage. A synchronous caller must supply fresh input when retrying. Investigate protected records before manual cleanup.

Verify exclusive creation, credential scoping, private bucket denial, read-back integrity, expiry and deletion on the real provider. The tests exercise a fake client and the real SDK with a controlled HTTP transport. Provider-native multipart, automatic CDN purge, bucket creation and IAM management are outside the adapter. See [operations](../../docs/operations.md).

Run go test -race ./... in this module.

Doctor calls `Store.Check` using HeadBucket on the configured bucket. SDK clients support it. Custom clients can implement the same optional method. Missing support, a nil response or a denied request fails readiness. This metadata probe neither lists keys nor demonstrates object permissions.

From the checkout root, use `make live` for disposable RustFS and ClamAV. The [opt-in Cloudflare suite](../../docs/testing.md#cloudflare-r2-tests) runs 326 direct R2 checks with `make r2` and the Laravel Go HTTPS application with `make herd-r2`. Ordinary module tests never select cloud buckets.
