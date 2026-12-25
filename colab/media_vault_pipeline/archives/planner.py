from __future__ import annotations

import os
import re
import shutil
import subprocess
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from .timestamps import PreservedTimestamp, parse_7z_slt_timestamp

ARCHIVE_SINGLE_EXTS = {".zip", ".rar", ".7z", ".tar", ".tgz", ".tbz2"}

# Multi-part patterns: (regex, group_format, part_number_group)
_MULTIPART_PATTERNS: list[tuple[re.Pattern[str], str]] = [
    # foo.zip.001, foo.7z.001, foo.rar.001
    (re.compile(r"^(?P<base>.+\.(?P<fmt>zip|7z|rar))\.(?P<part>\d{3,4})$", re.I), "numeric_split"),
    # foo.part01.rar, foo.part1.rar
    (re.compile(r"^(?P<base>.+?)\.part(?P<part>\d+)\.rar$", re.I), "rar_part"),
    # foo.z01, foo.z02 (companion to foo.zip)
    (re.compile(r"^(?P<base>.+?)\.z(?P<part>\d{2,3})$", re.I), "zip_zxx"),
    # foo.r00, foo.r01 (companion to foo.rar)
    (re.compile(r"^(?P<base>.+?)\.r(?P<part>\d{2,3})$", re.I), "rar_rxx"),
]


@dataclass
class ArchiveGroup:
    group_key: str
    archive_format: str  # zip, rar, 7z, single_file
    entry_file: Path     # Primary file passed to zipfile / 7z (e.g. .001, .part01.rar, .zip)
    parts: list[Path]
    total_size_bytes: int
    is_multipart: bool
    is_solid: bool = False
    use_drive_staging: bool = False


@dataclass
class ArchiveEntryMeta:
    path_in_archive: str
    size_bytes: int
    is_dir: bool
    mtime: PreservedTimestamp
    block_index: int = 0
    encrypted: bool = False


def is_multipart_piece(path: Path) -> bool:
    name = path.name
    for pat, _ in _MULTIPART_PATTERNS:
        if pat.match(name):
            return True
    return False


def is_archive_path(path: Path) -> bool:
    name = path.name
    lower = name.lower()
    if any(lower.endswith(ext) for ext in ARCHIVE_SINGLE_EXTS):
        return True
    return is_multipart_piece(path)


def _utc_subprocess_env() -> dict[str, str]:
    env = os.environ.copy()
    env["TZ"] = "UTC"
    return env


def group_archive_files(paths: list[Path], staging_threshold_gb: float = 150.0) -> list[ArchiveGroup]:
    """
    Groups multi-part archives (.zip.001/.002, .z01/.zip, .part01.rar, .r00/.rar, .7z.001)
    so each logical archive is extracted once from its primary volume.
    Non-archive files are kept as 'single_file' groups so non-media/direct files are never lost.
    """
    groups: dict[str, dict] = {}
    zxx_bases: set[str] = set()
    rxx_bases: set[str] = set()

    # First pass: spot .z01 / .r00 bases so companion .zip/.rar joins the same multi-part group.
    for p in paths:
        for pat, kind in _MULTIPART_PATTERNS:
            m = pat.match(p.name)
            if m:
                if kind == "zip_zxx":
                    zxx_bases.add((str(p.parent / m.group("base"))).lower())
                elif kind == "rar_rxx":
                    rxx_bases.add((str(p.parent / m.group("base"))).lower())

    for p in sorted(paths, key=lambda x: x.name.lower()):
        name = p.name
        matched = False

        for pat, kind in _MULTIPART_PATTERNS:
            m = pat.match(name)
            if not m:
                continue
            matched = True
            base_path = str(p.parent / m.group("base"))
            part_num = int(m.group("part"))
            if kind == "numeric_split":
                fmt = m.group("fmt").lower()
                gkey = f"{base_path.lower()}::split::{fmt}"
                sort_key = (0, part_num, name.lower())
            elif kind == "rar_part":
                fmt = "rar"
                gkey = f"{base_path.lower()}::rarpart"
                sort_key = (0, part_num, name.lower())
            elif kind == "zip_zxx":
                fmt = "zip"
                gkey = f"{base_path.lower()}::zipzxx"
                sort_key = (0, part_num, name.lower())
            else:  # rar_rxx
                fmt = "rar"
                gkey = f"{base_path.lower()}::rarrxx"
                sort_key = (1, part_num, name.lower())

            grp = groups.setdefault(gkey, {"fmt": fmt, "parts": [], "kind": kind})
            grp["parts"].append((sort_key, p))
            break

        if matched:
            continue

        stem_full = str(p.parent / p.stem).lower()
        suffix = p.suffix.lower()
        if suffix == ".zip" and stem_full in zxx_bases:
            gkey = f"{stem_full}::zipzxx"
            grp = groups.setdefault(gkey, {"fmt": "zip", "parts": [], "kind": "zip_zxx"})
            # For .z01 + .zip, .zip holds the central directory and is the entry file!
            grp["parts"].append(((999999, 0, name.lower()), p))
            grp["entry_override"] = p
        elif suffix == ".rar" and stem_full in rxx_bases:
            gkey = f"{stem_full}::rarrxx"
            grp = groups.setdefault(gkey, {"fmt": "rar", "parts": [], "kind": "rar_rxx"})
            # For .rar + .r00, .rar is the entry file!
            grp["parts"].append(((0, 0, name.lower()), p))
            grp["entry_override"] = p
        elif suffix in ARCHIVE_SINGLE_EXTS:
            fmt = suffix.lstrip(".")
            gkey = f"{str(p).lower()}::single"
            groups[gkey] = {"fmt": fmt, "parts": [((0, 0, name.lower()), p)], "kind": "single"}
        else:
            gkey = f"{str(p).lower()}::rawfile"
            groups[gkey] = {"fmt": "single_file", "parts": [((0, 0, name.lower()), p)], "kind": "rawfile"}

    threshold_bytes = int(staging_threshold_gb * (1024**3))
    result: list[ArchiveGroup] = []
    for gkey, data in groups.items():
        sorted_parts = [p for _, p in sorted(data["parts"], key=lambda x: x[0])]
        entry = data.get("entry_override") or sorted_parts[0]
        total_size = sum(p.stat().st_size for p in sorted_parts if p.exists())
        result.append(
            ArchiveGroup(
                group_key=gkey,
                archive_format=data["fmt"],
                entry_file=entry,
                parts=sorted_parts,
                total_size_bytes=total_size,
                is_multipart=len(sorted_parts) > 1,
                use_drive_staging=total_size > threshold_bytes,
            )
        )
    return result


def parse_7z_slt_output(stdout: str) -> tuple[bool, list[ArchiveEntryMeta]]:
    """Parses `7z l -slt` technical listing into (is_solid, list[ArchiveEntryMeta])."""
    is_solid = False
    entries: list[ArchiveEntryMeta] = []

    # Archive header appears before the '----------' separator; entry blocks follow after it.
    parts = stdout.split("----------", 1)
    header = parts[0]
    for line in header.splitlines():
        if line.strip().startswith("Solid ="):
            val = line.split("=", 1)[1].strip()
            if val == "+":
                is_solid = True

    if len(parts) < 2:
        return is_solid, entries

    body = parts[1].strip()
    if not body:
        return is_solid, entries

    for block in re.split(r"\r?\n\r?\n", body):
        kv: dict[str, str] = {}
        for line in block.splitlines():
            if " = " in line:
                k, v = line.split(" = ", 1)
                k = k.strip()
                # Preserve exact whitespace inside Path so `7z x @list` can locate entries with spaces.
                kv[k] = v.rstrip("\r\n") if k == "Path" else v.strip()
        p = kv.get("Path")
        if not p:
            continue
        is_dir = kv.get("Folder") == "+" or kv.get("Attributes", "").startswith("D")
        try:
            size = int(kv.get("Size") or 0)
        except ValueError:
            size = 0
        blk = int(kv.get("Block") or 0) if kv.get("Block", "").isdigit() else 0
        encrypted = kv.get("Encrypted") == "+"
        ts = parse_7z_slt_timestamp(kv.get("Modified", ""))
        entries.append(
            ArchiveEntryMeta(
                path_in_archive=p.replace("\\", "/"),
                size_bytes=size,
                is_dir=is_dir,
                mtime=ts,
                block_index=blk,
                encrypted=encrypted,
            )
        )

    return is_solid, entries


def resolve_password_candidates(link_password: str | None, common_passwords: list[str]) -> list[str | None]:
    """Builds ordered password candidates: no password -> link password -> common password list (deduplicated)."""
    candidates: list[str | None] = [None]
    seen: set[str] = set()
    if link_password:
        candidates.append(link_password)
        seen.add(link_password)
    for pw in common_passwords:
        if pw and pw not in seen:
            candidates.append(pw)
            seen.add(pw)
    return candidates


def probe_7z_data_password(
    seven_z: str,
    archive_path: Path,
    sample_entry_path: str,
    passwords: list[str | None],
) -> str | None:
    """
    Tests candidate passwords against an encrypted entry's payload using `7z t`.
    Critical for archives where file headers are unencrypted (`7z l` succeeds with empty password)
    but file contents require a password!
    """
    env = _utc_subprocess_env()
    last_err = ""
    for pw in passwords:
        cmd = [
            seven_z,
            "t",
            "-y",
            "-scsUTF-8",
            f"-p{pw or ''}",
            str(archive_path),
            sample_entry_path,
        ]
        proc = subprocess.run(cmd, capture_output=True, text=True, check=False, env=env)
        if proc.returncode == 0:
            return pw
        last_err = proc.stderr[-400:] or proc.stdout[-400:]
    raise RuntimeError(f"Wrong or missing password for encrypted entry {sample_entry_path} in {archive_path.name}: {last_err}")


def inspect_archive_7z(archive_path: Path, passwords: list[str | None]) -> tuple[bool, list[ArchiveEntryMeta], str | None]:
    """
    Runs `7z l -slt` with TZ=UTC trying candidate passwords in order to list entries, solid flag,
    and working password (including probing data encryption when headers are unencrypted).
    """
    seven_z = shutil.which("7z") or shutil.which("7zz")
    if not seven_z:
        raise RuntimeError("7z binary not installed (apt-get install -y p7zip-full)")

    env = _utc_subprocess_env()
    last_err = ""
    for pw in passwords:
        cmd = [seven_z, "l", "-slt", "-scsUTF-8", f"-p{pw or ''}", str(archive_path)]
        proc = subprocess.run(cmd, capture_output=True, text=True, check=False, env=env)
        if proc.returncode == 0:
            is_solid, entries = parse_7z_slt_output(proc.stdout)
            working_pw = pw
            # If headers were unencrypted (pw is None) but entries are encrypted, probe the real password now!
            enc_file = next((e for e in entries if not e.is_dir and e.encrypted), None)
            if enc_file is not None and working_pw is None:
                non_empty_candidates = [p for p in passwords if p] + [None]
                working_pw = probe_7z_data_password(seven_z, archive_path, enc_file.path_in_archive, non_empty_candidates)
            return is_solid, entries, working_pw
        last_err = proc.stderr[-400:] or proc.stdout[-400:]
    raise RuntimeError(f"Failed to list archive {archive_path.name} with provided passwords: {last_err}")


def summarize_archive_entries(group: ArchiveGroup, passwords: list[str | None], max_entries: int = 2000) -> tuple[bool, list[dict[str, Any]]]:
    """Lists archive entry metadata for storing in `archives.entries_json` without extracting bytes."""
    import zipfile

    if group.archive_format == "single_file":
        return False, []

    if group.archive_format == "zip" and not group.is_multipart:
        try:
            with zipfile.ZipFile(group.entry_file, "r") as zf:
                out = []
                for info in zf.infolist():
                    if info.is_dir():
                        continue
                    out.append({"path": info.filename, "size": info.file_size})
                    if len(out) >= max_entries:
                        break
                return False, out
        except Exception:
            pass

    if shutil.which("7z") or shutil.which("7zz"):
        try:
            is_solid, entries, _ = inspect_archive_7z(group.entry_file, passwords)
            out = [
                {"path": e.path_in_archive, "size": e.size_bytes, "mtime": e.mtime.raw_value}
                for e in entries
                if not e.is_dir
            ][:max_entries]
            return is_solid, out
        except Exception:
            pass
    return group.is_solid, []
