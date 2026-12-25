from __future__ import annotations

import hashlib
import logging
import re
import shutil
import subprocess
import time
from abc import ABC, abstractmethod
from dataclasses import dataclass, field
from pathlib import Path
from urllib.parse import unquote, urlparse

import requests

logger = logging.getLogger(__name__)


@dataclass
class DownloadedFile:
    local_path: Path
    original_filename: str
    source_url: str
    host: str
    size_bytes: int
    sha256: str = ""
    expected_size: int | None = None
    expected_sha256: str | None = None
    extra: dict[str, str] = field(default_factory=dict)


def detect_host(url: str) -> str:
    """Identifies hosting provider from a pasted link."""
    parsed = urlparse(url.strip())
    host = (parsed.netloc or "").lower().split(":")[0]
    if host.startswith("www."):
        host = host[4:]

    if host == "pixeldrain.com" or host.endswith(".pixeldrain.com"):
        return "pixeldrain"
    if host == "gofile.io" or host.endswith(".gofile.io"):
        return "gofile"
    if host in ("mega.nz", "mega.co.nz") or host.endswith(".mega.nz"):
        return "mega"
    if host in ("buzzheavier.com", "bzzhr.co", "fuckingfast.net") or host.endswith(".buzzheavier.com"):
        return "buzzheavier"
    if host == "workupload.com" or host.endswith(".workupload.com"):
        return "workupload"
    if host in ("catbox.moe", "files.catbox.moe", "litterbox.catbox.moe", "litter.catbox.moe"):
        return "catbox"
    if parsed.scheme in ("http", "https"):
        return "direct"
    return "unknown"


def sanitize_filename(name: str, fallback: str = "download.bin") -> str:
    cleaned = re.sub(r'[<>:"/\\|?*\x00-\x1f]', "_", name.strip())
    cleaned = cleaned.strip(". ")
    return cleaned or fallback


def compute_sha256(path: Path, chunk_size: int = 1024 * 1024) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        while chunk := f.read(chunk_size):
            h.update(chunk)
    return h.hexdigest()


def verify_download(path: Path, expected_size: int | None = None, expected_sha256: str | None = None) -> str:
    if not path.exists():
        raise FileNotFoundError(f"Downloaded file missing: {path}")
    actual_size = path.stat().st_size
    if expected_size is not None and expected_size > 0 and actual_size != expected_size:
        raise ValueError(f"Size mismatch for {path.name}: expected {expected_size} bytes, got {actual_size}")
    digest = compute_sha256(path)
    if expected_sha256 and digest.lower() != expected_sha256.lower():
        raise ValueError(f"SHA256 mismatch for {path.name}: expected {expected_sha256}, got {digest}")
    return digest


def run_aria2c(
    url: str,
    dest_dir: Path,
    filename: str | None = None,
    headers: dict[str, str] | None = None,
    connections: int = 8,
    max_retries: int = 4,
) -> Path:
    """Downloads a direct URL using multi-connection resumable aria2c (or requests fallback if aria2c is missing)."""
    dest_dir.mkdir(parents=True, exist_ok=True)
    safe_name = sanitize_filename(filename) if filename else None

    if shutil.which("aria2c"):
        cmd = [
            "aria2c",
            "--continue=true",
            f"--max-connection-per-server={connections}",
            f"--split={connections}",
            "--min-split-size=4M",
            "--file-allocation=none",
            "--auto-file-renaming=false",
            "--allow-overwrite=true",
            "--retry-wait=3",
            "--max-tries=5",
            "--summary-interval=2",
            "--console-log-level=warn",
            "--show-console-readout=true",
            "--dir",
            str(dest_dir),
        ]
        if safe_name:
            cmd.extend(["--out", safe_name])
        else:
            cmd.append("--content-disposition-default-utf8=true")
        for k, v in (headers or {}).items():
            cmd.extend(["--header", f"{k}: {v}"])
        cmd.append(url)

        before_snapshot = {
            p.name: (p.stat().st_mtime_ns, p.stat().st_size)
            for p in dest_dir.iterdir()
            if p.is_file() and not p.name.endswith(".aria2")
        }

        last_err: Exception | None = None
        t0 = time.monotonic()
        label = safe_name or url
        logger.info("[download] aria2c starting -> %s (%s)", label, dest_dir)
        for attempt in range(1, max_retries + 1):
            try:
                proc = subprocess.Popen(
                    cmd,
                    stdout=subprocess.PIPE,
                    stderr=subprocess.STDOUT,
                    text=True,
                    encoding="utf-8",
                    errors="replace",
                    bufsize=1,
                )
                tail_lines: list[str] = []
                last_log_t = 0.0
                if proc.stdout is not None:
                    buf = ""
                    while True:
                        ch = proc.stdout.read(256)
                        if not ch:
                            break
                        buf += ch
                        while "\r" in buf or "\n" in buf:
                            idx_r = buf.find("\r")
                            idx_n = buf.find("\n")
                            idxs = [i for i in (idx_r, idx_n) if i != -1]
                            cut = min(idxs)
                            line = buf[:cut].strip()
                            buf = buf[cut + 1 :]
                            if not line:
                                continue
                            tail_lines.append(line)
                            if len(tail_lines) > 30:
                                tail_lines.pop(0)
                            # Stream live speed/progress lines (e.g. `[#abc 120MiB/1GiB(12%) CN:8 DL:85MiB ETA:10s]`)
                            if ("DL:" in line or "ETA:" in line or "MiB/s" in line or "KiB/s" in line) and (
                                time.monotonic() - last_log_t >= 2.0
                            ):
                                logger.info("[download] %s: %s", label, line)
                                last_log_t = time.monotonic()
                    if buf.strip():
                        tail_lines.append(buf.strip())
                returncode = proc.wait()
                if returncode == 0:
                    def _log_done(p: Path) -> Path:
                        elapsed = max(0.01, time.monotonic() - t0)
                        mb = p.stat().st_size / (1024 * 1024)
                        logger.info("[download] Finished %s (%.1f MB in %.1fs, avg %.1f MB/s)", p.name, mb, elapsed, mb / elapsed)
                        return p

                    if safe_name:
                        out = dest_dir / safe_name
                        if out.exists():
                            return _log_done(out)
                    # Prefer newly created or updated files compared to pre-run snapshot.
                    changed = [
                        p
                        for p in dest_dir.iterdir()
                        if p.is_file()
                        and not p.name.endswith(".aria2")
                        and before_snapshot.get(p.name) != (p.stat().st_mtime_ns, p.stat().st_size)
                    ]
                    if changed:
                        changed.sort(key=lambda p: p.stat().st_mtime_ns, reverse=True)
                        return _log_done(changed[0])
                    candidates = sorted(
                        (p for p in dest_dir.iterdir() if p.is_file() and not p.name.endswith(".aria2")),
                        key=lambda p: p.stat().st_mtime_ns,
                        reverse=True,
                    )
                    if candidates:
                        return _log_done(candidates[0])
                    raise RuntimeError("aria2c exited 0 but output file not found")
                err_tail = "\n".join(tail_lines[-10:])[-600:]
                last_err = RuntimeError(f"aria2c exit {returncode}: {err_tail}")
            except Exception as exc:
                last_err = exc
            if attempt < max_retries:
                time.sleep(min(2**attempt, 16))
        raise RuntimeError(f"aria2c failed for {url}: {last_err}")

    # Pure-Python resumable Range fallback when aria2c is not installed.
    return _requests_resumable_download(url, dest_dir, safe_name, headers or {}, max_retries=max_retries)


def _requests_resumable_download(
    url: str,
    dest_dir: Path,
    filename: str | None,
    headers: dict[str, str],
    max_retries: int = 4,
) -> Path:
    session = requests.Session()
    req_headers = {"User-Agent": "MediaVault-Colab/1.0", **headers}
    out_path = dest_dir / (filename or sanitize_filename(Path(urlparse(url).path).name or "download.bin"))

    last_err: Exception | None = None
    for attempt in range(1, max_retries + 1):
        try:
            existing = out_path.stat().st_size if out_path.exists() else 0
            h = dict(req_headers)
            if existing > 0:
                h["Range"] = f"bytes={existing}-"
            with session.get(url, headers=h, stream=True, timeout=(15, 120)) as resp:
                if resp.status_code == 416 and existing > 0:
                    return out_path
                resp.raise_for_status()
                if filename is None:
                    cd = resp.headers.get("Content-Disposition", "")
                    m = re.search(r'filename\*?=(?:UTF-8\'\')?"?([^";]+)"?', cd, re.I)
                    if m:
                        resolved_name = sanitize_filename(unquote(m.group(1)))
                        out_path = dest_dir / resolved_name
                        filename = resolved_name
                mode = "ab" if resp.status_code == 206 and existing > 0 else "wb"
                cl_raw = resp.headers.get("Content-Length")
                rem_total = int(cl_raw) if (cl_raw and cl_raw.isdigit()) else 0
                total_bytes = (existing + rem_total) if (mode == "ab" and rem_total) else rem_total
                written = existing if mode == "ab" else 0
                t_start = time.monotonic()
                t_last = t_start
                bytes_last = written
                with out_path.open(mode) as f:
                    for chunk in resp.iter_content(chunk_size=1024 * 1024):
                        if chunk:
                            f.write(chunk)
                            written += len(chunk)
                            now = time.monotonic()
                            if now - t_last >= 2.0:
                                inst_mb_s = (written - bytes_last) / (1024 * 1024) / max(0.01, now - t_last)
                                if total_bytes > 0:
                                    pct = written / total_bytes * 100.0
                                    eta = (total_bytes - written) / max(1.0, inst_mb_s * 1024 * 1024)
                                    logger.info(
                                        "[download] %s: %.1f/%.1f MB (%.1f%%) @ %.1f MB/s (ETA %.0fs)",
                                        out_path.name,
                                        written / (1024 * 1024),
                                        total_bytes / (1024 * 1024),
                                        pct,
                                        inst_mb_s,
                                        eta,
                                    )
                                else:
                                    logger.info("[download] %s: %.1f MB @ %.1f MB/s", out_path.name, written / (1024 * 1024), inst_mb_s)
                                t_last = now
                                bytes_last = written
                elapsed = max(0.01, time.monotonic() - t_start)
                logger.info(
                    "[download] Finished %s (%.1f MB in %.1fs, avg %.1f MB/s)",
                    out_path.name,
                    written / (1024 * 1024),
                    elapsed,
                    written / (1024 * 1024) / elapsed,
                )
            return out_path
        except Exception as exc:
            last_err = exc
            if attempt < max_retries:
                time.sleep(min(2**attempt, 16))
    raise RuntimeError(f"Download failed for {url}: {last_err}")


def head_content_length(url: str, headers: dict[str, str] | None = None, timeout: int = 15) -> int | None:
    """Best-effort HTTP HEAD Content-Length probe returning byte size or None."""
    resp = None
    try:
        req_headers = {"User-Agent": "MediaVault-Colab/1.0", "Accept-Encoding": "identity", **(headers or {})}
        resp = requests.head(url, headers=req_headers, allow_redirects=True, timeout=timeout)
        if 200 <= resp.status_code < 400:
            raw = resp.headers.get("Content-Length")
            if raw is not None:
                text = str(raw).strip()
                if text.isdigit():
                    val = int(text)
                    return val if val > 0 else None
    except Exception:
        return None
    finally:
        close_fn = getattr(resp, "close", None)
        if callable(close_fn):
            try:
                close_fn()
            except Exception:
                pass
    return None


class BaseDownloader(ABC):
    host_name: str = "unknown"

    def estimate_size(self, url: str) -> int | None:
        """Optional best-effort pre-download total byte size estimate, or None when unknown."""
        return None

    @abstractmethod
    def download(self, url: str, dest_dir: Path) -> list[DownloadedFile]:
        """Downloads one or more files from URL into dest_dir."""
