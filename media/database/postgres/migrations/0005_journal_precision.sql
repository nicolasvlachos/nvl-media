-- Historical journal timestamps only retain microseconds. A zero remainder
-- preserves the last known deadline. New writes carry the exact remainder.
ALTER TABLE nvl_media_objects
    ADD COLUMN IF NOT EXISTS not_before_ns smallint NOT NULL DEFAULT 0
    CHECK (not_before_ns BETWEEN 0 AND 999);

CREATE INDEX IF NOT EXISTS nvl_media_confirmed_due
    ON nvl_media_objects (not_before,not_before_ns,object_key,disk)
    WHERE write_confirmed AND state IN ('staging','garbage','removed');

-- A cheap lower bound lets a poll skip a backlog of still-leased uploads.
-- The original expiry index remains responsible for result ordering.
CREATE INDEX IF NOT EXISTS nvl_media_active_ready
    ON nvl_media_upload_sessions ((CASE payload->>'State' WHEN 'receiving' THEN expires_at WHEN 'completing' THEN greatest(expires_at,lease_until) END))
    WHERE (CASE payload->>'State' WHEN 'receiving' THEN expires_at WHEN 'completing' THEN greatest(expires_at,lease_until) END) IS NOT NULL;
