# Monitoring and maintenance

## Contended PostgreSQL writers

The default repository behavior is unchanged. `postgres.NewWithWriterLimit(db, 1)` admits one standalone mutation at a time in this repository instance. Other callers wait without occupying a database connection. Their contexts can cancel the wait. The transaction-scoped PostgreSQL advisory lock still coordinates all instances. An enlisted owner transaction already holds a connection and bypasses this local queue. Never call back into the service recursively while holding the mutation lock.

For Laravel Go use `PostgreSQLWithWriterLimit(config, 1)` in place of `PostgreSQL(config)`. Zero in the bridge selects the original factory. Positive limits range from 1 to 1024. Benchmark your own mix before enabling it. This change can improve pool availability and tail latency under contention while reducing peak write throughput. Monitor repository entry time, total time and SQL pool wait counts together.

From `test/integration/postgres` with a disposable database, compare these identical workloads.

```sh
NVL_TEST_STRESS=1 go test -count=1 -race -v -run '^TestConcurrentWriters$' .
NVL_TEST_STRESS=1 NVL_TEST_WRITER_LIMIT=1 go test -count=1 -race -v -run '^TestConcurrentWriters$' .
```


## Collecting metrics

Set `Config.Observe` to a concurrency-safe callback. The default is disabled. See the [atomic counter in the example](../examples/basic/main.go). For a host exporter, send a copy to a bounded queue and count dropped events when it fills. Do no network I/O in the callback. Never reenter the service. Callbacks run synchronously, including when a host transaction is open. An exporter panic is isolated. These best-effort events cannot serve as a durable audit record.

Use only Operation and Outcome as labels. Record Duration in seconds, Entry as a separate duration and Bytes in a histogram. The library uses elapsed wall time independent of the configured domain clock. Repository timing includes callback execution. Nested events overlap, so adding their durations would count work twice.

| Operation | Meaning |
|---|---|
| upload, scan | Shared upload pipeline and scanner calls. Bytes records the resulting asset size or scanner input size. |
| conversion, conversion.cached | Generation and existing variation verification. Bytes records the returned size. |
| storage.put, storage.open, storage.delete | Provider calls, with requested size on put. Open ends when the reader is returned. Use the HTTP stream error callback to monitor later transfer failures. |
| repository.read, repository.update, repository.owner | Time until repository return. Entry measures time to the callback, including connection checkout and lock acquisition. Zero can mean no callback. A host transaction may still roll back later. |
| job | One worker poll. Idle, succeeded, failed, retry, obsolete and unfinished distinguish worker outcomes. A returned error takes precedence. |
| reconcile | One cleanup batch with Examined, Removed and Failed totals. The outcome is `partial` for mixed results and `failed` when every attempted removal failed. |

Errors map to cancelled, timeout, invalid, forbidden, missing, limit, conflict or error. Successful operations use ok unless they have a worker outcome. Reconcile returns item failures in the report. Alert on any positive Failed count even if the top-level error is nil. A repository or authorization error retains its own outcome. No user identity, key, URL, label from a recipe or error text is included.

## Operations

Run [maintenance.sql](maintenance.sql) using a read-only role with access to the migrated schema. These aggregate queries can scan tables. Start with a five-minute cadence, measure the load, and adapt it. The snapshot uses PostgreSQL time with a zero nanosecond remainder. The lock sample is instantaneous and covers all schemas sharing the media lock in this database.

Start with these operating rules and tune them to the host's queue and storage budgets.

- Drain jobs continuously. Watch oldest ready age, expiring leases, repeated failures and time to enter write transactions. Investigate sustained growth before adding workers. Database mutations serialize on the same transaction lock.
- Run bounded PruneMultipart and Reconcile batches every minute. Limit each pass and monitor backlog between passes. Investigate failed cleanups and overdue unconfirmed records individually. Never sweep a whole bucket.
- Run Doctor at deployment and periodically with a bounded context outside request paths. Verify actual conditional writes, downloads and deletion on dedicated test storage. Check scanner signature updates separately.
- Measure private spool space and concurrent worker memory. Reclaim abandoned spool directories only when their owning process and outstanding operations have ended. Keep per-worker private roots separate. Test the exact worker executable, policy and delegates before enabling traffic.

## Pruning unused files and old versions

Replacing or detaching a file does not delete it. Without pruning, two kinds of bytes accumulate:

- **Unused files** have no attachment. Private ones never appear in Catalog or SearchLibrary, so `UnusedAssets` is the way to find them.
- **Old versions** are originals and variations left by ReplaceSource. They stay stored after nothing serves them.

```go
cutoff := time.Now().Add(-30 * 24 * time.Hour)
filter := media.UnusedFilter{Before: cutoff}
for {
	report, err := svc.PruneUnused(ctx, worker, filter)
	if err != nil {
		return err
	}
	if filter.After = report.Next; report.Next == "" {
		break
	}
}
```

`PruneRevisions` pages the same way with a `RevisionFilter`. Preview with `UnusedAssets` or `RevisionFilter.DryRun`. Laravel Go offers the [`nvl:media:prune` command](laravel-go.md).

- The age of an unused file counts from its last change. Losing its last attachment counts as a change and sets `UpdatedAt`. Preview the first run.
- Reusable public assets are skipped unless `IncludeLibrary` is set. A library file is often unattached on purpose. If a client uploads first and attaches later, keep the cutoff longer than that gap.
- The age of an old version counts from its replacement. The current version and every pinned version are kept. For public disks, use a cutoff longer than any page or CDN cache that may still hold a direct URL to the old file.
- PruneUnused queues a purge job per asset. PruneRevisions marks objects for Reconcile. The bytes are gone after the worker and Reconcile have run without failures. Revision records, including old filenames, remain in the database.
- To erase one owner's files, detach the owner, then call both operations with `Owner` set and `Before: time.Now()`. `Owner` matches where a file was uploaded. Backups and provider versioning need their own process.

## Rebuilding thumbnails

A stored file keeps the recipes it was uploaded with. After changing a slot's `Conversions`, or upgrading a processor, queue the affected files:

```go
filter := media.RebuildFilter{OwnerType: "product", Slot: "gallery"}
for {
    report, err := svc.RebuildConversions(ctx, worker, filter)
    if err != nil { return err }
    if filter.After = report.Next; report.Next == "" { break }
}
```

Leave the owner type and slot empty for every slot. `DryRun` only counts. `Force` renders everything again, even when the recipes are unchanged. Laravel Go offers the same as [`nvl:media:rebuild`](laravel-go.md#jobs--commands).

- One job per file renders its changed recipes and, with `AutoConvert`, its missing ones. It also removes thumbnails of deleted recipes.
- Existing thumbnails stay available until all new ones for that file are ready. They then change together.
- If one recipe fails, the file keeps its old thumbnails and the job retries.
- Older versions kept by a pin keep their thumbnails.
- The actor needs `WorkerAction`, and `ConvertAction` for each file. The report counts denied files.
- `Conflicts` counts files left unchanged because they would lose a thumbnail. Either another slot that uses the file still lists a recipe its original slot no longer has, or this processor cannot read the file. Correct the configuration and run it again.
- Replaced thumbnail files stay in storage for `Config.ThumbnailGrace`, 24 hours by default, because pages and caches may still link to them. Set it longer than your CDN cache. Listings return the new links at once. This also applies if the file itself is purged in the meantime.
- Allow enough `Config.WorkLease` for all recipes of one file.

Deploy the new configuration to web processes and workers before queueing. A worker with the old recipes would render those instead.

## Retention and restore

The package retains relational history by default. It runs no age-based SQL deletion. Stored files are pruned only when the host [asks for it](#pruning-unused-files-and-old-versions). Schedule a monthly review of volume and legal holds. The data owner approves retention periods, access and disposition. Use a documented exception process for erasure or compliance requests.

| Records | Policy |
|---|---|
| Assets, historical revisions, pins, attachments and variations | Preserve immutable snapshots and referenced objects. Detach deliberately. Only the guarded deletion, pruning and purge workflows retire eligible bytes. |
| Pending, running and failed jobs | Keep for recovery. Investigate failure codes and authorize retries after repairing the cause. Retain terminal rows for operational history. |
| Multipart sessions | Prune expired eligible sessions through the service. Preserve finished and aborted records for replay and diagnosis. Avoid manual deletion of reservations or parts. |
| Object journal | Keep protected and unconfirmed records for manual ownership review. Never infer ownership from a key alone. Confirmed removed tombstones are eligible for another check after 24 hours. Keep them to fence late writes. |

Before changing retention or archiving records, document replay windows, dependencies, legal holds and rollback. Export an access-controlled snapshot and validate restoration in isolation before any separately reviewed pruning migration. A database export alone cannot restore stored bytes.

For a restore drill, pause new writes and workers, drain active I/O and capture a coordinated database and object snapshot. Restore to a new database and isolated matching stores with external traffic and scheduled cleanup disabled. Verify the migration ledger and Doctor, then compare live original and variation digests where recorded, pinned downloads, pending jobs and multipart replay against the snapshot. Resolve missing or ambiguous objects before resuming workers. Record recovery time and the oldest recoverable snapshot. Do not apply a backup lifecycle to live managed keys.
