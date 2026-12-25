from __future__ import annotations

import gzip
import logging
import shutil
import subprocess
import tempfile
from datetime import datetime, timezone
from pathlib import Path

from .config import PipelineConfig
from .storage import DriveUploader

logger = logging.getLogger(__name__)


def _find_pg_dump() -> str | None:
    """Prefers the newest installed PostgreSQL client binary (e.g. /usr/lib/postgresql/18/bin/pg_dump for Neon PG 18)."""
    pg_root = Path("/usr/lib/postgresql")
    if pg_root.is_dir():
        candidates: list[tuple[int, Path]] = []
        for entry in pg_root.iterdir():
            if entry.is_dir() and entry.name.isdigit():
                bin_path = entry / "bin" / "pg_dump"
                if bin_path.is_file():
                    candidates.append((int(entry.name), bin_path))
        if candidates:
            candidates.sort(key=lambda x: x[0], reverse=True)
            return str(candidates[0][1])
    return shutil.which("pg_dump")


def run_backup_and_quota_check(cfg: PipelineConfig) -> dict:
    """P6 operational utility: dumps Postgres -> gzip -> uploads to Drive `/Backups/` + checks Drive quota."""
    if not cfg.database_url:
        raise ValueError("DATABASE_URL is required")
    pg_dump = _find_pg_dump()
    if not pg_dump:
        raise RuntimeError("pg_dump is not installed (install postgresql-client-18)")

    drive = DriveUploader(token_json=cfg.google_token_json, token_file=cfg.google_token_file)
    quota = drive.get_storage_quota()
    logger.info(
        "Google Drive usage: %.2f GB / %.2f GB (%.1f%%)",
        quota["usage_bytes"] / (1024**3),
        quota["limit_bytes"] / (1024**3),
        quota["used_percent"],
    )
    if quota["warning"]:
        logger.warning("WARNING: Google Drive capacity >= 85%%! Consider upgrading or freeing space.")

    stamp = datetime.now(timezone.utc).strftime("%Y%m%d_%H%M%S")
    with tempfile.TemporaryDirectory(prefix="mv_backup_") as tmp:
        gz_path = Path(tmp) / f"mediavault_{stamp}.sql.gz"
        # Stream pg_dump directly into gzip on disk so multi-GB SQL dumps never blow up RAM.
        proc = subprocess.Popen(
            [pg_dump, "--no-owner", "--no-acl", cfg.database_url],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
        )
        assert proc.stdout is not None and proc.stderr is not None
        with gzip.open(gz_path, "wb", compresslevel=6) as gz:
            while True:
                chunk = proc.stdout.read(1024 * 1024)
                if not chunk:
                    break
                gz.write(chunk)
        stderr_bytes = proc.stderr.read()
        ret = proc.wait()
        if ret != 0:
            raise RuntimeError(f"pg_dump failed (exit {ret}): {stderr_bytes.decode('utf-8', errors='replace')[-600:]}")

        file_id = drive.upload_resumable(
            local_path=gz_path,
            drive_folder_path="/Backups",
            filename=gz_path.name,
            mime_type="application/gzip",
            app_properties={"kind": "postgres_backup", "timestamp": stamp},
        )
        logger.info("Uploaded backup %s (%d bytes) to Drive /Backups (id=%s)", gz_path.name, gz_path.stat().st_size, file_id)
        return {"backup_file": gz_path.name, "drive_file_id": file_id, "quota": quota}


def main() -> None:
    logging.basicConfig(level=logging.INFO, format="%(asctime)s [%(levelname)s] %(message)s")
    cfg = PipelineConfig.from_env()
    res = run_backup_and_quota_check(cfg)
    print(res)


if __name__ == "__main__":
    main()
