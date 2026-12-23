-- RC6 kept full RFC3339Nano instants in the payload. Recover the timestamp
-- and the last three digits separately so the SQL cast cannot round up.
-- Only rows created before this migration have missing remainders.
ALTER TABLE nvl_media_jobs
    ADD COLUMN IF NOT EXISTS run_at_ns smallint CHECK (run_at_ns BETWEEN 0 AND 999),
    ADD COLUMN IF NOT EXISTS lease_until_ns smallint CHECK (lease_until_ns BETWEEN 0 AND 999);

UPDATE nvl_media_jobs SET
    run_at = regexp_replace(payload->>'RunAt', '([.][0-9]{6})[0-9]+', '\1')::timestamptz,
    run_at_ns = coalesce(rpad(substring(payload->>'RunAt' from '[.]([0-9]+)'), 9, '0')::integer % 1000, 0),
    lease_until = regexp_replace(payload->>'LeaseUntil', '([.][0-9]{6})[0-9]+', '\1')::timestamptz,
    lease_until_ns = coalesce(rpad(substring(payload->>'LeaseUntil' from '[.]([0-9]+)'), 9, '0')::integer % 1000, 0)
WHERE run_at_ns IS NULL OR lease_until_ns IS NULL;

ALTER TABLE nvl_media_jobs
    ALTER COLUMN run_at_ns SET NOT NULL,
    ALTER COLUMN lease_until_ns SET NOT NULL;

ALTER TABLE nvl_media_upload_sessions
    ADD COLUMN IF NOT EXISTS expires_at_ns smallint CHECK (expires_at_ns BETWEEN 0 AND 999),
    ADD COLUMN IF NOT EXISTS lease_until timestamptz,
    ADD COLUMN IF NOT EXISTS lease_until_ns smallint CHECK (lease_until_ns BETWEEN 0 AND 999);

UPDATE nvl_media_upload_sessions SET
    expires_at = regexp_replace(payload->>'ExpiresAt', '([.][0-9]{6})[0-9]+', '\1')::timestamptz,
    expires_at_ns = coalesce(rpad(substring(payload->>'ExpiresAt' from '[.]([0-9]+)'), 9, '0')::integer % 1000, 0),
    lease_until = regexp_replace(payload->>'LeaseUntil', '([.][0-9]{6})[0-9]+', '\1')::timestamptz,
    lease_until_ns = coalesce(rpad(substring(payload->>'LeaseUntil' from '[.]([0-9]+)'), 9, '0')::integer % 1000, 0)
WHERE expires_at_ns IS NULL OR lease_until_ns IS NULL;

ALTER TABLE nvl_media_upload_sessions
    ALTER COLUMN expires_at_ns SET NOT NULL,
    ALTER COLUMN lease_until SET NOT NULL,
    ALTER COLUMN lease_until_ns SET NOT NULL;

CREATE INDEX IF NOT EXISTS nvl_media_pending_run
    ON nvl_media_jobs (run_at, run_at_ns, id) WHERE state = 'pending';
CREATE INDEX IF NOT EXISTS nvl_media_running_lease
    ON nvl_media_jobs (lease_until, lease_until_ns) WHERE state = 'running';
CREATE INDEX IF NOT EXISTS nvl_media_active_expiry
    ON nvl_media_upload_sessions (expires_at, expires_at_ns, id)
    WHERE payload->>'State' IN ('receiving','completing');
