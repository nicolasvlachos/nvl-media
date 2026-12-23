ALTER TABLE nvl_media_objects ADD COLUMN IF NOT EXISTS write_confirmed boolean NOT NULL DEFAULT false;
ALTER TABLE nvl_media_objects ADD COLUMN IF NOT EXISTS expected_sha256 text NOT NULL DEFAULT '';
UPDATE nvl_media_objects SET write_confirmed = true WHERE state = 'live' AND NOT write_confirmed;

CREATE INDEX IF NOT EXISTS nvl_media_pending_conversions
    ON nvl_media_jobs ((payload->>'AssetID'), (payload->>'Revision'), (payload->>'Label'))
    WHERE state IN ('pending','running') AND payload->>'Kind' = 'generate';
