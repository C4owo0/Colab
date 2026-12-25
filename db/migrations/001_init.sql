-- Media Vault initial schema for PostgreSQL 16+ with pgvector >= 0.7.0 (halfvec)
-- Compatible with Heroku Postgres Essential-1 (10GB).

BEGIN;

CREATE EXTENSION IF NOT EXISTS pgcrypto;
CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- ============================================================================
-- 1. Collections, Sources, Archives
-- ============================================================================

CREATE TABLE IF NOT EXISTS collections (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name            TEXT NOT NULL UNIQUE,
    slug            TEXT NOT NULL UNIQUE,
    notes           TEXT NOT NULL DEFAULT '',
    f95_thread_url  TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS sources (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    collection_id   UUID NOT NULL REFERENCES collections(id) ON DELETE CASCADE,
    url             TEXT NOT NULL,
    host            TEXT NOT NULL DEFAULT 'unknown',
    password_hint   TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'pending'
                        CHECK (status IN ('pending', 'downloading', 'downloaded', 'extracting', 'done', 'failed')),
    expected_size   BIGINT,
    expected_sha256 TEXT,
    error_message   TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (collection_id, url)
);

CREATE TABLE IF NOT EXISTS archives (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    source_id         UUID REFERENCES sources(id) ON DELETE SET NULL,
    collection_id     UUID NOT NULL REFERENCES collections(id) ON DELETE CASCADE,
    filename          TEXT NOT NULL,
    part_index        INT NOT NULL DEFAULT 1,
    part_total        INT NOT NULL DEFAULT 1,
    drive_file_id     TEXT NOT NULL DEFAULT '',
    drive_folder_path TEXT NOT NULL DEFAULT '',
    size_bytes        BIGINT NOT NULL DEFAULT 0,
    sha256            TEXT NOT NULL DEFAULT '',
    archive_format    TEXT NOT NULL DEFAULT 'zip',
    is_solid          BOOLEAN NOT NULL DEFAULT FALSE,
    original_mtime    TIMESTAMPTZ,
    entries_json      JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_archives_collection ON archives(collection_id);
CREATE INDEX IF NOT EXISTS idx_archives_sha256 ON archives(sha256) WHERE sha256 <> '';

-- ============================================================================
-- 2. Media & Scenes (with preserved original dates + pgvector halfvec)
-- ============================================================================

CREATE TABLE IF NOT EXISTS media (
    id                     UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    collection_id          UUID NOT NULL REFERENCES collections(id) ON DELETE CASCADE,
    archive_id             UUID REFERENCES archives(id) ON DELETE SET NULL,
    kind                   TEXT NOT NULL CHECK (kind IN ('video', 'image', 'gif', 'other')),

    -- Storage location on Google Drive (private, original folder hierarchy preserved)
    drive_file_id          TEXT NOT NULL DEFAULT '',
    drive_path             TEXT NOT NULL,
    path_in_archive        TEXT NOT NULL,
    original_name          TEXT NOT NULL,
    mime_type              TEXT NOT NULL DEFAULT 'application/octet-stream',
    size_bytes             BIGINT NOT NULL DEFAULT 0,
    sha256                 TEXT NOT NULL DEFAULT '',

    -- Preserved original timestamps (DB is source of truth)
    archive_mtime          TIMESTAMPTZ,
    archive_mtime_raw      TEXT NOT NULL DEFAULT '',
    archive_mtime_tz_known BOOLEAN NOT NULL DEFAULT FALSE,
    meta_creation_time     TIMESTAMPTZ,
    effective_created_at   TIMESTAMPTZ GENERATED ALWAYS AS (COALESCE(meta_creation_time, archive_mtime)) STORED,

    -- Raw forensic metadata & small non-media text files
    exif                   JSONB NOT NULL DEFAULT '{}'::jsonb,
    ffprobe                JSONB NOT NULL DEFAULT '{}'::jsonb,
    text_content           TEXT,

    -- Technical attributes
    width                  INT,
    height                 INT,
    duration_sec           DOUBLE PRECISION,
    fps                    DOUBLE PRECISION,
    video_codec            TEXT NOT NULL DEFAULT '',
    audio_codec            TEXT NOT NULL DEFAULT '',
    has_audio              BOOLEAN NOT NULL DEFAULT FALSE,
    bitrate                BIGINT,
    browser_playable       BOOLEAN NOT NULL DEFAULT TRUE,
    remuxed                BOOLEAN NOT NULL DEFAULT FALSE,
    remux_reason           TEXT NOT NULL DEFAULT '',

    -- Display & AI text fields
    title                  TEXT NOT NULL DEFAULT '',
    description            TEXT NOT NULL DEFAULT '',
    search_tsv             TSVECTOR GENERATED ALWAYS AS (
        setweight(to_tsvector('simple', COALESCE(title, '')), 'A') ||
        setweight(to_tsvector('simple', COALESCE(original_name, '')), 'A') ||
        setweight(to_tsvector('simple', COALESCE(description, '')), 'B') ||
        setweight(to_tsvector('simple', COALESCE(path_in_archive, '')), 'C') ||
        setweight(to_tsvector('simple', COALESCE(text_content, '')), 'D')
    ) STORED,

    -- Embeddings: bge-m3 (1024) for multilingual EN/VI semantic search, SigLIP-so400m (1152) for visual similarity
    text_emb               halfvec(1024),
    img_emb                halfvec(1152),

    -- Cloudflare R2 preview keys (private bucket, presigned on read)
    r2_thumb_key           TEXT NOT NULL DEFAULT '',
    r2_preview_key         TEXT NOT NULL DEFAULT '',
    r2_sprite_key          TEXT NOT NULL DEFAULT '',
    r2_sprite_vtt_key      TEXT NOT NULL DEFAULT '',

    ingested_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_media_collection ON media(collection_id);
CREATE INDEX IF NOT EXISTS idx_media_kind ON media(kind);
CREATE INDEX IF NOT EXISTS idx_media_effective_created ON media(effective_created_at DESC NULLS LAST);
CREATE INDEX IF NOT EXISTS idx_media_ingested ON media(ingested_at DESC);
CREATE INDEX IF NOT EXISTS idx_media_height ON media(height) WHERE height IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_media_duration ON media(duration_sec) WHERE duration_sec IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_media_search_tsv ON media USING GIN(search_tsv);
CREATE INDEX IF NOT EXISTS idx_media_text_emb_hnsw ON media USING hnsw (text_emb halfvec_cosine_ops) WITH (m = 16, ef_construction = 64);
CREATE INDEX IF NOT EXISTS idx_media_img_emb_hnsw ON media USING hnsw (img_emb halfvec_cosine_ops) WITH (m = 16, ef_construction = 64);

CREATE TABLE IF NOT EXISTS scenes (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    media_id         UUID NOT NULL REFERENCES media(id) ON DELETE CASCADE,
    scene_index      INT NOT NULL,
    start_sec        DOUBLE PRECISION NOT NULL,
    end_sec          DOUBLE PRECISION NOT NULL,
    caption          TEXT NOT NULL DEFAULT '',
    search_tsv       TSVECTOR GENERATED ALWAYS AS (to_tsvector('simple', COALESCE(caption, ''))) STORED,
    r2_keyframe_key  TEXT NOT NULL DEFAULT '',
    text_emb         halfvec(1024),
    img_emb          halfvec(1152),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (media_id, scene_index),
    CHECK (end_sec >= start_sec)
);

CREATE INDEX IF NOT EXISTS idx_scenes_media ON scenes(media_id, scene_index);
CREATE INDEX IF NOT EXISTS idx_scenes_search_tsv ON scenes USING GIN(search_tsv);
CREATE INDEX IF NOT EXISTS idx_scenes_text_emb_hnsw ON scenes USING hnsw (text_emb halfvec_cosine_ops) WITH (m = 16, ef_construction = 64);
CREATE INDEX IF NOT EXISTS idx_scenes_img_emb_hnsw ON scenes USING hnsw (img_emb halfvec_cosine_ops) WITH (m = 16, ef_construction = 64);

-- ============================================================================
-- 3. Tags, Aliases, Pending Review, Scene Tags
-- ============================================================================

CREATE TABLE IF NOT EXISTS tags (
    id          BIGSERIAL PRIMARY KEY,
    name        TEXT NOT NULL UNIQUE,
    category    TEXT NOT NULL DEFAULT 'general'
                    CHECK (category IN ('general', 'character', 'copyright', 'artist', 'series', 'tech', 'meta')),
    alias_of    BIGINT REFERENCES tags(id) ON DELETE SET NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (alias_of IS NULL OR alias_of <> id)
);

CREATE INDEX IF NOT EXISTS idx_tags_category ON tags(category);
CREATE INDEX IF NOT EXISTS idx_tags_alias_of ON tags(alias_of) WHERE alias_of IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_tags_name_trgm ON tags USING GIN(name gin_trgm_ops);

CREATE TABLE IF NOT EXISTS media_tags (
    media_id    UUID NOT NULL REFERENCES media(id) ON DELETE CASCADE,
    tag_id      BIGINT NOT NULL REFERENCES tags(id) ON DELETE CASCADE,
    source      TEXT NOT NULL DEFAULT 'manual'
                    CHECK (source IN ('wd_tagger', 'filename', 'folder', 'collection', 'tech', 'manual')),
    confidence  REAL NOT NULL DEFAULT 1.0,
    status      TEXT NOT NULL DEFAULT 'approved'
                    CHECK (status IN ('approved', 'pending', 'rejected')),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (media_id, tag_id)
);

CREATE INDEX IF NOT EXISTS idx_media_tags_tag_status ON media_tags(tag_id, status);
CREATE INDEX IF NOT EXISTS idx_media_tags_media_status ON media_tags(media_id, status);
CREATE INDEX IF NOT EXISTS idx_media_tags_pending ON media_tags(status, created_at DESC) WHERE status = 'pending';

CREATE TABLE IF NOT EXISTS scene_tags (
    scene_id    UUID NOT NULL REFERENCES scenes(id) ON DELETE CASCADE,
    tag_id      BIGINT NOT NULL REFERENCES tags(id) ON DELETE CASCADE,
    source      TEXT NOT NULL DEFAULT 'wd_tagger'
                    CHECK (source IN ('wd_tagger', 'manual')),
    confidence  REAL NOT NULL DEFAULT 1.0,
    status      TEXT NOT NULL DEFAULT 'approved'
                    CHECK (status IN ('approved', 'pending', 'rejected')),
    PRIMARY KEY (scene_id, tag_id)
);

CREATE INDEX IF NOT EXISTS idx_scene_tags_tag ON scene_tags(tag_id, status);

-- ============================================================================
-- 4. User Features: Favorites, Ratings, Watch History, Playlists
-- ============================================================================

CREATE TABLE IF NOT EXISTS favorites (
    media_id    UUID PRIMARY KEY REFERENCES media(id) ON DELETE CASCADE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS ratings (
    media_id    UUID PRIMARY KEY REFERENCES media(id) ON DELETE CASCADE,
    score       SMALLINT NOT NULL CHECK (score BETWEEN 1 AND 5),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS watch_history (
    media_id        UUID PRIMARY KEY REFERENCES media(id) ON DELETE CASCADE,
    position_sec    DOUBLE PRECISION NOT NULL DEFAULT 0,
    duration_sec    DOUBLE PRECISION,
    completed       BOOLEAN NOT NULL DEFAULT FALSE,
    play_count      INT NOT NULL DEFAULT 1,
    last_watched_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_watch_history_recent ON watch_history(last_watched_at DESC);

CREATE TABLE IF NOT EXISTS playlists (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS playlist_items (
    playlist_id UUID NOT NULL REFERENCES playlists(id) ON DELETE CASCADE,
    media_id    UUID NOT NULL REFERENCES media(id) ON DELETE CASCADE,
    position    INT NOT NULL DEFAULT 0,
    added_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (playlist_id, media_id)
);

CREATE INDEX IF NOT EXISTS idx_playlist_items_order ON playlist_items(playlist_id, position);

-- ============================================================================
-- 5. Idempotent Pipeline Jobs & Checkpoints
-- ============================================================================

CREATE TABLE IF NOT EXISTS jobs (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    job_key       TEXT NOT NULL UNIQUE,
    collection_id UUID REFERENCES collections(id) ON DELETE SET NULL,
    stage         TEXT NOT NULL
                      CHECK (stage IN ('download', 'archive_upload', 'extract', 'ingest_file', 'preview', 'ai_analyze', 'collection')),
    status        TEXT NOT NULL DEFAULT 'pending'
                      CHECK (status IN ('pending', 'running', 'done', 'failed', 'skipped')),
    checkpoint    JSONB NOT NULL DEFAULT '{}'::jsonb,
    error_message TEXT,
    attempts      INT NOT NULL DEFAULT 0,
    started_at    TIMESTAMPTZ,
    finished_at   TIMESTAMPTZ,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_jobs_stage_status ON jobs(stage, status);
CREATE INDEX IF NOT EXISTS idx_jobs_collection ON jobs(collection_id);

-- ============================================================================
-- 6. LISTEN/NOTIFY Cache Sync Trigger for Go Backend
-- ============================================================================

CREATE OR REPLACE FUNCTION notify_media_vault_changed() RETURNS trigger AS $$
BEGIN
    PERFORM pg_notify('media_vault_changed', TG_TABLE_NAME || ':' || TG_OP);
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

DO $$
DECLARE
    tbl TEXT;
BEGIN
    FOREACH tbl IN ARRAY ARRAY[
        'collections', 'media', 'scenes', 'tags', 'media_tags', 'scene_tags',
        'favorites', 'ratings', 'watch_history', 'playlists', 'playlist_items'
    ]
    LOOP
        EXECUTE format('DROP TRIGGER IF EXISTS trg_notify_%I ON %I;', tbl, tbl);
        EXECUTE format(
            'CREATE TRIGGER trg_notify_%I AFTER INSERT OR UPDATE OR DELETE ON %I FOR EACH STATEMENT EXECUTE FUNCTION notify_media_vault_changed();',
            tbl, tbl
        );
    END LOOP;
END;
$$;

COMMIT;
