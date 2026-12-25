from __future__ import annotations

import base64
import re
from pathlib import Path

import requests

from .base import BaseDownloader, DownloadedFile, run_aria2c, sanitize_filename, verify_download


class PixeldrainDownloader(BaseDownloader):
    """Pixeldrain API downloader supporting both single files (/u/{id}) and lists (/l/{id}) with API key credit."""

    host_name = "pixeldrain"

    def __init__(self, api_key: str = ""):
        self.api_key = api_key.strip()

    def _auth_headers(self) -> dict[str, str]:
        if not self.api_key:
            return {}
        token = base64.b64encode(f":{self.api_key}".encode("utf-8")).decode("ascii")
        return {"Authorization": f"Basic {token}"}

    @staticmethod
    def parse_url(url: str) -> tuple[str, str]:
        """Returns ('file' | 'list', id)."""
        m = re.search(r"pixeldrain\.com/(?:u|api/file)/([A-Za-z0-9_-]+)", url)
        if m:
            return ("file", m.group(1))
        m = re.search(r"pixeldrain\.com/(?:l|api/list)/([A-Za-z0-9_-]+)", url)
        if m:
            return ("list", m.group(1))
        raise ValueError(f"Unrecognized Pixeldrain URL: {url}")

    def estimate_size(self, url: str) -> int | None:
        try:
            kind, item_id = self.parse_url(url)
            headers = self._auth_headers()
            if kind == "file":
                resp = requests.get(f"https://pixeldrain.com/api/file/{item_id}/info", headers=headers, timeout=15)
                resp.raise_for_status()
                size = int((resp.json() or {}).get("size") or 0)
                return size if size > 0 else None
            resp = requests.get(f"https://pixeldrain.com/api/list/{item_id}", headers=headers, timeout=15)
            resp.raise_for_status()
            files = (resp.json() or {}).get("files") or []
            total = sum(int(entry.get("size") or 0) for entry in files if isinstance(entry, dict))
            return total if total > 0 else None
        except Exception:
            return None

    def download(self, url: str, dest_dir: Path) -> list[DownloadedFile]:
        kind, item_id = self.parse_url(url)
        headers = self._auth_headers()
        if kind == "file":
            return [self._download_file(item_id, url, dest_dir, headers)]
        return self._download_list(item_id, url, dest_dir, headers)

    def _download_file(self, file_id: str, source_url: str, dest_dir: Path, headers: dict[str, str]) -> DownloadedFile:
        info_resp = requests.get(f"https://pixeldrain.com/api/file/{file_id}/info", headers=headers, timeout=20)
        info_resp.raise_for_status()
        info = info_resp.json()
        filename = sanitize_filename(info.get("name") or f"{file_id}.bin")
        expected_size = int(info.get("size") or 0) or None
        expected_sha256 = info.get("hash_sha256") or None

        dl_url = f"https://pixeldrain.com/api/file/{file_id}?download"
        local_path = run_aria2c(dl_url, dest_dir, filename=filename, headers=headers)
        digest = verify_download(local_path, expected_size=expected_size, expected_sha256=expected_sha256)
        return DownloadedFile(
            local_path=local_path,
            original_filename=filename,
            source_url=source_url,
            host=self.host_name,
            size_bytes=local_path.stat().st_size,
            sha256=digest,
            expected_size=expected_size,
            expected_sha256=expected_sha256,
        )

    def _download_list(self, list_id: str, source_url: str, dest_dir: Path, headers: dict[str, str]) -> list[DownloadedFile]:
        resp = requests.get(f"https://pixeldrain.com/api/list/{list_id}", headers=headers, timeout=20)
        resp.raise_for_status()
        data = resp.json()
        results: list[DownloadedFile] = []
        for entry in data.get("files") or []:
            fid = entry.get("id")
            if not fid:
                continue
            results.append(self._download_file(fid, source_url, dest_dir, headers))
        return results
