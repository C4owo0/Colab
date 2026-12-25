from __future__ import annotations

import hashlib
import re
from pathlib import Path

import requests

from .base import BaseDownloader, DownloadedFile, run_aria2c, sanitize_filename, verify_download


class GofileDownloader(BaseDownloader):
    """Gofile API downloader using guest account token + content recursion + Cookie-authenticated aria2c."""

    host_name = "gofile"

    def __init__(self, password: str | None = None):
        self.password = password
        self._wt = "4fd6sg89d7s6"

    @staticmethod
    def extract_content_id(url: str) -> str:
        m = re.search(r"gofile\.io/d/([A-Za-z0-9_-]+)", url)
        if not m:
            raise ValueError(f"Unrecognized Gofile URL: {url}")
        return m.group(1)

    def _create_guest_token(self, session: requests.Session) -> str:
        resp = session.post("https://api.gofile.io/accounts", timeout=20)
        resp.raise_for_status()
        data = resp.json()
        if data.get("status") != "ok":
            raise RuntimeError(f"Gofile guest account error: {data}")
        return data["data"]["token"]

    def _fetch_wt(self, session: requests.Session) -> str:
        try:
            js = session.get("https://gofile.io/dist/js/config.js", timeout=15).text
            m = re.search(r'appdata\.wt\s*=\s*["\']([^"\']+)["\']', js)
            if m:
                return m.group(1)
        except Exception:
            pass
        return self._wt

    def _collect_files(
        self,
        session: requests.Session,
        content_id: str,
        token: str,
        wt: str,
        rel_dir: Path,
    ) -> list[tuple[Path, dict]]:
        params = {"wt": wt}
        if self.password:
            params["password"] = hashlib.sha256(self.password.encode("utf-8")).hexdigest()
        resp = session.get(
            f"https://api.gofile.io/contents/{content_id}",
            params=params,
            headers={"Authorization": f"Bearer {token}", "X-Website-Token": wt},
            timeout=25,
        )
        resp.raise_for_status()
        payload = resp.json()
        if payload.get("status") != "ok":
            raise RuntimeError(f"Gofile content error for {content_id}: {payload}")

        node = payload["data"]
        out: list[tuple[Path, dict]] = []
        if node.get("type") == "file":
            out.append((rel_dir, node))
            return out

        children = node.get("children") or {}
        for child in children.values():
            ctype = child.get("type")
            if ctype == "file":
                out.append((rel_dir, child))
            elif ctype == "folder":
                sub = rel_dir / sanitize_filename(child.get("name") or child.get("id", "folder"))
                out.extend(self._collect_files(session, child["id"], token, wt, sub))
        return out

    def estimate_size(self, url: str) -> int | None:
        try:
            content_id = self.extract_content_id(url)
            session = requests.Session()
            session.headers["User-Agent"] = "Mozilla/5.0 (compatible; MediaVault-Colab/1.0)"
            token = self._create_guest_token(session)
            wt = self._fetch_wt(session)
            items = self._collect_files(session, content_id, token, wt, Path("."))
            total = sum(int(meta.get("size") or 0) for _, meta in items)
            return total if total > 0 else None
        except Exception:
            return None

    def download(self, url: str, dest_dir: Path) -> list[DownloadedFile]:
        content_id = self.extract_content_id(url)
        session = requests.Session()
        session.headers["User-Agent"] = "Mozilla/5.0 (compatible; MediaVault-Colab/1.0)"
        token = self._create_guest_token(session)
        wt = self._fetch_wt(session)

        items = self._collect_files(session, content_id, token, wt, Path("."))
        results: list[DownloadedFile] = []
        headers = {"Cookie": f"accountToken={token}"}
        for rel_dir, meta in items:
            dl_link = meta.get("link") or meta.get("directLink")
            if not dl_link:
                continue
            fname = sanitize_filename(meta.get("name") or "file.bin")
            target_dir = dest_dir / rel_dir
            local_path = run_aria2c(dl_link, target_dir, filename=fname, headers=headers)
            expected_size = int(meta.get("size") or 0) or None
            digest = verify_download(local_path, expected_size=expected_size)
            results.append(
                DownloadedFile(
                    local_path=local_path,
                    original_filename=fname,
                    source_url=url,
                    host=self.host_name,
                    size_bytes=local_path.stat().st_size,
                    sha256=digest,
                    expected_size=expected_size,
                )
            )
        return results
