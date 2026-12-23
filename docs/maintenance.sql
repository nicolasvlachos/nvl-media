-- Run with a read-only role and the application's trusted search_path.
-- The SQL clock has microsecond resolution. Compare against a zero remainder.
BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY;
SET LOCAL statement_timeout = '10s';

SELECT count(*) FILTER (WHERE state = 'pending') AS queued,
       count(*) FILTER (WHERE state = 'pending' AND (run_at,run_at_ns) <= (now(),0)) AS ready,
       now() - min(run_at) FILTER (WHERE state = 'pending' AND (run_at,run_at_ns) <= (now(),0)) AS oldest_ready_age,
       count(*) FILTER (WHERE state = 'running' AND (lease_until,lease_until_ns) <= (now(),0)) AS expired_leases,
       count(*) FILTER (WHERE state = 'pending' AND (payload->>'Attempts')::int > 0) AS retrying,
       count(*) FILTER (WHERE state = 'failed') AS failed
FROM nvl_media_jobs;

SELECT count(*) FILTER (WHERE state = 'protected') AS protected,
       count(*) FILTER (WHERE NOT write_confirmed) AS unconfirmed,
       count(*) FILTER (WHERE state = 'staging' AND NOT write_confirmed
                        AND (not_before,not_before_ns) <= (now(),0)) AS overdue_unconfirmed,
       count(*) FILTER (WHERE state IN ('staging','garbage') AND write_confirmed
                        AND (not_before,not_before_ns) <= (now(),0)) AS cleanup_due,
       count(*) FILTER (WHERE state = 'removed' AND write_confirmed
                        AND (not_before,not_before_ns) <= (now(),0)) AS rechecks_due
FROM nvl_media_objects;

SELECT payload->>'State' AS upload_state, count(*) AS sessions,
       count(*) FILTER (WHERE (expires_at,expires_at_ns) <= (now(),0)
                        AND (payload->>'State' = 'receiving' OR
                             (payload->>'State' = 'completing' AND
                              (lease_until,lease_until_ns) <= (now(),0)))) AS prune_due
FROM nvl_media_upload_sessions GROUP BY 1 ORDER BY 1;

SELECT count(*) FILTER (WHERE granted) AS holders,
       count(*) FILTER (WHERE NOT granted) AS waiters,
       max(clock_timestamp() - waitstart) FILTER (WHERE NOT granted) AS longest_wait
FROM pg_locks
WHERE locktype = 'advisory' AND classid = 1558467212 AND objid = 1 AND objsubid = 2
  AND database = (SELECT oid FROM pg_database WHERE datname = current_database());

COMMIT;
