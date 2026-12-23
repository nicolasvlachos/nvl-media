ALTER TABLE nvl_media_attachments ADD COLUMN IF NOT EXISTS pin_snapshot jsonb;

-- Keep the presentation users could see immediately before the upgrade.
-- Historical edit-time values absent from v0.2 cannot be reconstructed.
UPDATE nvl_media_attachments AS u
SET pin_snapshot = CASE WHEN u.pinned_revision = a.revision THEN
    jsonb_build_object('filename', a.filename, 'presentation', a.presentation, 'updated_at', a.updated_at)
ELSE
    jsonb_build_object('filename', r.snapshot->'Filename', 'presentation', r.snapshot->'Presentation', 'updated_at', r.snapshot->'UpdatedAt')
END
FROM nvl_media_assets AS a JOIN nvl_media_revisions AS r ON r.asset_id = a.id
WHERE u.asset_id = a.id AND u.pinned_revision = r.revision AND u.pin_snapshot IS NULL;

CREATE INDEX IF NOT EXISTS nvl_media_active_pins_idx
    ON nvl_media_attachments(asset_id, pinned_revision) WHERE pinned_revision IS NOT NULL;
