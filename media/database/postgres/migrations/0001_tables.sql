CREATE TABLE IF NOT EXISTS nvl_media_assets (
    id uuid PRIMARY KEY,
    disk text NOT NULL,
    object_key text NOT NULL,
    filename text NOT NULL,
    mime text NOT NULL,
    size_bytes bigint NOT NULL CHECK (size_bytes > 0),
    sha256 text NOT NULL CHECK (length(sha256) = 64),
    visibility text NOT NULL CHECK (visibility IN ('public', 'private')),
    reusable boolean NOT NULL CHECK (NOT reusable OR visibility = 'public'),
    origin_type text NOT NULL,
    origin_id text NOT NULL,
    origin_slot text NOT NULL,
    uploader_type text NOT NULL,
    uploader_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    presentation jsonb NOT NULL DEFAULT '{}',
    definitions jsonb NOT NULL DEFAULT '[]',
    deleted boolean NOT NULL DEFAULT false,
    UNIQUE (disk, object_key)
);
CREATE INDEX IF NOT EXISTS nvl_media_assets_digest_idx
    ON nvl_media_assets (disk, visibility, sha256) WHERE NOT deleted AND reusable;
CREATE INDEX IF NOT EXISTS nvl_media_public_catalog_idx
    ON nvl_media_assets (id) WHERE NOT deleted AND reusable AND visibility='public';

CREATE TABLE IF NOT EXISTS nvl_media_revisions (
    asset_id uuid NOT NULL REFERENCES nvl_media_assets(id),
    revision bigint NOT NULL CHECK (revision > 0),
    snapshot jsonb NOT NULL,
    PRIMARY KEY (asset_id, revision)
);
CREATE TABLE IF NOT EXISTS nvl_media_attachments (
    id uuid PRIMARY KEY,
    asset_id uuid NOT NULL REFERENCES nvl_media_assets(id),
    owner_type text NOT NULL,
    owner_id text NOT NULL,
    slot text NOT NULL,
    collection text NOT NULL,
    locale text NOT NULL DEFAULT '',
    position integer NOT NULL CHECK (position >= 0),
    pinned_revision bigint CHECK (pinned_revision > 0),
    metadata jsonb NOT NULL DEFAULT '{}',
    UNIQUE (asset_id, owner_type, owner_id, slot, collection, locale),
    FOREIGN KEY (asset_id, pinned_revision) REFERENCES nvl_media_revisions(asset_id, revision)
);
CREATE INDEX IF NOT EXISTS nvl_media_owner_slot_idx
    ON nvl_media_attachments (owner_type, owner_id, slot, position, id);
CREATE TABLE IF NOT EXISTS nvl_media_variations (
    asset_id uuid NOT NULL,
    label text NOT NULL,
    source_revision bigint NOT NULL CHECK (source_revision > 0),
    object_key text NOT NULL,
    mime text NOT NULL,
    size_bytes bigint NOT NULL CHECK (size_bytes > 0),
    width integer NOT NULL CHECK (width > 0),
    height integer NOT NULL CHECK (height > 0),
    PRIMARY KEY (asset_id, label, source_revision),
    FOREIGN KEY (asset_id, source_revision) REFERENCES nvl_media_revisions(asset_id, revision)
);
CREATE TABLE IF NOT EXISTS nvl_media_objects (
    disk text NOT NULL,
    object_key text NOT NULL,
    state text NOT NULL CHECK (state IN ('staging','live','garbage','removed','protected')),
    created_at timestamptz NOT NULL,
    not_before timestamptz NOT NULL,
    attempts integer NOT NULL CHECK (attempts >= 0),
    PRIMARY KEY (disk, object_key)
);
CREATE INDEX IF NOT EXISTS nvl_media_objects_due_idx
    ON nvl_media_objects(not_before) WHERE state IN ('staging','garbage','removed');
CREATE TABLE IF NOT EXISTS nvl_media_jobs (
    id uuid PRIMARY KEY,
    state text NOT NULL CHECK (state IN ('pending','running','succeeded','failed')),
    run_at timestamptz NOT NULL,
    lease_until timestamptz NOT NULL,
    payload jsonb NOT NULL
);
CREATE INDEX IF NOT EXISTS nvl_media_jobs_due_idx ON nvl_media_jobs(run_at, lease_until)
    WHERE state IN ('pending','running');
CREATE TABLE IF NOT EXISTS nvl_media_upload_sessions (
    id uuid PRIMARY KEY,
    expires_at timestamptz NOT NULL,
    payload jsonb NOT NULL
);
