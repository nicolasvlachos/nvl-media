-- Responsive sets keep a tiny preview with one of their variations. Existing
-- rows stay empty until their asset is rebuilt.
ALTER TABLE nvl_media_variations ADD COLUMN IF NOT EXISTS placeholder text NOT NULL DEFAULT '';
