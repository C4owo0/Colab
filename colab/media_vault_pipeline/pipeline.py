from __future__ import annotations

import argparse
import logging
import shutil
import tempfile
import uuid
from datetime import datetime, timezone
from pathlib import Path, PurePosixPath
from typing import Any

from .ai import (
    BgeM3Embedder,
    SceneCaptioner,
    SiglipEmbedder,
    WDEva02Tagger,
    aggregate_scene_captions,
    aggregate_scene_tags_to_media,
    detect_scenes_adaptive,
    extract_filename_and_folder_tags,
    extract_scene_frames,
    generate_tech_tags,
    pool_embeddings,
)
from .archives import (
    ExtractedItem,
    group_archive_files,
    iter_extract_group,
    resolve_password_candidates,
    summarize_archive_entries,
)
from .config import BatchInputSpec, CollectionJobSpec, PipelineConfig
from .db import DatabaseClient, make_job_key
from .downloaders import DownloadedFile, compute_sha256, detect_host, get_downloader
from .media import (
    BROWSER_NATIVE_AUDIO_CODECS,
    BROWSER_NATIVE_VIDEO_CODECS,
    MediaInspection,
    generate_gif_previews,
    generate_image_previews,
    generate_video_previews,
    inspect_file,
    remux_lossless_faststart,
)
from .storage import DriveUploader, R2Uploader, make_r2_key

logger = logging.getLogger(__name__)

LOCAL_DISK_HEADROOM_BYTES = 25 * (1024**3)


def _empty_cuda_cache() -> None:
    try:
        import torch

        if torch.cuda.is_available():
            torch.cuda.empty_cache()
    except Exception:
        pass


class MediaVaultPipeline:
    """
    End-to-end idempotent Colab ingestion pipeline implementing Stages 1-9 from plan.md:
      1. YAML input parsing
      2. Host-specific resumable downloading (Pixeldrain/Gofile/MEGA/Buzzheavier/Workupload/Catbox)
      3. Original archive preservation on Google Drive `/Archives/<Collection>/`
      4. Memory/disk-safe extraction (<=150GB local file-by-file / solid-block; >150GB `/_staging`)
      5. Forensic date preservation (`0x5455`/7z UTC/DOS flag + ffprobe/EXIF + Drive timestamps + lossless faststart remux)
      6. GPU AI analysis (PySceneDetect >=3s + WD EVA02 v3 + Qwen2.5-VL/JoyCaption + bge-m3 + SigLIP)
      7. Preview generation & private Cloudflare R2 upload
      8. Non-media file preservation on Drive `/Library/<Collection>/` + small text files in DB
      9. Per-file atomic Postgres transaction + job checkpoint + immediate temp cleanup
    """

    def __init__(self, cfg: PipelineConfig):
        self.cfg = cfg
        self.db = DatabaseClient(cfg.database_url)
        self.drive = DriveUploader(token_json=cfg.google_token_json, token_file=cfg.google_token_file)
        self.r2 = (
            R2Uploader(cfg.r2_endpoint, cfg.r2_bucket, cfg.r2_access_key_id, cfg.r2_secret_access_key)
            if (cfg.generate_previews and cfg.r2_enabled)
            else None
        )

        # Lazy-loaded GPU models (loaded once across entire Colab session!)
        self._tagger: WDEva02Tagger | None = None
        self._captioner: SceneCaptioner | None = None
        self._bge: BgeM3Embedder | None = None
        self._siglip: SiglipEmbedder | None = None

    def close(self) -> None:
        for attr in ("_tagger", "_captioner", "_bge", "_siglip"):
            model = getattr(self, attr, None)
            if model is not None:
                unload_fn = getattr(model, "unload", None)
                if callable(unload_fn):
                    try:
                        unload_fn()
                    except Exception:
                        pass
                setattr(self, attr, None)
        self.db.close()

    def _is_low_vram(self) -> bool:
        return self.cfg.is_low_vram()

    def _get_tagger(self) -> WDEva02Tagger:
        if self._tagger is None:
            self._tagger = WDEva02Tagger(
                model_repo=self.cfg.wd_model_repo,
                auto_threshold=self.cfg.wd_auto_threshold,
                pending_threshold=self.cfg.wd_pending_threshold,
                character_threshold=self.cfg.wd_character_threshold,
                low_vram=self._is_low_vram(),
            )
        return self._tagger

    def _get_captioner(self) -> SceneCaptioner:
        if self._captioner is None:
            self._captioner = SceneCaptioner(
                backend=self.cfg.caption_backend,
                qwen_model_id=self.cfg.qwen_model_id,
                joycaption_model_id=self.cfg.joycaption_model_id,
            )
        return self._captioner

    def _get_bge(self) -> BgeM3Embedder:
        if self._bge is None:
            self._bge = BgeM3Embedder(
                model_id=self.cfg.bge_model_id,
                device="cpu" if self._is_low_vram() else None,
            )
        return self._bge

    def _get_siglip(self) -> SiglipEmbedder:
        if self._siglip is None:
            self._siglip = SiglipEmbedder(
                model_id=self.cfg.siglip_model_id,
                device="cpu" if self._is_low_vram() else None,
            )
        return self._siglip

    def _check_drive_quota(self) -> dict[str, Any] | None:
        """Logs Google Drive storage quota (non-fatal warning when usage >= 85%)."""
        get_quota = getattr(self.drive, "get_storage_quota", None)
        if not callable(get_quota):
            return None
        try:
            q = get_quota()
            if not isinstance(q, dict):
                return None
            used_gb = float(q.get("usage_bytes") or 0) / (1024**3)
            limit_gb = float(q.get("limit_bytes") or 0) / (1024**3)
            pct = float(q.get("used_percent") or 0.0)
            if q.get("warning") or pct >= 85.0:
                logger.warning(
                    "Google Drive storage quota warning: %.1f%% used (%.1f GB / %.1f GB)",
                    pct,
                    used_gb,
                    limit_gb,
                )
            else:
                logger.info(
                    "Google Drive storage quota: %.1f%% used (%.1f GB / %.1f GB)",
                    pct,
                    used_gb,
                    limit_gb,
                )
            return q
        except Exception as exc:
            logger.warning("Google Drive quota check skipped (%s)", exc)
            return None

    def _resolve_download_dir(
        self,
        spec: CollectionJobSpec,
        estimated_bytes: int,
        local_dir: Path,
        staging_dl_dir: Path,
        threshold_bytes: int,
        additional_local_bytes: int | None = None,
    ) -> Path:
        """Routes large downloads (> staging_threshold_gb or breaching 25GB local headroom) to Drive _staging when mounted."""
        self.cfg.work_dir.mkdir(parents=True, exist_ok=True)
        free_local: int | None
        try:
            free_local = shutil.disk_usage(self.cfg.work_dir).free
        except OSError:
            free_local = None

        need_local = estimated_bytes if additional_local_bytes is None else max(0, int(additional_local_bytes))
        exceeds_threshold = estimated_bytes > threshold_bytes
        exceeds_headroom = (
            free_local is not None
            and (
                free_local < LOCAL_DISK_HEADROOM_BYTES
                or (need_local > 0 and (free_local - need_local) < LOCAL_DISK_HEADROOM_BYTES)
            )
        )
        if not (exceeds_threshold or exceeds_headroom):
            return local_dir

        drive_mount_root = self.cfg.drive_staging_dir.parent
        free_gb = (free_local / (1024**3)) if free_local is not None else -1.0
        if drive_mount_root.exists():
            reason = (
                f"estimated {estimated_bytes / (1024**3):.1f}GB exceeds {self.cfg.staging_threshold_gb:.0f}GB threshold"
                if exceeds_threshold
                else f"local free disk {free_gb:.1f}GB cannot keep 25GB headroom for {need_local / (1024**3):.1f}GB download"
            )
            logger.info("Routing downloads for %s directly to Drive _staging (%s): %s", spec.collection, reason, staging_dl_dir)
            return staging_dl_dir

        logger.warning(
            "Download for %s (estimated %.1fGB, local free %.1fGB) should use Drive _staging, "
            "but Drive staging parent %s is not mounted; falling back to local disk %s",
            spec.collection,
            estimated_bytes / (1024**3),
            free_gb,
            drive_mount_root,
            local_dir,
        )
        return local_dir

    def _relocate_downloads_to_staging(
        self,
        downloaded_files: list[tuple[DownloadedFile, str]],
        local_dir: Path,
        staging_dl_dir: Path,
        dl_job_keys_by_url: dict[str, str],
    ) -> None:
        """
        Moves any already-downloaded collection files from local_dir into staging_dl_dir so multi-part
        archives never split across directories and local Colab disk space is freed immediately.
        """
        if not local_dir.exists() or not downloaded_files:
            return
        local_root = local_dir.resolve()
        staging_dl_dir.mkdir(parents=True, exist_ok=True)
        touched_urls: set[str] = set()

        for df, _sid in downloaded_files:
            if not df.local_path.exists():
                continue
            resolved = df.local_path.resolve()
            if not resolved.is_relative_to(local_root):
                continue
            rel = resolved.relative_to(local_root)
            dst = staging_dl_dir / rel
            dst.parent.mkdir(parents=True, exist_ok=True)
            shutil.move(str(df.local_path), str(dst))
            df.local_path = dst
            touched_urls.add(df.source_url)

        for url in touched_urls:
            job_key = dl_job_keys_by_url.get(url)
            if not job_key:
                continue
            updated_paths = [str(d.local_path) for d, _ in downloaded_files if d.source_url == url]
            update_cp = getattr(self.db, "update_checkpoint", None)
            if callable(update_cp):
                update_cp(job_key, {"local_paths": updated_paths})
            else:
                self.db.complete_job(job_key, checkpoint={"local_paths": updated_paths})

    def run_batch(self, batch: BatchInputSpec) -> dict[str, int]:
        stats = {"collections": 0, "files_ingested": 0, "files_skipped": 0, "files_failed": 0}
        self.cfg.work_dir.mkdir(parents=True, exist_ok=True)
        self._check_drive_quota()

        for job_spec in batch.jobs:
            logger.info("=== Collection: %s (%d links) ===", job_spec.collection, len(job_spec.links))
            c_stats = self.process_collection(job_spec, common_passwords=batch.common_passwords)
            stats["collections"] += 1
            stats["files_ingested"] += c_stats["ingested"]
            stats["files_skipped"] += c_stats["skipped"]
            stats["files_failed"] += c_stats["failed"]
        return stats

    def process_collection(self, spec: CollectionJobSpec, common_passwords: list[str]) -> dict[str, int]:
        counts = {"ingested": 0, "skipped": 0, "failed": 0}
        col_id = self.db.upsert_collection(
            name=spec.collection,
            slug=spec.slug,
            notes=spec.notes,
            f95_thread_url=spec.f95_thread,
        )

        local_dl_dir = self.cfg.work_dir / "downloads" / spec.slug
        staging_dl_dir = self.cfg.drive_staging_dir / "downloads" / spec.slug
        threshold_bytes = int(self.cfg.staging_threshold_gb * (1024**3))
        downloaded_files: list[tuple[DownloadedFile, str]] = []  # (DownloadedFile, source_id)
        pending_downloads: list[tuple[str, str, str, str, Any, int | None]] = []  # (url, host, source_id, dl_job_key, dl, est_size)
        dl_job_keys_by_url: dict[str, str] = {}

        # Stage 2: Pre-check existing checkpoints and estimate download size to route >150GB/low-headroom links to Drive _staging
        already_on_disk_bytes = 0
        has_existing_in_staging = False
        staging_root_resolved = self.cfg.drive_staging_dir.resolve() if self.cfg.drive_staging_dir.exists() else None
        for url in spec.links:
            host = detect_host(url)
            source_id = self.db.upsert_source(col_id, url, host, password_hint="set" if spec.password else "", status="downloading")
            dl_job_key = make_job_key(spec.collection, "download", url)
            dl_job_keys_by_url[url] = dl_job_key

            existing_job = self.db.get_job(dl_job_key)
            if existing_job and existing_job["status"] == "done":
                cp_paths = existing_job.get("checkpoint", {}).get("local_paths") or []
                if cp_paths and all(Path(p).exists() for p in cp_paths):
                    logger.info("[skip download] Already downloaded on disk: %s", url)
                    for p_str in cp_paths:
                        p = Path(p_str)
                        sz = p.stat().st_size
                        already_on_disk_bytes += sz
                        if staging_root_resolved is not None and p.resolve().is_relative_to(staging_root_resolved):
                            has_existing_in_staging = True
                        downloaded_files.append(
                            (
                                DownloadedFile(
                                    local_path=p,
                                    original_filename=p.name,
                                    source_url=url,
                                    host=host,
                                    size_bytes=sz,
                                    sha256=compute_sha256(p),
                                ),
                                source_id,
                            )
                        )
                    continue

            dl = get_downloader(url, pixeldrain_api_key=self.cfg.pixeldrain_api_key, password=spec.password)
            est_size: int | None = None
            est_fn = getattr(dl, "estimate_size", None)
            if callable(est_fn):
                try:
                    raw_est = est_fn(url)
                    if isinstance(raw_est, int) and raw_est > 0:
                        est_size = raw_est
                except Exception:
                    est_size = None
            pending_downloads.append((url, host, source_id, dl_job_key, dl, est_size))

        if pending_downloads:
            pending_estimated_bytes = sum(est for *_, est in pending_downloads if est)
            estimated_collection_bytes = already_on_disk_bytes + pending_estimated_bytes
            if has_existing_in_staging and self.cfg.drive_staging_dir.parent.exists():
                col_dl_dir = staging_dl_dir
            else:
                col_dl_dir = self._resolve_download_dir(
                    spec=spec,
                    estimated_bytes=estimated_collection_bytes,
                    additional_local_bytes=pending_estimated_bytes,
                    local_dir=local_dl_dir,
                    staging_dl_dir=staging_dl_dir,
                    threshold_bytes=threshold_bytes,
                )
            if col_dl_dir == staging_dl_dir:
                self._relocate_downloads_to_staging(downloaded_files, local_dl_dir, staging_dl_dir, dl_job_keys_by_url)

            for url, host, source_id, dl_job_key, dl, est_size in pending_downloads:
                target_dl_dir = col_dl_dir
                # Re-check local headroom before each link in case previous unknown-size links consumed local disk.
                if target_dl_dir == local_dl_dir:
                    target_dl_dir = self._resolve_download_dir(
                        spec=spec,
                        estimated_bytes=est_size or 0,
                        additional_local_bytes=est_size or 0,
                        local_dir=local_dl_dir,
                        staging_dl_dir=staging_dl_dir,
                        threshold_bytes=threshold_bytes,
                    )
                    if target_dl_dir == staging_dl_dir:
                        col_dl_dir = staging_dl_dir
                        self._relocate_downloads_to_staging(downloaded_files, local_dl_dir, staging_dl_dir, dl_job_keys_by_url)
                target_dl_dir.mkdir(parents=True, exist_ok=True)
                self.db.start_job(dl_job_key, stage="download", collection_id=col_id, checkpoint={"url": url, "host": host})
                try:
                    files = dl.download(url, target_dl_dir)
                    for df in files:
                        downloaded_files.append((df, source_id))
                    self.db.upsert_source(col_id, url, host, status="downloaded")
                    self.db.complete_job(dl_job_key, checkpoint={"local_paths": [str(f.local_path) for f in files]})
                except Exception as exc:
                    self.db.fail_job(dl_job_key, str(exc))
                    self.db.upsert_source(col_id, url, host, status="failed", error_message=str(exc))
                    logger.exception("Download failed for %s", url)
                    counts["failed"] += 1

        if not downloaded_files:
            return counts

        # Group multi-part archives together before archive upload & extraction
        source_by_path = {df.local_path.resolve(): (df, sid) for df, sid in downloaded_files}
        groups = group_archive_files(
            [df.local_path for df, _ in downloaded_files],
            staging_threshold_gb=self.cfg.staging_threshold_gb,
        )

        # Stage 3 & 4: Upload original archives to /Archives/<Collection>/ then extract & ingest file-by-file
        for group in groups:
            archive_id: str | None = None
            passwords = resolve_password_candidates(spec.password, common_passwords)
            if group.archive_format != "single_file" and self.cfg.upload_original_archives:
                archive_id = self._preserve_original_archive(spec, col_id, group, source_by_path, passwords)

            downloaded_in_staging = self.cfg.drive_staging_dir.exists() and any(
                p.resolve().is_relative_to(self.cfg.drive_staging_dir.resolve()) for p in group.parts
            )
            use_staging = group.use_drive_staging or downloaded_in_staging
            if use_staging:
                drive_mount_root = self.cfg.drive_staging_dir.parent
                if not drive_mount_root.exists():
                    logger.warning(
                        "Archive %s exceeds %.0fGB (%.1fGB), but Drive staging parent %s is not mounted; "
                        "mount Google Drive first (`drive.mount('/content/drive')`) to avoid filling Colab disk!",
                        group.entry_file.name,
                        self.cfg.staging_threshold_gb,
                        group.total_size_bytes / (1024**3),
                        drive_mount_root,
                    )
                    use_staging = False
                else:
                    if group.use_drive_staging:
                        logger.info(
                            "Archive %s exceeds %.0fGB threshold (%.1fGB) -> using Drive /_staging",
                            group.entry_file.name,
                            self.cfg.staging_threshold_gb,
                            group.total_size_bytes / (1024**3),
                        )
                    else:
                        logger.info(
                            "Archive %s was downloaded to Drive /_staging (%.1fGB) -> extracting in Drive /_staging",
                            group.entry_file.name,
                            group.total_size_bytes / (1024**3),
                        )
            extract_work_dir = self.cfg.drive_staging_dir / spec.slug if use_staging else self.cfg.work_dir / "extract" / spec.slug
            extract_work_dir.mkdir(parents=True, exist_ok=True)

            group_failed = 0
            item_num = 0
            for item in iter_extract_group(
                group,
                work_dir=extract_work_dir,
                link_password=spec.password,
                common_passwords=common_passwords,
            ):
                item_num += 1
                # Scope job key by archive entry filename so identical paths in separate archives are never deduplicated away.
                file_job_key = make_job_key(spec.collection, "ingest_file", f"{group.entry_file.name}::{item.path_in_archive}")
                try:
                    existing = self.db.get_job(file_job_key)
                    prev_cp = (existing or {}).get("checkpoint") or {}
                    need_previews = self.cfg.generate_previews and self.r2 is not None
                    need_ai = self.cfg.run_ai_analysis

                    if existing and existing["status"] == "done":
                        previews_ok = (not need_previews) or bool(prev_cp.get("has_previews"))
                        ai_ok = (not need_ai) or bool(prev_cp.get("has_ai"))
                        if previews_ok and ai_ok:
                            logger.info("[#%d skip] %s (already committed)", item_num, item.path_in_archive)
                            counts["skipped"] += 1
                            continue

                    logger.info("[#%d ingest] %s (%s)", item_num, item.path_in_archive, group.entry_file.name)
                    self.db.start_job(
                        file_job_key,
                        stage="ingest_file",
                        collection_id=col_id,
                        checkpoint={"path_in_archive": item.path_in_archive, "archive": group.entry_file.name},
                    )
                    res_cp = self._process_single_file(
                        spec,
                        col_id,
                        archive_id,
                        item,
                        existing_cp=prev_cp,
                        temp_root=extract_work_dir if use_staging else self.cfg.work_dir,
                        file_job_key=file_job_key,
                    )
                    self.db.complete_job(file_job_key, checkpoint=res_cp)
                    counts["ingested"] += 1
                    logger.info(
                        "[#%d done] %s (previews=%s, ai=%s)",
                        item_num,
                        item.path_in_archive,
                        res_cp.get("has_previews"),
                        res_cp.get("has_ai"),
                    )
                except Exception as exc:
                    self.db.fail_job(file_job_key, str(exc))
                    logger.exception("Failed to ingest %s", item.path_in_archive)
                    counts["failed"] += 1
                    group_failed += 1
                finally:
                    # Stage 9 cleanup: delete extracted temp file immediately after committing!
                    if item.cleanup_dir and item.cleanup_dir.exists():
                        shutil.rmtree(item.cleanup_dir, ignore_errors=True)

            # Remove downloaded archive parts AND single_file downloads once EVERY item in this group succeeded.
            if group_failed == 0:
                for part in group.parts:
                    if part.exists():
                        part.unlink(missing_ok=True)
            else:
                logger.warning("Keeping local archive parts for %s (%d item(s) failed) so next run can resume without re-downloading", group.entry_file.name, group_failed)

        # Clean up Drive _staging subdirectories (and local extract scratch) once every item completed with 0 failures.
        if counts["failed"] == 0:
            for cleanup_sub in (
                self.cfg.drive_staging_dir / spec.slug,
                self.cfg.drive_staging_dir / "downloads" / spec.slug,
                self.cfg.work_dir / "extract" / spec.slug,
            ):
                if cleanup_sub.exists():
                    shutil.rmtree(cleanup_sub, ignore_errors=True)

        return counts

    def _preserve_original_archive(
        self,
        spec: CollectionJobSpec,
        col_id: str,
        group,
        source_by_path: dict[Path, tuple[DownloadedFile, str]],
        passwords: list[str | None],
    ) -> str | None:
        drive_folder = f"/Archives/{spec.collection}"
        first_archive_id: str | None = None
        total_parts = len(group.parts)
        is_solid, entry_summary = summarize_archive_entries(group, passwords)
        group.is_solid = is_solid

        for idx, part in enumerate(group.parts, start=1):
            arch_job_key = make_job_key(spec.collection, "archive_upload", part.name)
            existing = self.db.get_job(arch_job_key)
            if existing and existing["status"] == "done":
                aid = existing.get("checkpoint", {}).get("archive_id")
                if first_archive_id is None and aid:
                    first_archive_id = aid
                continue

            self.db.start_job(arch_job_key, stage="archive_upload", collection_id=col_id, checkpoint={"filename": part.name})
            try:
                df, source_id = source_by_path.get(part.resolve(), (None, None))
                sha = df.sha256 if df and df.sha256 else compute_sha256(part)
                st = part.stat()
                orig_dt = datetime.fromtimestamp(st.st_mtime, tz=timezone.utc)

                drive_id = self.drive.upload_resumable(
                    local_path=part,
                    drive_folder_path=drive_folder,
                    filename=part.name,
                    mime_type="application/octet-stream",
                    created_time=orig_dt,
                    modified_time=orig_dt,
                    app_properties={"sha256": sha[:64], "collection": spec.collection[:64], "kind": "original_archive"},
                )
                aid = self.db.insert_archive(
                    collection_id=col_id,
                    source_id=source_id,
                    filename=part.name,
                    part_index=idx,
                    part_total=total_parts,
                    drive_file_id=drive_id,
                    drive_folder_path=drive_folder,
                    size_bytes=st.st_size,
                    sha256=sha,
                    archive_format=group.archive_format,
                    is_solid=group.is_solid,
                    original_mtime=orig_dt,
                    entries=entry_summary if idx == 1 else [],
                )
                self.db.complete_job(arch_job_key, checkpoint={"archive_id": aid, "drive_file_id": drive_id})
                if first_archive_id is None:
                    first_archive_id = aid
            except Exception as exc:
                self.db.fail_job(arch_job_key, str(exc))
                raise
        return first_archive_id

    def _process_single_file(
        self,
        spec: CollectionJobSpec,
        col_id: str,
        archive_id: str | None,
        item: ExtractedItem,
        existing_cp: dict[str, Any] | None = None,
        temp_root: Path | None = None,
        file_job_key: str = "",
    ) -> dict[str, Any]:
        cp = existing_cp or {}
        media_id = str(cp.get("media_id") or uuid.uuid4())
        src_path = item.local_path
        info: MediaInspection = inspect_file(src_path, max_text_bytes=self.cfg.max_text_file_bytes)

        # Stage 5: Optional lossless faststart remux ONLY when needed for browser seeking
        upload_path = src_path
        upload_name = item.original_name
        remuxed = False
        remux_reason = ""
        base_temp = temp_root or self.cfg.work_dir
        base_temp.mkdir(parents=True, exist_ok=True)
        temp_work = Path(tempfile.mkdtemp(prefix=f"mv_proc_{media_id[:8]}_", dir=str(base_temp)))

        try:
            if info.kind == "video" and info.needs_remux:
                remux_dst = temp_work / (src_path.stem + ".mp4")
                try:
                    upload_path = remux_lossless_faststart(src_path, remux_dst)
                    upload_name = Path(item.original_name).stem + ".mp4"
                    remuxed = True
                    remux_reason = info.remux_reason
                    info.mime_type = "video/mp4"
                    if info.video_codec in BROWSER_NATIVE_VIDEO_CODECS and info.audio_codec in BROWSER_NATIVE_AUDIO_CODECS:
                        info.browser_playable = True
                except Exception as exc:
                    logger.warning("Lossless remux skipped for %s (%s); uploading original", item.original_name, exc)
                    upload_path = src_path

            sha256 = compute_sha256(upload_path)
            size_bytes = upload_path.stat().st_size

            # Determine original Drive path preserving original folder tree: `/Library/<Collection>/<relpath>`
            rel_posix = PurePosixPath(item.path_in_archive)
            rel_parent = str(rel_posix.parent)
            if rel_parent in ("", "."):
                drive_folder = f"/Library/{spec.collection}"
                drive_path = f"/Library/{spec.collection}/{upload_name}"
            else:
                drive_folder = f"/Library/{spec.collection}/{rel_parent}"
                drive_path = f"/Library/{spec.collection}/{rel_parent}/{upload_name}"

            # Reuse existing Drive upload when incrementally backfilling previews/AI (P1 -> P2 -> P4)
            # OR resuming after a mid-file AI crash.
            drive_file_id = str(cp.get("drive_file_id") or "")
            if not drive_file_id:
                effective_dt = info.meta_creation_time or item.mtime.dt_utc
                drive_file_id = self.drive.upload_resumable(
                    local_path=upload_path,
                    drive_folder_path=drive_folder,
                    filename=upload_name,
                    mime_type=info.mime_type,
                    created_time=effective_dt,
                    modified_time=item.mtime.dt_utc or effective_dt,
                    app_properties={
                        "media_id": media_id,
                        "sha256": sha256[:64],
                        "archive_mtime": (item.mtime.raw_value or "")[:64],
                        "tz_known": str(item.mtime.tz_known).lower(),
                    },
                )
                if file_job_key and callable(getattr(self.db, "update_checkpoint", None)):
                    self.db.update_checkpoint(file_job_key, {"media_id": media_id, "drive_file_id": drive_file_id})

            # Stage 7: Previews -> Cloudflare R2 (private bucket, key `media/<id>/...`)
            r2_thumb_key = str(cp.get("r2_thumb_key") or "")
            r2_preview_key = str(cp.get("r2_preview_key") or "")
            r2_sprite_key = str(cp.get("r2_sprite_key") or "")
            r2_sprite_vtt_key = str(cp.get("r2_sprite_vtt_key") or "")
            prev_dir = temp_work / "previews"
            has_previews = bool(cp.get("has_previews"))

            if self.cfg.generate_previews and self.r2 is not None and not has_previews:
                if info.kind in ("video", "gif", "image"):
                    if info.kind == "video":
                        arts = generate_video_previews(upload_path, prev_dir, info.duration_sec)
                    elif info.kind == "gif":
                        arts = generate_gif_previews(upload_path, prev_dir, source_fps=info.fps)
                    else:
                        arts = generate_image_previews(upload_path, prev_dir)

                    if arts.thumb_path and arts.thumb_path.exists():
                        r2_thumb_key = self.r2.upload_file(arts.thumb_path, make_r2_key(media_id, "thumb.webp"))
                    if arts.preview_path and arts.preview_path.exists():
                        r2_preview_key = self.r2.upload_file(arts.preview_path, make_r2_key(media_id, arts.preview_path.name))
                    if arts.sprite_path and arts.sprite_path.exists():
                        r2_sprite_key = self.r2.upload_file(arts.sprite_path, make_r2_key(media_id, "sprite.webp"))
                    if arts.sprite_vtt_path and arts.sprite_vtt_path.exists():
                        r2_sprite_vtt_key = self.r2.upload_file(arts.sprite_vtt_path, make_r2_key(media_id, "sprite.vtt"))
                has_previews = True
                if file_job_key and callable(getattr(self.db, "update_checkpoint", None)):
                    self.db.update_checkpoint(
                        file_job_key,
                        {
                            "has_previews": True,
                            "r2_thumb_key": r2_thumb_key,
                            "r2_preview_key": r2_preview_key,
                            "r2_sprite_key": r2_sprite_key,
                            "r2_sprite_vtt_key": r2_sprite_vtt_key,
                        },
                    )

            # Stage 6: AI analysis (scene detect, WD EVA02 tagger, captioning, bge-m3 + SigLIP embeddings)
            media_tags: list[dict[str, Any]] = []
            media_tags.extend(generate_tech_tags(info, remuxed=remuxed))
            media_tags.extend(extract_filename_and_folder_tags(spec.collection, item.path_in_archive, item.original_name))

            scenes_payload: list[dict[str, Any]] = []
            description = ""
            media_text_emb: list[float] | None = None
            media_img_emb: list[float] | None = None
            has_ai = bool(cp.get("has_ai"))

            if self.cfg.run_ai_analysis and not has_ai:
                if info.kind in ("video", "gif", "image"):
                    ai_res = self._run_ai_for_media(media_id, upload_path, info, temp_work / "ai")
                    media_tags.extend(ai_res["ai_tags"])
                    scenes_payload = ai_res["scenes"]
                    description = ai_res["description"]
                    media_text_emb = ai_res["text_emb"]
                    media_img_emb = ai_res["img_emb"]
                has_ai = True

            # Stage 9: Atomic DB transaction for media + tags + scenes
            media_record = {
                "id": media_id,
                "collection_id": col_id,
                "archive_id": archive_id,
                "kind": info.kind,
                "drive_file_id": drive_file_id,
                "drive_path": drive_path,
                "path_in_archive": item.path_in_archive,
                "original_name": item.original_name,
                "mime_type": info.mime_type,
                "size_bytes": size_bytes,
                "sha256": sha256,
                "archive_mtime": item.mtime.dt_utc,
                "archive_mtime_raw": item.mtime.raw_value,
                "archive_mtime_tz_known": item.mtime.tz_known,
                "meta_creation_time": info.meta_creation_time,
                "exif": info.exif,
                "ffprobe": info.ffprobe,
                "text_content": info.text_content,
                "width": info.width,
                "height": info.height,
                "duration_sec": info.duration_sec,
                "fps": info.fps,
                "video_codec": info.video_codec,
                "audio_codec": info.audio_codec,
                "has_audio": info.has_audio,
                "bitrate": info.bitrate,
                "browser_playable": info.browser_playable,
                "remuxed": remuxed,
                "remux_reason": remux_reason,
                "title": PurePosixPath(item.original_name).stem,
                "description": description,
                "text_emb": media_text_emb,
                "img_emb": media_img_emb,
                "r2_thumb_key": r2_thumb_key,
                "r2_preview_key": r2_preview_key,
                "r2_sprite_key": r2_sprite_key,
                "r2_sprite_vtt_key": r2_sprite_vtt_key,
            }
            self.db.write_media_bundle(media_record, media_tags, scenes_payload)
            return {
                "media_id": media_id,
                "drive_file_id": drive_file_id,
                "has_previews": has_previews,
                "has_ai": has_ai,
            }
        finally:
            shutil.rmtree(temp_work, ignore_errors=True)

    def _run_ai_for_media(self, media_id: str, media_path: Path, info: MediaInspection, work_dir: Path) -> dict[str, Any]:
        work_dir.mkdir(parents=True, exist_ok=True)

        if info.kind == "image":
            # Phase 1: WD EVA02 tagging
            tagger = self._get_tagger()
            ai_tags = tagger.tag_frames([media_path])
            if self._is_low_vram():
                tagger.unload()
            _empty_cuda_cache()

            # Phase 2: VLM captioning (kept resident on GPU in low_vram mode)
            caption = (self._get_captioner().caption_image(media_path) or "").strip()
            _empty_cuda_cache()

            # Phase 3: Text embedding (CPU in low_vram mode)
            text_emb = self._get_bge().embed_texts([caption])[0] if caption else None
            _empty_cuda_cache()

            # Phase 4: Visual embedding (CPU in low_vram mode)
            img_emb = self._get_siglip().embed_images([media_path])[0]
            _empty_cuda_cache()

            return {
                "ai_tags": ai_tags,
                "scenes": [],
                "description": caption,
                "text_emb": text_emb,
                "img_emb": img_emb,
            }

        # Video & animated GIF: per-scene analysis executed in batched phases to avoid T4 16GB OOM
        scenes = detect_scenes_adaptive(media_path, info.duration_sec, min_scene_sec=self.cfg.min_scene_sec)
        extracted_frames = extract_scene_frames(media_path, scenes, work_dir, frames_per_scene=self.cfg.frames_per_scene)

        valid_entries: list[dict[str, Any]] = []
        for sc in scenes:
            frame_paths, kf_webp = extracted_frames.get(sc.scene_index, ([], None))
            if not frame_paths:
                continue
            valid_entries.append(
                {
                    "scene": sc,
                    "frame_paths": frame_paths,
                    "mid_frame": frame_paths[len(frame_paths) // 2],
                    "kf_webp": kf_webp,
                }
            )

        if not valid_entries:
            return {
                "ai_tags": [],
                "scenes": [],
                "description": "",
                "text_emb": None,
                "img_emb": None,
            }

        # Phase 1: Tag all scenes
        tagger = self._get_tagger()
        scene_tag_lists: list[list[dict[str, Any]]] = [tagger.tag_frames(entry["frame_paths"]) for entry in valid_entries]
        if self._is_low_vram():
            # Free ONNX Runtime's separate CUDA arena before 7B VLM runs 1024px vision encoding on 16GB T4.
            tagger.unload()
        _empty_cuda_cache()

        # Phase 2: Caption all scene middle frames
        captioner = self._get_captioner()
        scene_captions_raw: list[str] = [(captioner.caption_image(entry["mid_frame"]) or "").strip() for entry in valid_entries]
        non_empty_captions = [c for c in scene_captions_raw if c]
        agg_desc = aggregate_scene_captions(non_empty_captions)
        _empty_cuda_cache()

        # Phase 3: Batch-embed all scene captions + aggregated description in ONE bge.embed_texts call
        texts_to_embed: list[str] = []
        scene_text_indices: list[int | None] = []
        for cap in scene_captions_raw:
            if cap:
                scene_text_indices.append(len(texts_to_embed))
                texts_to_embed.append(cap)
            else:
                scene_text_indices.append(None)

        agg_desc_idx: int | None = None
        if agg_desc:
            agg_desc_idx = len(texts_to_embed)
            texts_to_embed.append(agg_desc)

        scene_text_embs: list[list[float] | None] = [None] * len(valid_entries)
        media_text_emb: list[float] | None = None
        if texts_to_embed:
            bge = self._get_bge()
            all_text_embs = bge.embed_texts(texts_to_embed)
            for i, tidx in enumerate(scene_text_indices):
                if tidx is not None and tidx < len(all_text_embs):
                    scene_text_embs[i] = all_text_embs[tidx]
            if agg_desc_idx is not None and agg_desc_idx < len(all_text_embs):
                media_text_emb = all_text_embs[agg_desc_idx]
        _empty_cuda_cache()

        # Phase 4: Batch-embed all scene middle frames in ONE siglip.embed_images call
        mid_frames = [entry["mid_frame"] for entry in valid_entries]
        siglip = self._get_siglip()
        scene_img_embs = siglip.embed_images(mid_frames)
        media_img_emb = pool_embeddings(scene_img_embs)
        _empty_cuda_cache()

        scenes_out: list[dict[str, Any]] = []
        for idx, entry in enumerate(valid_entries):
            sc = entry["scene"]
            kf_webp = entry["kf_webp"]
            kf_r2_key = ""
            if kf_webp and kf_webp.exists() and self.r2 is not None:
                kf_r2_key = self.r2.upload_file(kf_webp, make_r2_key(media_id, f"scenes/{sc.scene_index:04d}.webp"))

            scenes_out.append(
                {
                    "scene_index": sc.scene_index,
                    "start_sec": sc.start_sec,
                    "end_sec": sc.end_sec,
                    "caption": scene_captions_raw[idx],
                    "r2_keyframe_key": kf_r2_key,
                    "text_emb": scene_text_embs[idx],
                    "img_emb": scene_img_embs[idx] if idx < len(scene_img_embs) else None,
                    "tags": scene_tag_lists[idx],
                }
            )

        agg_tags = aggregate_scene_tags_to_media(scene_tag_lists)
        return {
            "ai_tags": agg_tags,
            "scenes": scenes_out,
            "description": agg_desc,
            "text_emb": media_text_emb,
            "img_emb": media_img_emb,
        }


def main() -> None:
    logging.basicConfig(level=logging.INFO, format="%(asctime)s [%(levelname)s] %(name)s: %(message)s")
    parser = argparse.ArgumentParser(description="Media Vault Colab Ingestion Pipeline")
    parser.add_argument("--input", required=True, help="Path to YAML input file with collections & links")
    parser.add_argument("--no-previews", action="store_true", help="Skip preview generation & R2 upload (P1 mode)")
    parser.add_argument("--no-ai", action="store_true", help="Skip GPU AI scene/tag/caption/embedding analysis (P1+P2 mode)")
    parser.add_argument("--no-archive-upload", action="store_true", help="Skip uploading original archives to Drive /Archives")
    args = parser.parse_args()

    cfg = PipelineConfig.from_env(
        overrides={
            "generate_previews": not args.no_previews,
            "run_ai_analysis": not args.no_ai,
            "upload_original_archives": not args.no_archive_upload,
        }
    )
    batch = BatchInputSpec.from_yaml(Path(args.input).read_text(encoding="utf-8"))
    pipe = MediaVaultPipeline(cfg)
    try:
        stats = pipe.run_batch(batch)
        logger.info("Pipeline completed: %s", stats)
    finally:
        pipe.close()


if __name__ == "__main__":
    main()
