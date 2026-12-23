# Testing

Run everything from the repository root with Go 1.27 or newer. Tests use synthetic files only.

## Layout

| Folder | Contents |
|---|---|
| `test/service` | Public service operations, policies, events and repository failures |
| `test/uploads`, `test/library`, `test/placements` | Uploads and imports, the asset library, attachments and pins |
| `test/conversions`, `test/delivery`, `test/recovery` | Thumbnails, downloads and signed links, interrupted work |
| `test/httpapi` | The management HTTP API end to end |
| `internal/testkit` | Fixtures shared by the folders above |
| `test/integration/postgres` | The PostgreSQL repository, migrations and crash recovery |
| `test/integration/laravel` | A complete Laravel Go application, driven over HTTP |
| `test/integration/r2` | Live Cloudflare R2 checks, run only on request |

The integration folders are separate modules that are never released, so applications do not download them.

Packages such as `media/processor`, `media/httpmedia` and the adapters keep their own tests beside the code.

## Everyday checks

```sh
go test ./...
make check
```

`make check` validates formatting, vet, race tests, module tidiness and the generated contracts in every module, and runs both examples. `make coverage-check` enforces a 70% floor. `make fuzz` runs six short fuzz targets. Set `FUZZTIME=30m` for a longer run.

## PostgreSQL and Laravel Go

Use a dedicated PostgreSQL server, never a shared or production one. The tests create and drop randomly named schemas. The included Compose file starts one on loopback.

```sh
docker compose -f test/compose.yaml up -d --wait postgres
export NVL_TEST_POSTGRES_DSN='postgres://media:local_test_only@127.0.0.1:55432/media_test?sslmode=disable'
make integration
```

`make laravel-host` runs a complete Laravel Go application. It also needs Python 3.9+, `psql`, `redis-server`, `redis-cli` and ImageMagick 7. See [application tests](laravel-go.md#application-tests) for its setup. Run database suites one at a time per server, because the Laravel lock test observes a database-wide lock. Without the DSN, `go test` skips database tests.

## Release tests

Run these targets from the repository root with Go 1.27+, Python 3.9+ and Docker. Use a disposable database. Do not run these suites concurrently against the same database. PostgreSQL advisory locks are shared across schemas.

- `make live` requires at least 44 RustFS cases and 24 clamd cases. The script starts digest-pinned images on random loopback ports, generates temporary storage credentials, and stops its containers on exit. The scanner loads a single harmless marker signature. On arm64 Docker must support the linux/amd64 clamd image.
- `make release-test` runs all four modules sequentially under the race detector. It includes the live adapters, PostgreSQL interruption cases and real codec tests. Install FFprobe on PATH. The release includes 256 named native worker and lifecycle cases. A skipped case, duplicate result, failure, missing native identity or missing minimum group count fails the run. To repeat the native suite with a trusted local scanner, set `NVL_TEST_CLAMD` to its TCP address and run `make native`. Set `NVL_GO_RESULTS` to a new CSV path for case evidence.
- Run `make laravel-host` and [`make herd`](laravel-go.md#application-tests) separately for application-level verification. Each path checks all 21 management operations. Use a different `NVL_HOST_RESULTS` file for each run.
- Run `go test -run '^$' -bench . -benchmem -benchtime=3x ./test/service` to measure the local upload and PNG crop paths independently of the test count.

```sh
export NVL_TEST_POSTGRES_DSN='postgres://user:password@localhost:5432/media_test?sslmode=disable'
export NVL_TEST_MAGICK=/absolute/path/to/magick
NVL_GO_RESULTS=/tmp/media-go-cases.csv make release-test
```

Run as a non-root user with `initdb` and `pg_ctl` on PATH. The interruption suite creates a second temporary cluster with only a private Unix socket. It stops that cluster immediately during confirmation, during publication and after commit. It never stops the server named by the DSN. To run just these cases, use `cd test/integration/postgres` and `NVL_ENABLE_TEMP_CLUSTER=1 go test -count=1 -race -run '^TestDatabaseCrash$' .`. The contention fixture exercises repeated uploads, competing replacements and workers in its own schema.

### Failure and load drills

Run `make stress` on an isolated instance. It includes 100 abrupt child worker exits during conversion, after an exclusive write and on either side of the publication commit. It also checks one million historical jobs and one million journal records, 63,000 serialized writes, 100,000 seeded placement steps, and a 128-way burst for each built-in processor. Allow sufficient process slots, disk space and memory. The provider retry tests simulate throttling, outages and lost replies in process.

Run `make soak` separately. It starts 100 clients against a loopback HTTP server, with randomized reads and metadata mutations, a fixed in-memory repository and private local files. It reports heap, goroutines and file descriptors during the run, then checks retained resources and both pinned and current bytes. The default is two hours. Use `NVL_SOAK=4h make soak` for a longer run. The descriptor measurement uses `/dev/fd` where available.

## Cloudflare R2 tests

These are separate opt-in tests. They incur live requests, store synthetic files temporarily and require a public development bucket and a distinct private test bucket. Use disposable storage with permission to list each test prefix and read, create and delete its objects. The harness does not create buckets or change access policies.

Point `NVL_TEST_R2_ENV` to an absolute path outside the checkout. The file uses literal `MEDIA_R2_` settings with the suffixes `ACCOUNT_ID`, `ENDPOINT`, `URL`, `REGION`, `USE_PATH_STYLE_ENDPOINT`, `BUCKET_NAME`, `PRIVATE_BUCKET_NAME`, `ACCESS_KEY_ID` and `SECRET_ACCESS_KEY`. Use the account HTTPS S3 endpoint, the public bucket's HTTPS pub-*.r2.dev URL, region `auto` and path style `false`. Each bucket name must contain `test` and match the corresponding explicit selection below. Keep keys out of arguments and logs.

```sh
export NVL_TEST_R2_ENV=/absolute/path/to/test-storage.env
export NVL_TEST_R2_PUBLIC_BUCKET=example-test-public
export NVL_TEST_R2_PRIVATE_BUCKET=example-test-private
NVL_R2_RESULTS=/tmp/media-r2.csv make r2
# With the proxy, CA and database from the Herd guide still active
NVL_HOST_RESULTS=/tmp/media-herd-r2.csv make herd-r2
```

`make r2` runs 163 named checks per bucket (326 total), including HeadBucket readiness, conditional creation, escaping, path style, expiry, partial reads, close and reopen, exact provider ranges and purge. The anonymous S3 check expects R2's XML authentication error. The public development URL is tested separately. [Herd over HTTPS](laravel-go.md#herd-over-https) covers all 1,345 host checks with real R2 streams, Redis and ClamAV.

Each run lists only fresh random prefixes under `nvl-media-tests/`, records successful exclusive writes and verifies the prefixes are empty afterward. Cleanup requires a matching local receipt. If verification fails, retry with the same configuration and `python3 -B internal/scripts/r2.py cleanup --ledger /path/printed/by/the/runner`. Inspect any unconfirmed object separately. Never clear a shared bucket to retry a test.

## Restore drill

Run `make restore-drill` as a non-root user with the PostgreSQL server and client tools on PATH. It uses a private temporary cluster, restores a dump and a copy of the stored files to new locations, and checks files, downloads, pending jobs and Doctor. Repeat the [restore procedure](maintenance.md#retention-and-restore) with your real backups before deployment.

Set `NVL_PREVIOUS_CHECKOUT` to the absolute path of an earlier checkout (v1.0.0 or later) to also switch between the two versions on one database. `NVL_TEST_PREVIOUS_HOST` does the same for `make laravel-host`, using a host binary built from that checkout.
