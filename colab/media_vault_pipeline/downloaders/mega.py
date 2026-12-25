from __future__ import annotations

import hashlib
import shutil
import subprocess
from pathlib import Path

from .base import BaseDownloader, DownloadedFile, compute_sha256


class MegaDownloader(BaseDownloader):
    """MEGA downloader backed by megatools (megadl) or megacmd (mega-get)."""

    host_name = "mega"

    def download(self, url: str, dest_dir: Path) -> list[DownloadedFile]:
        # Isolate each MEGA URL into its own subfolder so multiple links in one collection never collide on re-run.
        url_tag = hashlib.sha256(url.strip().encode("utf-8")).hexdigest()[:12]
        sub_dir = dest_dir / f"mega_{url_tag}"
        sub_dir.mkdir(parents=True, exist_ok=True)
        before = {p.resolve() for p in sub_dir.rglob("*") if p.is_file()}

        if shutil.which("mega-get"):
            cmd = ["mega-get", url, str(sub_dir)]
        elif shutil.which("megadl"):
            cmd = ["megadl", "--path", str(sub_dir), url]
        elif shutil.which("megatools"):
            cmd = ["megatools", "dl", "--path", str(sub_dir), url]
        else:
            raise RuntimeError("Neither mega-get nor megadl/megatools is installed (apt-get install -y megatools)")

        proc = subprocess.run(cmd, capture_output=True, text=True, check=False)
        if proc.returncode != 0:
            raise RuntimeError(f"MEGA download failed (exit {proc.returncode}): {proc.stderr[-800:]}")

        after = [p for p in sub_dir.rglob("*") if p.is_file() and p.resolve() not in before]
        if not after:
            # Handle idempotent re-run where file already existed inside this URL's isolated directory.
            after = [p for p in sub_dir.rglob("*") if p.is_file()]

        results: list[DownloadedFile] = []
        for p in sorted(after):
            results.append(
                DownloadedFile(
                    local_path=p,
                    original_filename=p.name,
                    source_url=url,
                    host=self.host_name,
                    size_bytes=p.stat().st_size,
                    sha256=compute_sha256(p),
                )
            )
        return results
