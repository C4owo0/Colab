from __future__ import annotations

import re
from pathlib import Path
from urllib.parse import urljoin

import requests

from .base import BaseDownloader, DownloadedFile, compute_sha256, head_content_length, run_aria2c, sanitize_filename


class BuzzheavierDownloader(BaseDownloader):
    """Buzzheavier direct link resolver + aria2c."""

    host_name = "buzzheavier"

    def resolve_direct_url(self, url: str) -> tuple[str, str | None, dict[str, str]]:
        session = requests.Session()
        ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36"
        base = url.rstrip("/")
        dl_trigger = base if base.endswith("/download") else f"{base}/download"
        headers = {"User-Agent": ua, "Referer": url, "HX-Request": "true", "HX-Current-URL": url}

        resp = session.get(dl_trigger, headers=headers, allow_redirects=False, timeout=25)
        direct = resp.headers.get("HX-Redirect") or resp.headers.get("Location")
        if direct:
            direct = urljoin(url, direct)
        else:
            page = session.get(url, headers={"User-Agent": ua}, timeout=25)
            page.raise_for_status()
            m = re.search(r'href=["\']([^"\']+/(?:download|dl)[^"\']*)["\']', page.text)
            if not m:
                raise RuntimeError(f"Could not extract Buzzheavier direct link from {url}")
            direct = urljoin(url, m.group(1))

        fname = None
        m_name = re.search(r"<title>([^<]+)</title>", resp.text or "", re.I)
        if m_name:
            cand = m_name.group(1).replace(" - Buzzheavier", "").strip()
            if cand and "." in cand:
                fname = sanitize_filename(cand)
        return direct, fname, {"Referer": url, "User-Agent": ua}

    def download(self, url: str, dest_dir: Path) -> list[DownloadedFile]:
        direct_url, fname, headers = self.resolve_direct_url(url)
        local_path = run_aria2c(direct_url, dest_dir, filename=fname, headers=headers)
        return [
            DownloadedFile(
                local_path=local_path,
                original_filename=local_path.name,
                source_url=url,
                host=self.host_name,
                size_bytes=local_path.stat().st_size,
                sha256=compute_sha256(local_path),
            )
        ]


class WorkuploadDownloader(BaseDownloader):
    """Workupload token/direct URL resolver + aria2c."""

    host_name = "workupload"

    @staticmethod
    def extract_file_id(url: str) -> str:
        m = re.search(r"workupload\.com/(?:file|start|archive)/([A-Za-z0-9]+)", url)
        if not m:
            raise ValueError(f"Unrecognized Workupload URL: {url}")
        return m.group(1)

    def download(self, url: str, dest_dir: Path) -> list[DownloadedFile]:
        file_id = self.extract_file_id(url)
        session = requests.Session()
        ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36"
        session.headers["User-Agent"] = ua

        # Initialize session cookie on start page then request temporary download URL API.
        session.get(f"https://workupload.com/start/{file_id}", timeout=25)
        api_resp = session.get(f"https://workupload.com/api/file/getDownloadServer/{file_id}", timeout=25)
        api_resp.raise_for_status()
        payload = api_resp.json()
        direct = (payload.get("data") or {}).get("url")
        if not direct:
            raise RuntimeError(f"Workupload download server resolution failed: {payload}")

        cookie_header = "; ".join(f"{k}={v}" for k, v in session.cookies.get_dict().items())
        headers = {"Referer": url, "User-Agent": ua}
        if cookie_header:
            headers["Cookie"] = cookie_header

        local_path = run_aria2c(direct, dest_dir, headers=headers)
        return [
            DownloadedFile(
                local_path=local_path,
                original_filename=local_path.name,
                source_url=url,
                host=self.host_name,
                size_bytes=local_path.stat().st_size,
                sha256=compute_sha256(local_path),
            )
        ]


class CatboxDownloader(BaseDownloader):
    """Catbox / Litterbox direct downloader via aria2c."""

    host_name = "catbox"

    def estimate_size(self, url: str) -> int | None:
        return head_content_length(url)

    def download(self, url: str, dest_dir: Path) -> list[DownloadedFile]:
        local_path = run_aria2c(url, dest_dir)
        return [
            DownloadedFile(
                local_path=local_path,
                original_filename=local_path.name,
                source_url=url,
                host=self.host_name,
                size_bytes=local_path.stat().st_size,
                sha256=compute_sha256(local_path),
            )
        ]


class DirectDownloader(BaseDownloader):
    """Fallback direct HTTP/HTTPS downloader via aria2c."""

    host_name = "direct"

    def estimate_size(self, url: str) -> int | None:
        return head_content_length(url)

    def download(self, url: str, dest_dir: Path) -> list[DownloadedFile]:
        local_path = run_aria2c(url, dest_dir)
        return [
            DownloadedFile(
                local_path=local_path,
                original_filename=local_path.name,
                source_url=url,
                host=self.host_name,
                size_bytes=local_path.stat().st_size,
                sha256=compute_sha256(local_path),
            )
        ]
