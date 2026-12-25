from __future__ import annotations

import json
import logging
import time
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

logger = logging.getLogger(__name__)

DRIVE_FILE_SCOPE = ["https://www.googleapis.com/auth/drive.file"]


def _truncate_utf8(s: str, max_bytes: int) -> str:
    if max_bytes <= 0:
        return ""
    raw = s.encode("utf-8")
    if len(raw) <= max_bytes:
        return s
    return raw[:max_bytes].decode("utf-8", errors="ignore")


def _to_utc(dt: datetime) -> datetime:
    if dt.tzinfo is None:
        return dt.replace(tzinfo=timezone.utc)
    return dt.astimezone(timezone.utc)


def build_drive_file_metadata(
    name: str,
    parent_id: str,
    created_time: datetime | None = None,
    modified_time: datetime | None = None,
    app_properties: dict[str, str] | None = None,
) -> dict[str, Any]:
    """Builds Google Drive v3 file metadata payload preserving original timestamps and forensic appProperties."""
    meta: dict[str, Any] = {
        "name": name,
        "parents": [parent_id],
    }
    if created_time is not None:
        meta["createdTime"] = _to_utc(created_time).strftime("%Y-%m-%dT%H:%M:%S.%fZ")
    if modified_time is not None:
        meta["modifiedTime"] = _to_utc(modified_time).strftime("%Y-%m-%dT%H:%M:%S.%fZ")
    if app_properties:
        # Google Drive enforces len(key.encode('utf-8')) + len(val.encode('utf-8')) <= 124 bytes.
        props: dict[str, str] = {}
        for k, v in app_properties.items():
            if v is None:
                continue
            ks = _truncate_utf8(str(k), 60)
            rem = 124 - len(ks.encode("utf-8"))
            props[ks] = _truncate_utf8(str(v), rem)
        meta["appProperties"] = props
    return meta


class DriveUploader:
    """
    Google Drive API v3 client using the SAME Desktop OAuth2 client (`drive.file` scope)
    as the local Go server so all files created by Colab are directly streamable by Go.
    """

    def __init__(self, token_json: str = "", token_file: str = ""):
        from google.auth.transport.requests import Request
        from google.oauth2.credentials import Credentials
        from googleapiclient.discovery import build

        raw: dict[str, Any]
        if token_json:
            raw = json.loads(token_json)
        elif token_file:
            raw = json.loads(Path(token_file).read_text(encoding="utf-8"))
        else:
            raise ValueError("Provide GOOGLE_TOKEN_JSON or GOOGLE_TOKEN_FILE (exported via `vault-server auth -export-colab token.json`)")

        expiry_dt: datetime | None = None
        raw_exp = raw.get("expiry")
        if isinstance(raw_exp, str) and raw_exp.strip():
            try:
                parsed = datetime.fromisoformat(raw_exp.strip().replace("Z", "+00:00"))
                # google.oauth2.credentials expects naive UTC datetime for `expiry`.
                expiry_dt = _to_utc(parsed).replace(tzinfo=None)
            except ValueError:
                expiry_dt = None

        creds = Credentials(
            token=raw.get("access_token") or raw.get("token"),
            refresh_token=raw.get("refresh_token"),
            token_uri=raw.get("token_uri") or "https://oauth2.googleapis.com/token",
            client_id=raw.get("client_id"),
            client_secret=raw.get("client_secret"),
            scopes=DRIVE_FILE_SCOPE,
            expiry=expiry_dt,
        )
        if creds.refresh_token and (not creds.valid or expiry_dt is None):
            creds.refresh(Request())

        self.creds = creds
        self.service = build("drive", "v3", credentials=creds, cache_discovery=False)
        self._folder_cache: dict[tuple[str, str], str] = {}

    def ensure_folder_path(self, posix_folder_path: str) -> str:
        """Creates/resolves a nested folder path like `/Library/MyCollection/Sub/Folder` and returns leaf folder ID."""
        parts = [p for p in posix_folder_path.replace("\\", "/").split("/") if p]
        parent_id = "root"
        for seg in parts:
            key = (parent_id, seg)
            if key in self._folder_cache:
                parent_id = self._folder_cache[key]
                continue

            escaped = seg.replace("\\", "\\\\").replace("'", "\\'")
            q = (
                f"mimeType='application/vnd.google-apps.folder' "
                f"and name='{escaped}' and '{parent_id}' in parents and trashed=false"
            )
            resp = self.service.files().list(q=q, spaces="drive", fields="files(id,name)", pageSize=1).execute()
            files = resp.get("files") or []
            if files:
                fid = files[0]["id"]
            else:
                created = (
                    self.service.files()
                    .create(
                        body={
                            "name": seg,
                            "mimeType": "application/vnd.google-apps.folder",
                            "parents": [parent_id],
                        },
                        fields="id",
                    )
                    .execute()
                )
                fid = created["id"]
            self._folder_cache[key] = fid
            parent_id = fid
        return parent_id

    def upload_resumable(
        self,
        local_path: Path,
        drive_folder_path: str,
        filename: str | None = None,
        mime_type: str = "application/octet-stream",
        created_time: datetime | None = None,
        modified_time: datetime | None = None,
        app_properties: dict[str, str] | None = None,
        chunk_mb: int = 32,
        max_retries: int = 5,
    ) -> str:
        """Uploads a file privately with chunked resumable upload and preserved createdTime/modifiedTime."""
        parent_id = self.ensure_folder_path(drive_folder_path)
        body = build_drive_file_metadata(
            name=filename or local_path.name,
            parent_id=parent_id,
            created_time=created_time,
            modified_time=modified_time,
            app_properties=app_properties,
        )

        # Google Drive resumable upload fails on 0-byte files (e.g. empty .txt/.nomedia);
        # create metadata-only empty file directly instead.
        if local_path.stat().st_size == 0:
            created = self.service.files().create(body=body, fields="id").execute()
            return created["id"]

        from googleapiclient.http import MediaFileUpload

        media = MediaFileUpload(
            str(local_path),
            mimetype=mime_type,
            chunksize=chunk_mb * 1024 * 1024,
            resumable=True,
        )
        request = self.service.files().create(body=body, media_body=media, fields="id")

        response = None
        retries = 0
        last_pct = -10
        total_bytes = local_path.stat().st_size
        size_mb = total_bytes / (1024 * 1024)
        t0 = time.monotonic()
        logger.info("[drive] Uploading %s (%.1f MB) -> %s", filename or local_path.name, size_mb, drive_folder_path)
        while response is None:
            try:
                status, response = request.next_chunk()
                retries = 0
                if status is not None:
                    pct = int(status.progress() * 100)
                    if pct >= last_pct + 10 or pct == 100:
                        elapsed = max(0.01, time.monotonic() - t0)
                        done_mb = status.resumable_progress / (1024 * 1024)
                        logger.info(
                            "[drive] %s: %d%% (%.1f/%.1f MB @ %.1f MB/s)",
                            filename or local_path.name,
                            pct,
                            done_mb,
                            size_mb,
                            done_mb / elapsed,
                        )
                        last_pct = pct
            except Exception as exc:
                retries += 1
                if retries > max_retries:
                    raise
                sleep_s = min(2**retries, 30)
                logger.warning("Drive chunk upload retry %d/%d for %s after %s (sleep %ds)", retries, max_retries, local_path.name, exc, sleep_s)
                time.sleep(sleep_s)

        elapsed = max(0.01, time.monotonic() - t0)
        logger.info(
            "[drive] Uploaded %s (%.1f MB in %.1fs, avg %.1f MB/s, id=%s)",
            filename or local_path.name,
            size_mb,
            elapsed,
            size_mb / elapsed,
            response["id"],
        )
        return response["id"]

    def get_storage_quota(self) -> dict[str, Any]:
        about = self.service.about().get(fields="storageQuota").execute()
        sq = about.get("storageQuota") or {}
        limit = int(sq.get("limit") or 0)
        usage = int(sq.get("usage") or 0)
        pct = (usage / limit * 100.0) if limit > 0 else 0.0
        return {
            "limit_bytes": limit,
            "usage_bytes": usage,
            "usage_in_drive_bytes": int(sq.get("usageInDrive") or 0),
            "used_percent": round(pct, 2),
            "warning": pct >= 85.0,
        }
