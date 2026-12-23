# Operations

How to deploy, monitor and recover the library. For metrics, pruning and thumbnail rebuilds see [maintenance](maintenance.md). To run the test suites see [testing](testing.md).

## Database migrations

PostgreSQL needs the package's seven migrations. Choose one owner for them:

- **Laravel Go**: enable package migrations and run the framework's migrator.
- **Standalone**: call `postgres.Repository.Migrate(ctx)` once per deployment.

Both use the same [ordered plan](../media/database/postgres/migration.go). Do not run the SQL files by hand, because the plan also checks the object journal and index definitions. A conflicting column or index stops the transaction and is never dropped. Inspect the named object, correct it and run the migration again.

Stop writers and workers first, back up the database and the stored files together, then run `nvl:media:doctor` or `Service.Doctor` before resuming. Released migrations never change. New versions only add steps.

## Operational checklist

1. Configure separate public, private and staging stores and exclusive prefixes. Validate least-privilege storage credentials. Do not run external lifecycle deletion against managed live keys.
2. Apply the [database migrations](#database-migrations).
3. Install scanner/processor runtime, test allowed and rejected content, actual output format and storage credential boundaries. Keep private temp disk space, TTL and timeouts bounded. Browser forms intentionally use an HTTP spool plus normal domain spool; account for up to two temporary copies of each file, constrain concurrent uploads and arrange crash-leftover cleanup in dedicated temp directories.
4. Run a continuous worker loop or Laravel schedule, and run Reconcile and PruneMultipart periodically. Set worker context cancellation and limits. Inspect jobs with ReadJob (WorkerAction). After repairing an underlying failure, RetryJob resets failed jobs with authorization for the job operation. Superseded sources without active pins finish with code obsolete. Missing current or still-pinned bytes are retried and eventually reach attempts_exhausted. Laravel drains report succeeded, obsolete, retrying and failed outcomes and exit unsuccessfully for terminal failures. Inspect queue depth, expired leases, garbage backlog and persistent protected keys. Doctor checks configuration, repository, optional storage readiness and supported processor codecs. Test end-to-end provider operations and scanner behavior separately.
5. Back up PostgreSQL and objects with a coordinated snapshot/restore procedure and test it; do not rely on provider versioning to implement deletion. Follow the [retention and restore policy](maintenance.md#retention-and-restore).
6. Test provider conditional creation (including collisions), exact stored bytes and idempotent deletion. Test public access, private denial and provider expiry with actual AWS/R2 credentials in a dedicated non-production bucket. Never commit credentials or test documents.

## Worker checks

Run these in the actual worker environment. Set the same TempDir, runtime policy and filesystem limits that the application uses. The image check uses a fresh subdirectory of TMPDIR. Set `NVL_MAGICK_POLICY` if the processor uses a custom policy directory.

```sh
NVL_TEST_MAGICK=/absolute/path/to/magick make worker-check
```

This checks JPEG, PNG, WebP and AVIF through real encode/decode round trips. If a delegate is absent, repair the worker image or keep that format disabled. Run `make codecs` with the same executable for the complete matrix.

Use a trusted private daemon. Obtain an approved minimum daily signature database revision from the updater or deployment inventory. The scanner check submits a single synthetic byte and requests [clamd VERSION](https://docs.clamav.net/manual/Usage/ClamdProtocol.html). It fails when the database revision is missing, malformed, below the configured floor or the daemon is unavailable. Monitor updater freshness and scanner policy separately.

```sh
export NVL_CLAM_NETWORK=unix
export NVL_CLAM_ADDRESS=/path/to/clamd.sock
export NVL_MIN_CLAM_DB="${APPROVED_DAILY_REVISION:?set the approved database revision}"
make scanner-check
```

## Worker codecs

Use the worker's absolute ImageMagick 7 path with `make codecs`. This target requires JPEG, PNG, WebP and AVIF to encode and decode, even when your app uses only a subset. Without `NVL_TEST_MAGICK`, ordinary Go tests skip the full matrix and try the standalone WebP smoke test if `magick` is on PATH.

If the worker sets `processor.Magick.PolicyDir`, export `NVL_MAGICK_POLICY` with that directory's absolute path before running the preflight, codec, release and Laravel Go application tests. An explicit directory requires a nonempty regular `policy.xml` with a single well-formed `policymap` document. Missing and malformed policies stop conversion before input reads and queued jobs follow the normal retry budget. XML validation checks document structure. The codec tests exercise a real policy that denies AVIF while permitting PNG. Confirm the effective rules on the deployed ImageMagick installation.

Gate worker startup on [Doctor](api.md#worker-readiness) or `nvl:media:doctor` in the actual deployment environment. For Magick, Doctor exercises each distinct input and output format in slots with conversion recipes. GIF and HEIC are checked with a small built-in sample, because recipes cannot produce them. It uses a small PNG fixture and decodes each result back through PNG. Allow PNG in the worker policy and use the worker's executable, temporary directory, limits and libraries. Check any other formats needed by historical jobs separately.

Color conversion needs an ImageMagick build with Little CMS, listed as `lcms` by `magick -version`, and a policy that permits PNG. Without them, thumbnails still work but wide-gamut photos look dull. Doctor does not check this.

If `processor.avif` or `processor.image/heic` fails, verify the HEIC module, libheif and its linked libraries and AV1 codecs. HEIC also needs an HEVC decoder. Keep the format disabled on that worker until the probe passes. A format listing alone cannot confirm a successful conversion. Protect the command with worker authorization and run it outside owner transactions.

### Video and PDF tools

Install FFmpeg with H.264 and VP9 decoders, and Poppler's `pdftoppm`, only on workers that [make those thumbnails](cookbook.md#make-video-and-pdf-thumbnails). Set `NVL_TEST_FFMPEG` and `NVL_TEST_PDFTOPPM` to the worker's absolute paths to test them. Ordinary Go tests use the versions on PATH and skip when there are none.

## Recovering uncertain writes

The library records every storage key before writing to it and deletes only objects it can prove it wrote. A collision, a lost reply or a crash can leave a record that is not confirmed. List these after the staging deadline. The report groups rows without exposing keys.

```sql
SELECT state, count(*) AS records, min(created_at) AS oldest
FROM nvl_media_objects
WHERE NOT write_confirmed AND not_before <= now()
GROUP BY state;
```

A collision, lost response or crashed writer can leave a protected or unconfirmed stage. Prior garbage and removed rows also lack proof of ownership. These rows stay out of automatic deletion. An old garbage row can therefore block purge. Investigate storage request records, immutable versions and application references in a restricted maintenance session. Require independent proof of an exclusive write before allowing cleanup. Keep uncertain keys quarantined. Age, matching content or membership in a managed prefix alone do not prove ownership. If a collision was confirmed, preserve the other writer's key.

## Recovery after an expired final lease

After a final conversion error the worker checks the durable journal as it would on reclaiming an expired lease. A matching result sets `verification_pending` for a new worker lease. The next claim verifies bytes without generating again. A timeout, cancellation or temporary read failure sets `verification_deferred`. Three additional checks use delays of 1–2, 2–4 and 4–8 seconds with jitter. The job stays pending until due. Continued unavailability ends in `verification_unavailable`. Missing or inconsistent bytes fail verification. Check storage and use `RetryJob` after repairs. A manual retry resets both budgets.

- A worker with conversion permission can recover a published thumbnail. It checks the current or pinned revision, exact label and live journal record, then verifies length and SHA-256 under a new lease. It rechecks eligibility at completion. A missing digest on a migrated result cannot prove success. Inspect the output and restore or verify it before an authorized retry.
- A worker with purge permission checks the tombstone, revision and confirmed removal of every source and derivative. Incomplete evidence leaves a failure for inspection. Recovery never repeats the delete. A blocked status check can yield for 30 seconds when other work is due.
- Inspect terminal rows with `ReadJob`. Correct the provider, journal or permission issue before `RetryJob`.

For polling, order assets by `(updated_at, id)` and recheck the boundary timestamp. Several writes can share the same PostgreSQL microsecond. Use the revision for source changes and compare presentation data for same-revision edits.
