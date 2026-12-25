from __future__ import annotations

import logging
import os
import shutil
import subprocess
import tempfile
import zipfile
from collections import defaultdict
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from typing import Iterator

from .planner import (
    ArchiveEntryMeta,
    ArchiveGroup,
    inspect_archive_7z,
    is_archive_path,
    is_multipart_piece,
    resolve_password_candidates,
)
from .timestamps import PreservedTimestamp, apply_file_mtime, read_zipinfo_timestamp

logger = logging.getLogger(__name__)


@dataclass
class ExtractedItem:
    local_path: Path
    path_in_archive: str      # Virtual path preserving nested folders (POSIX '/')
    original_name: str
    mtime: PreservedTimestamp
    cleanup_dir: Path | None = None  # Temporary directory to clean up once processed


def _normalize_virtual_path(raw: str) -> str:
    """Strips dangerous traversal components while preserving original folder structure."""
    parts = [p for p in raw.replace("\\", "/").split("/") if p not in ("", ".", "..")]
    return "/".join(parts)


def iter_extract_group(
    group: ArchiveGroup,
    work_dir: Path,
    link_password: str | None = None,
    common_passwords: list[str] | None = None,
    virtual_prefix: str = "",
    max_nest_depth: int = 4,
) -> Iterator[ExtractedItem]:
    """
    Memory- and disk-safe generator yielding extracted files one at a time (non-solid)
    or per solid block (solid 7z/RAR), recursively unpacking nested archives while preserving
    exact per-file timestamps (`os.utime`) and original folder hierarchy.

    Caller MUST delete/cleanup each yielded file (or cleanup_dir) once uploaded & committed.
    """
    passwords = resolve_password_candidates(link_password, common_passwords or [])

    if group.archive_format == "single_file":
        p = group.entry_file
        st = p.stat()
        dt = datetime.fromtimestamp(st.st_mtime, tz=timezone.utc)
        rel = _normalize_virtual_path(f"{virtual_prefix}/{p.name}" if virtual_prefix else p.name)
        yield ExtractedItem(
            local_path=p,
            path_in_archive=rel,
            original_name=p.name,
            mtime=PreservedTimestamp(dt_utc=dt, raw_value=dt.isoformat(), tz_known=True, source="fs_mtime"),
            cleanup_dir=None,
        )
        return

    # Fast pure-Python file-by-file path for standard single-part ZIP archives.
    if group.archive_format == "zip" and not group.is_multipart:
        try:
            yield from _iter_extract_zip_python(
                group.entry_file,
                work_dir=work_dir,
                passwords=passwords,
                virtual_prefix=virtual_prefix,
                max_nest_depth=max_nest_depth,
            )
            return
        except NotImplementedError:
            # AES-encrypted ZIP or Deflate64 -> transparently fall back to 7z!
            logger.info("ZIP %s uses compression/encryption unsupported by stdlib zipfile; falling back to 7z", group.entry_file.name)
        except RuntimeError as exc:
            if "encrypted" in str(exc).lower() or "password" in str(exc).lower():
                if shutil.which("7z") or shutil.which("7zz"):
                    logger.info("Falling back to 7z for password-protected ZIP %s", group.entry_file.name)
                else:
                    raise
            else:
                raise

    # 7z backend handles multi-part ZIP (.zip.001 / .z01), RAR, multi-part RAR, 7z, solid archives, and AES ZIP.
    yield from _iter_extract_7z(
        group.entry_file,
        work_dir=work_dir,
        passwords=passwords,
        virtual_prefix=virtual_prefix,
        max_nest_depth=max_nest_depth,
    )


def _iter_extract_zip_python(
    zip_path: Path,
    work_dir: Path,
    passwords: list[str | None],
    virtual_prefix: str,
    max_nest_depth: int,
) -> Iterator[ExtractedItem]:
    work_dir.mkdir(parents=True, exist_ok=True)
    supported_methods = {
        zipfile.ZIP_STORED,
        zipfile.ZIP_DEFLATED,
        zipfile.ZIP_BZIP2,
        zipfile.ZIP_LZMA,
    }
    with zipfile.ZipFile(zip_path, "r") as zf:
        infos = [i for i in zf.infolist() if not i.is_dir()]
        # Pre-check compression methods (e.g. AES=99 or Deflate64=9) BEFORE yielding any items
        # so fallback to 7z is clean and never yields partial duplicates.
        if any(i.compress_type not in supported_methods for i in infos):
            raise NotImplementedError("ZIP uses compression/encryption unsupported by stdlib zipfile")
        working_pw: bytes | None = None
        pw_checked = False

        for info in infos:
            rel_inner = _normalize_virtual_path(info.filename)
            if not rel_inner:
                continue
            ts = read_zipinfo_timestamp(zf, info)
            tmp_dir = Path(tempfile.mkdtemp(prefix="mv_entry_", dir=str(work_dir)))
            out_path = tmp_dir / Path(rel_inner).name

            try:
                if not pw_checked and (info.flag_bits & 0x1):
                    # Encrypted entry -> probe passwords
                    working_pw = _probe_zip_password(zf, info, passwords)
                    pw_checked = True

                with zf.open(info, "r", pwd=working_pw) as src, out_path.open("wb") as dst:
                    shutil.copyfileobj(src, dst, length=1024 * 1024)
                apply_file_mtime(out_path, ts)
            except Exception:
                shutil.rmtree(tmp_dir, ignore_errors=True)
                raise

            full_vpath = _normalize_virtual_path(f"{virtual_prefix}/{rel_inner}" if virtual_prefix else rel_inner)
            if max_nest_depth > 0 and is_archive_path(out_path) and not is_multipart_piece(out_path):
                nested_prefix = _strip_archive_ext(full_vpath)
                nested_group = ArchiveGroup(
                    group_key=str(out_path),
                    archive_format=out_path.suffix.lstrip(".").lower(),
                    entry_file=out_path,
                    parts=[out_path],
                    total_size_bytes=out_path.stat().st_size,
                    is_multipart=False,
                )
                try:
                    yield from iter_extract_group(
                        nested_group,
                        work_dir=work_dir,
                        link_password=working_pw.decode("utf-8", errors="ignore") if working_pw else None,
                        common_passwords=[p for p in passwords if p],
                        virtual_prefix=nested_prefix,
                        max_nest_depth=max_nest_depth - 1,
                    )
                finally:
                    shutil.rmtree(tmp_dir, ignore_errors=True)
            else:
                yield ExtractedItem(
                    local_path=out_path,
                    path_in_archive=full_vpath,
                    original_name=Path(rel_inner).name,
                    mtime=ts,
                    cleanup_dir=tmp_dir,
                )


def _probe_zip_password(zf: zipfile.ZipFile, info: zipfile.ZipInfo, passwords: list[str | None]) -> bytes | None:
    for pw in passwords:
        pwd_bytes = pw.encode("utf-8") if pw else None
        try:
            with zf.open(info, "r", pwd=pwd_bytes) as f:
                f.read(64)
            return pwd_bytes
        except NotImplementedError:
            raise
        except RuntimeError:
            continue
    raise RuntimeError(f"Wrong or missing password for ZIP entry {info.filename}")


def _iter_extract_7z(
    archive_path: Path,
    work_dir: Path,
    passwords: list[str | None],
    virtual_prefix: str,
    max_nest_depth: int,
) -> Iterator[ExtractedItem]:
    seven_z = shutil.which("7z") or shutil.which("7zz")
    if not seven_z:
        raise RuntimeError("7z binary not installed (apt-get install -y p7zip-full)")

    is_solid, entries, working_pw = inspect_archive_7z(archive_path, passwords)
    file_entries = [e for e in entries if not e.is_dir]
    if not file_entries:
        return

    pw_flag = f"-p{working_pw or ''}"
    work_dir.mkdir(parents=True, exist_ok=True)

    if not is_solid:
        # Non-solid archive: extract ONE file at a time to minimize disk footprint!
        for entry in file_entries:
            yield from _extract_7z_batch(
                seven_z=seven_z,
                archive_path=archive_path,
                batch=[entry],
                pw_flag=pw_flag,
                work_dir=work_dir,
                passwords=passwords,
                virtual_prefix=virtual_prefix,
                max_nest_depth=max_nest_depth,
            )
    else:
        # Solid 7z/RAR archive: group entries by solid Block index so each block is extracted,
        # processed, uploaded, and immediately deleted before extracting the next solid block.
        blocks: dict[int, list[ArchiveEntryMeta]] = defaultdict(list)
        for entry in file_entries:
            blocks[entry.block_index].append(entry)

        for block_idx in sorted(blocks.keys()):
            yield from _extract_7z_batch(
                seven_z=seven_z,
                archive_path=archive_path,
                batch=blocks[block_idx],
                pw_flag=pw_flag,
                work_dir=work_dir,
                passwords=passwords,
                virtual_prefix=virtual_prefix,
                max_nest_depth=max_nest_depth,
            )


def _extract_7z_batch(
    seven_z: str,
    archive_path: Path,
    batch: list[ArchiveEntryMeta],
    pw_flag: str,
    work_dir: Path,
    passwords: list[str | None],
    virtual_prefix: str,
    max_nest_depth: int,
) -> Iterator[ExtractedItem]:
    batch_dir = Path(tempfile.mkdtemp(prefix="mv_7z_", dir=str(work_dir)))
    list_file = batch_dir / "_extract_list.txt"
    env = os.environ.copy()
    env["TZ"] = "UTC"
    try:
        list_file.write_text("\n".join(e.path_in_archive for e in batch), encoding="utf-8")
        # Try working pw_flag first; if extraction fails due to data password mismatch, fall back across all candidates.
        pw_flags = [pw_flag]
        for cand in passwords:
            f = f"-p{cand or ''}"
            if f not in pw_flags:
                pw_flags.append(f)

        proc = None
        for pf in pw_flags:
            cmd = [
                seven_z,
                "x",
                "-y",
                "-aoa",
                "-scsUTF-8",
                pf,
                f"-o{batch_dir}",
                str(archive_path),
                f"@{list_file}",
            ]
            proc = subprocess.run(cmd, capture_output=True, text=True, check=False, env=env)
            if proc.returncode == 0:
                break
        if proc is None or proc.returncode != 0:
            err_tail = (proc.stderr[-600:] if proc else "") or (proc.stdout[-600:] if proc else "")
            raise RuntimeError(f"7z extract failed (exit {proc.returncode if proc else -1}): {err_tail}")

        batch_root = batch_dir.resolve()
        for entry in batch:
            rel_inner = _normalize_virtual_path(entry.path_in_archive)
            if not rel_inner:
                continue
            extracted_path = batch_dir / Path(rel_inner)
            if not extracted_path.exists():
                continue
            # Zip-slip guard: never yield paths outside batch_dir.
            if not extracted_path.resolve().is_relative_to(batch_root):
                logger.warning("Blocked unsafe archive entry path outside extraction root: %s", entry.path_in_archive)
                continue
            apply_file_mtime(extracted_path, entry.mtime)
            full_vpath = _normalize_virtual_path(f"{virtual_prefix}/{rel_inner}" if virtual_prefix else rel_inner)

            if max_nest_depth > 0 and is_archive_path(extracted_path) and not is_multipart_piece(extracted_path):
                nested_prefix = _strip_archive_ext(full_vpath)
                nested_group = ArchiveGroup(
                    group_key=str(extracted_path),
                    archive_format=extracted_path.suffix.lstrip(".").lower(),
                    entry_file=extracted_path,
                    parts=[extracted_path],
                    total_size_bytes=extracted_path.stat().st_size,
                    is_multipart=False,
                )
                try:
                    yield from iter_extract_group(
                        nested_group,
                        work_dir=work_dir,
                        common_passwords=[p for p in passwords if p],
                        virtual_prefix=nested_prefix,
                        max_nest_depth=max_nest_depth - 1,
                    )
                finally:
                    extracted_path.unlink(missing_ok=True)
            else:
                try:
                    yield ExtractedItem(
                        local_path=extracted_path,
                        path_in_archive=full_vpath,
                        original_name=extracted_path.name,
                        mtime=entry.mtime,
                        cleanup_dir=None,  # file unlinked immediately on yield resume; batch_dir removed in finally
                    )
                finally:
                    # Free solid-block disk space immediately after each file is ingested!
                    extracted_path.unlink(missing_ok=True)
    finally:
        shutil.rmtree(batch_dir, ignore_errors=True)


def _strip_archive_ext(vpath: str) -> str:
    lower = vpath.lower()
    for ext in (".zip", ".rar", ".7z", ".tar", ".tgz"):
        if lower.endswith(ext):
            return vpath[: -len(ext)]
    return vpath
