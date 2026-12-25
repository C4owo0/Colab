from __future__ import annotations

import hashlib
import json
import math
import uuid
from contextlib import contextmanager
from datetime import datetime, timezone
from typing import Any, Iterator

try:
    import psycopg
    from psycopg.rows import dict_row
except ImportError:  # pragma: no cover - allows offline unit testing without psycopg
    psycopg = None  # type: ignore
    dict_row = None  # type: ignore


def make_job_key(collection: str, stage: str, item_key: str) -> str:
    """Deterministic idempotency key for resuming Colab runs safely."""
    norm_stage = stage.strip().lower()
    raw = f"{collection.strip().lower()}::{norm_stage}::{item_key.strip()}"
    digest = hashlib.sha256(raw.encode("utf-8")).hexdigest()[:24]
    return f"{norm_stage}:{digest}"


def format_halfvec(vec: list[float] | None) -> str | None:
    if not vec:
        return None
    return "[" + ",".join(f"{float(x):.6f}" for x in vec) + "]"


def sanitize_pg_text(val: str | None) -> str | None:
    if val is None:
        return None
    return val.replace("\x00", "")


def sanitize_pg_json(obj: Any) -> Any:
    """Recursively strips NUL bytes and replaces non-finite floats so PostgreSQL JSONB never rejects payloads."""
    if obj is None or isinstance(obj, bool):
        return obj
    if isinstance(obj, str):
        return obj.replace("\x00", "")
    if isinstance(obj, float):
        return obj if math.isfinite(obj) else None
    if isinstance(obj, int):
        return obj
    if isinstance(obj, dict):
        return {str(k).replace("\x00", ""): sanitize_pg_json(v) for k, v in obj.items()}
    if isinstance(obj, (list, tuple)):
        return [sanitize_pg_json(v) for v in obj]
    return str(obj).replace("\x00", "")


def safe_json_dumps(obj: Any) -> str:
    return json.dumps(sanitize_pg_json(obj), ensure_ascii=False, allow_nan=False)


class DatabaseClient:
    """Transactional Postgres + pgvector writer and idempotent job checkpoint store."""

    def __init__(self, database_url: str):
        if psycopg is None:
            raise RuntimeError("psycopg is not installed; run `pip install psycopg[binary]`")
        self.database_url = database_url
        self._conn = psycopg.connect(database_url, autocommit=False, row_factory=dict_row)

    def close(self) -> None:
        if self._conn and not self._conn.closed:
            self._conn.close()

    def _ensure_conn(self) -> None:
        if self._conn is None or self._conn.closed:
            self._conn = psycopg.connect(self.database_url, autocommit=False, row_factory=dict_row)
            return
        # Reconnect transparently if Heroku Postgres dropped an idle connection during long GPU work.
        try:
            with self._conn.cursor() as cur:
                cur.execute("SELECT 1")
            self._conn.commit()
        except Exception:
            try:
                self._conn.close()
            except Exception:
                pass
            self._conn = psycopg.connect(self.database_url, autocommit=False, row_factory=dict_row)

    @contextmanager
    def transaction(self) -> Iterator[Any]:
        self._ensure_conn()
        try:
            with self._conn.cursor() as cur:
                yield cur
            self._conn.commit()
        except Exception:
            self._conn.rollback()
            raise

    # ------------------------------------------------------------------
    # Idempotent Jobs & Checkpoints
    # ------------------------------------------------------------------

    def get_job(self, job_key: str) -> dict[str, Any] | None:
        self._ensure_conn()
        with self._conn.cursor() as cur:
            cur.execute("SELECT * FROM jobs WHERE job_key = %s", (job_key,))
            return cur.fetchone()

    def is_job_done(self, job_key: str) -> bool:
        job = self.get_job(job_key)
        return bool(job and job["status"] in ("done", "skipped"))

    def start_job(self, job_key: str, stage: str, collection_id: str | None = None, checkpoint: dict[str, Any] | None = None) -> dict[str, Any]:
        with self.transaction() as cur:
            cur.execute(
                """
                INSERT INTO jobs (job_key, collection_id, stage, status, checkpoint, attempts, started_at, updated_at)
                VALUES (%s, %s, %s, 'running', %s::jsonb, 1, NOW(), NOW())
                ON CONFLICT (job_key) DO UPDATE SET
                    status = 'running',
                    attempts = jobs.attempts + 1,
                    error_message = NULL,
                    checkpoint = CASE WHEN %s::jsonb <> '{}'::jsonb THEN jobs.checkpoint || %s::jsonb ELSE jobs.checkpoint END,
                    started_at = COALESCE(jobs.started_at, NOW()),
                    updated_at = NOW()
                RETURNING *
                """,
                (
                    job_key,
                    collection_id,
                    stage,
                    json.dumps(checkpoint or {}),
                    json.dumps(checkpoint or {}),
                    json.dumps(checkpoint or {}),
                ),
            )
            return cur.fetchone()

    def update_checkpoint(self, job_key: str, patch: dict[str, Any]) -> None:
        with self.transaction() as cur:
            cur.execute(
                """
                UPDATE jobs
                SET checkpoint = checkpoint || %s::jsonb, updated_at = NOW()
                WHERE job_key = %s
                """,
                (json.dumps(patch), job_key),
            )

    def complete_job(self, job_key: str, checkpoint: dict[str, Any] | None = None, status: str = "done") -> None:
        with self.transaction() as cur:
            cur.execute(
                """
                UPDATE jobs
                SET status = %s,
                    checkpoint = checkpoint || %s::jsonb,
                    error_message = NULL,
                    finished_at = NOW(),
                    updated_at = NOW()
                WHERE job_key = %s
                """,
                (status, json.dumps(checkpoint or {}), job_key),
            )

    def fail_job(self, job_key: str, error_message: str) -> None:
        with self.transaction() as cur:
            cur.execute(
                """
                UPDATE jobs
                SET status = 'failed',
                    error_message = %s,
                    updated_at = NOW()
                WHERE job_key = %s
                """,
                (error_message[:4000], job_key),
            )

    # ------------------------------------------------------------------
    # Collections, Sources, Archives
    # ------------------------------------------------------------------

    def upsert_collection(self, name: str, slug: str, notes: str = "", f95_thread_url: str = "") -> str:
        with self.transaction() as cur:
            # Avoid slug UNIQUE violation when two distinct collection names normalize to the same slug.
            cur.execute("SELECT name FROM collections WHERE slug = %s", (slug,))
            existing_slug = cur.fetchone()
            final_slug = slug
            if existing_slug and existing_slug["name"] != name:
                suffix = hashlib.sha256(name.encode("utf-8")).hexdigest()[:6]
                final_slug = f"{slug}-{suffix}"

            cur.execute(
                """
                INSERT INTO collections (name, slug, notes, f95_thread_url)
                VALUES (%s, %s, %s, %s)
                ON CONFLICT (name) DO UPDATE SET
                    notes = CASE WHEN EXCLUDED.notes <> '' THEN EXCLUDED.notes ELSE collections.notes END,
                    f95_thread_url = CASE WHEN EXCLUDED.f95_thread_url <> '' THEN EXCLUDED.f95_thread_url ELSE collections.f95_thread_url END,
                    updated_at = NOW()
                RETURNING id::text
                """,
                (sanitize_pg_text(name), final_slug, sanitize_pg_text(notes) or "", sanitize_pg_text(f95_thread_url) or ""),
            )
            return cur.fetchone()["id"]

    def upsert_source(
        self,
        collection_id: str,
        url: str,
        host: str,
        password_hint: str = "",
        status: str = "pending",
        expected_size: int | None = None,
        expected_sha256: str | None = None,
        error_message: str | None = None,
    ) -> str:
        with self.transaction() as cur:
            cur.execute(
                """
                INSERT INTO sources (collection_id, url, host, password_hint, status, expected_size, expected_sha256, error_message)
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s)
                ON CONFLICT (collection_id, url) DO UPDATE SET
                    host = EXCLUDED.host,
                    status = EXCLUDED.status,
                    expected_size = COALESCE(EXCLUDED.expected_size, sources.expected_size),
                    expected_sha256 = COALESCE(EXCLUDED.expected_sha256, sources.expected_sha256),
                    error_message = EXCLUDED.error_message,
                    updated_at = NOW()
                RETURNING id::text
                """,
                (collection_id, url, host, password_hint, status, expected_size, expected_sha256, error_message),
            )
            return cur.fetchone()["id"]

    def insert_archive(
        self,
        collection_id: str,
        source_id: str | None,
        filename: str,
        part_index: int,
        part_total: int,
        drive_file_id: str,
        drive_folder_path: str,
        size_bytes: int,
        sha256: str,
        archive_format: str,
        is_solid: bool,
        original_mtime: datetime | None,
        entries: list[dict[str, Any]],
    ) -> str:
        with self.transaction() as cur:
            cur.execute(
                """
                INSERT INTO archives (
                    source_id, collection_id, filename, part_index, part_total,
                    drive_file_id, drive_folder_path, size_bytes, sha256,
                    archive_format, is_solid, original_mtime, entries_json
                )
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s::jsonb)
                RETURNING id::text
                """,
                (
                    source_id,
                    collection_id,
                    filename,
                    part_index,
                    part_total,
                    drive_file_id,
                    drive_folder_path,
                    size_bytes,
                    sha256,
                    archive_format,
                    is_solid,
                    original_mtime,
                    safe_json_dumps(entries),
                ),
            )
            return cur.fetchone()["id"]

    # ------------------------------------------------------------------
    # Transactional Per-File Media + Scenes + Tags Write (Stage 9)
    # ------------------------------------------------------------------

    def write_media_bundle(
        self,
        media_record: dict[str, Any],
        media_tags: list[dict[str, Any]],
        scenes: list[dict[str, Any]],
    ) -> str:
        """Atomically writes one media row, its tags, its scenes, and all scene_tags in a single DB transaction."""
        media_id = media_record.get("id") or str(uuid.uuid4())
        with self.transaction() as cur:
            cur.execute(
                """
                INSERT INTO media (
                    id, collection_id, archive_id, kind,
                    drive_file_id, drive_path, path_in_archive, original_name,
                    mime_type, size_bytes, sha256,
                    archive_mtime, archive_mtime_raw, archive_mtime_tz_known, meta_creation_time,
                    exif, ffprobe, text_content,
                    width, height, duration_sec, fps, video_codec, audio_codec,
                    has_audio, bitrate, browser_playable, remuxed, remux_reason,
                    title, description, text_emb, img_emb,
                    r2_thumb_key, r2_preview_key, r2_sprite_key, r2_sprite_vtt_key,
                    ingested_at, updated_at
                )
                VALUES (
                    %s, %s, %s, %s,
                    %s, %s, %s, %s,
                    %s, %s, %s,
                    %s, %s, %s, %s,
                    %s::jsonb, %s::jsonb, %s,
                    %s, %s, %s, %s, %s, %s,
                    %s, %s, %s, %s, %s,
                    %s, %s, %s::halfvec(1024), %s::halfvec(1152),
                    %s, %s, %s, %s,
                    %s, NOW()
                )
                ON CONFLICT (id) DO UPDATE SET
                    drive_file_id = EXCLUDED.drive_file_id,
                    description = CASE WHEN EXCLUDED.description <> '' THEN EXCLUDED.description ELSE media.description END,
                    text_emb = COALESCE(EXCLUDED.text_emb, media.text_emb),
                    img_emb = COALESCE(EXCLUDED.img_emb, media.img_emb),
                    r2_thumb_key = CASE WHEN EXCLUDED.r2_thumb_key <> '' THEN EXCLUDED.r2_thumb_key ELSE media.r2_thumb_key END,
                    r2_preview_key = CASE WHEN EXCLUDED.r2_preview_key <> '' THEN EXCLUDED.r2_preview_key ELSE media.r2_preview_key END,
                    r2_sprite_key = CASE WHEN EXCLUDED.r2_sprite_key <> '' THEN EXCLUDED.r2_sprite_key ELSE media.r2_sprite_key END,
                    r2_sprite_vtt_key = CASE WHEN EXCLUDED.r2_sprite_vtt_key <> '' THEN EXCLUDED.r2_sprite_vtt_key ELSE media.r2_sprite_vtt_key END,
                    updated_at = NOW()
                """,
                (
                    media_id,
                    media_record["collection_id"],
                    media_record.get("archive_id"),
                    media_record["kind"],
                    media_record.get("drive_file_id", ""),
                    media_record["drive_path"],
                    media_record["path_in_archive"],
                    media_record["original_name"],
                    media_record.get("mime_type", "application/octet-stream"),
                    media_record.get("size_bytes", 0),
                    media_record.get("sha256", ""),
                    media_record.get("archive_mtime"),
                    sanitize_pg_text(media_record.get("archive_mtime_raw", "")) or "",
                    bool(media_record.get("archive_mtime_tz_known", False)),
                    media_record.get("meta_creation_time"),
                    safe_json_dumps(media_record.get("exif") or {}),
                    safe_json_dumps(media_record.get("ffprobe") or {}),
                    sanitize_pg_text(media_record.get("text_content")),
                    media_record.get("width"),
                    media_record.get("height"),
                    media_record.get("duration_sec"),
                    media_record.get("fps"),
                    media_record.get("video_codec", ""),
                    media_record.get("audio_codec", ""),
                    bool(media_record.get("has_audio", False)),
                    media_record.get("bitrate"),
                    bool(media_record.get("browser_playable", True)),
                    bool(media_record.get("remuxed", False)),
                    media_record.get("remux_reason", ""),
                    sanitize_pg_text(media_record.get("title", media_record["original_name"])) or "",
                    sanitize_pg_text(media_record.get("description", "")) or "",
                    format_halfvec(media_record.get("text_emb")),
                    format_halfvec(media_record.get("img_emb")),
                    media_record.get("r2_thumb_key", ""),
                    media_record.get("r2_preview_key", ""),
                    media_record.get("r2_sprite_key", ""),
                    media_record.get("r2_sprite_vtt_key", ""),
                    datetime.now(timezone.utc),
                ),
            )

            # Upsert tags & media_tags
            tag_id_cache: dict[str, int] = {}

            def ensure_tag(name: str, category: str) -> int:
                norm = (sanitize_pg_text(name) or "").strip().lower()
                if norm in tag_id_cache:
                    return tag_id_cache[norm]
                cur.execute(
                    """
                    INSERT INTO tags (name, category)
                    VALUES (%s, %s)
                    ON CONFLICT (name) DO UPDATE SET updated_at = NOW()
                    RETURNING id, alias_of
                    """,
                    (norm, category),
                )
                row = cur.fetchone()
                tid = int(row["id"])
                alias_of = row.get("alias_of")
                visited = {tid}
                while alias_of is not None:
                    nxt = int(alias_of)
                    if nxt in visited:
                        break
                    visited.add(nxt)
                    cur.execute("SELECT id, alias_of FROM tags WHERE id = %s", (nxt,))
                    arow = cur.fetchone()
                    if not arow:
                        break
                    tid = int(arow["id"])
                    alias_of = arow.get("alias_of")
                tag_id_cache[norm] = tid
                return tid

            for t in media_tags:
                name = str(t["name"]).strip().lower()
                if not name:
                    continue
                tid = ensure_tag(name, t.get("category", "general"))
                cur.execute(
                    """
                    INSERT INTO media_tags (media_id, tag_id, source, confidence, status)
                    VALUES (%s, %s, %s, %s, %s)
                    ON CONFLICT (media_id, tag_id) DO UPDATE SET
                        confidence = GREATEST(media_tags.confidence, EXCLUDED.confidence),
                        status = CASE
                            WHEN media_tags.status = 'rejected' THEN 'rejected'
                            WHEN media_tags.status = 'approved' OR EXCLUDED.status = 'approved' THEN 'approved'
                            ELSE media_tags.status
                        END,
                        updated_at = NOW()
                    """,
                    (media_id, tid, t.get("source", "wd_tagger"), float(t.get("confidence", 1.0)), t.get("status", "approved")),
                )

            # Upsert scenes & scene_tags
            for sc in scenes:
                cur.execute(
                    """
                    INSERT INTO scenes (
                        media_id, scene_index, start_sec, end_sec, caption,
                        r2_keyframe_key, text_emb, img_emb
                    )
                    VALUES (%s, %s, %s, %s, %s, %s, %s::halfvec(1024), %s::halfvec(1152))
                    ON CONFLICT (media_id, scene_index) DO UPDATE SET
                        start_sec = EXCLUDED.start_sec,
                        end_sec = EXCLUDED.end_sec,
                        caption = EXCLUDED.caption,
                        r2_keyframe_key = EXCLUDED.r2_keyframe_key,
                        text_emb = COALESCE(EXCLUDED.text_emb, scenes.text_emb),
                        img_emb = COALESCE(EXCLUDED.img_emb, scenes.img_emb),
                        updated_at = NOW()
                    RETURNING id::text
                    """,
                    (
                        media_id,
                        int(sc["scene_index"]),
                        float(sc["start_sec"]),
                        float(sc["end_sec"]),
                        sanitize_pg_text(sc.get("caption", "")) or "",
                        sc.get("r2_keyframe_key", ""),
                        format_halfvec(sc.get("text_emb")),
                        format_halfvec(sc.get("img_emb")),
                    ),
                )
                scene_id = cur.fetchone()["id"]
                for st in sc.get("tags") or []:
                    st_name = str(st["name"]).strip().lower()
                    if not st_name:
                        continue
                    tid = ensure_tag(st_name, st.get("category", "general"))
                    cur.execute(
                        """
                        INSERT INTO scene_tags (scene_id, tag_id, source, confidence, status)
                        VALUES (%s, %s, %s, %s, %s)
                        ON CONFLICT (scene_id, tag_id) DO UPDATE SET
                            confidence = GREATEST(scene_tags.confidence, EXCLUDED.confidence),
                            status = CASE
                                WHEN scene_tags.status = 'rejected' THEN 'rejected'
                                WHEN scene_tags.status = 'approved' OR EXCLUDED.status = 'approved' THEN 'approved'
                                ELSE scene_tags.status
                            END
                        """,
                        (scene_id, tid, st.get("source", "wd_tagger"), float(st.get("confidence", 1.0)), st.get("status", "approved")),
                    )

        return media_id
