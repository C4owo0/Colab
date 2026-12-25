from __future__ import annotations

import os
import struct
import zipfile
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path

_NTFS_EPOCH_OFFSET_SEC = 11644473600  # seconds between 1601-01-01 and 1970-01-01


@dataclass(frozen=True)
class PreservedTimestamp:
    dt_utc: datetime | None
    raw_value: str
    tz_known: bool
    source: str  # zip_0x5455, zip_ntfs, zip_0x5855, zip_dos_local, 7z_utc, fs_mtime

    def epoch_seconds(self) -> float | None:
        if self.dt_utc is None:
            return None
        return self.dt_utc.timestamp()


def parse_zip_extra_timestamp(extra: bytes) -> PreservedTimestamp | None:
    """
    Parses ZIP central/local extra fields to recover true UTC timestamps:
      - 0x5455: Extended Timestamp (Unix UTC seconds)
      - 0x000a: NTFS Timestamp (100ns ticks since 1601-01-01 UTC)
      - 0x5855: Info-ZIP Unix Timestamp (Unix UTC seconds)
    """
    pos = 0
    total = len(extra)
    ntfs_fallback: PreservedTimestamp | None = None
    unix_fallback: PreservedTimestamp | None = None

    while pos + 4 <= total:
        header_id, data_size = struct.unpack_from("<HH", extra, pos)
        pos += 4
        if pos + data_size > total:
            break
        block = extra[pos : pos + data_size]
        pos += data_size

        if header_id == 0x5455 and len(block) >= 5:
            flags = block[0]
            if flags & 0x01:  # ModTime present
                (mtime_unix,) = struct.unpack_from("<I", block, 1)
                try:
                    dt = datetime.fromtimestamp(mtime_unix, tz=timezone.utc)
                    return PreservedTimestamp(
                        dt_utc=dt,
                        raw_value=dt.isoformat(),
                        tz_known=True,
                        source="zip_0x5455",
                    )
                except (OverflowError, OSError, ValueError):
                    pass
        elif header_id == 0x000A and len(block) >= 32:
            # 4 bytes reserved, then tag/size pairs; tag 0x0001 size 24 -> Mtime, Atime, Ctime
            sub_pos = 4
            while sub_pos + 4 <= len(block):
                tag, tag_size = struct.unpack_from("<HH", block, sub_pos)
                sub_pos += 4
                if sub_pos + tag_size > len(block):
                    break
                if tag == 0x0001 and tag_size >= 8:
                    (mtime_100ns,) = struct.unpack_from("<Q", block, sub_pos)
                    unix_sec = (mtime_100ns / 10_000_000.0) - _NTFS_EPOCH_OFFSET_SEC
                    if unix_sec > 0:
                        try:
                            dt = datetime.fromtimestamp(unix_sec, tz=timezone.utc)
                            ntfs_fallback = PreservedTimestamp(
                                dt_utc=dt,
                                raw_value=dt.isoformat(),
                                tz_known=True,
                                source="zip_ntfs",
                            )
                        except (OverflowError, OSError, ValueError):
                            pass
                sub_pos += tag_size
        elif header_id == 0x5855 and len(block) >= 8:
            _atime, mtime_unix = struct.unpack_from("<II", block, 0)
            try:
                dt = datetime.fromtimestamp(mtime_unix, tz=timezone.utc)
                unix_fallback = PreservedTimestamp(
                    dt_utc=dt,
                    raw_value=dt.isoformat(),
                    tz_known=True,
                    source="zip_0x5855",
                )
            except (OverflowError, OSError, ValueError):
                pass

    return ntfs_fallback or unix_fallback


def read_zipinfo_timestamp(zf: zipfile.ZipFile, info: zipfile.ZipInfo) -> PreservedTimestamp:
    """
    Reads the most authoritative timestamp for a ZipInfo entry:
    1) Central directory extra field (0x5455 / 0x000a / 0x5855)
    2) Local file header extra field (some zip tools only write 0x5455 in local header!)
    3) DOS date_time tuple (explicitly marked tz_known=False)
    """
    ts = parse_zip_extra_timestamp(info.extra)
    if ts is not None:
        return ts

    # Inspect local file header extra field directly when available.
    try:
        fp = zf.fp
        if fp is not None and hasattr(fp, "seek"):
            saved = fp.tell()
            try:
                fp.seek(info.header_offset)
                lfh = fp.read(30)
                if len(lfh) == 30 and lfh[:4] == b"PK\x03\x04":
                    fname_len, extra_len = struct.unpack_from("<HH", lfh, 26)
                    if extra_len > 0:
                        fp.seek(info.header_offset + 30 + fname_len)
                        local_extra = fp.read(extra_len)
                        local_ts = parse_zip_extra_timestamp(local_extra)
                        if local_ts is not None:
                            return local_ts
            finally:
                fp.seek(saved)
    except Exception:
        pass

    # Fallback: DOS local timestamp without timezone info.
    y, mo, d, h, mi, s = info.date_time
    raw = f"{y:04d}-{mo:02d}-{d:02d} {h:02d}:{mi:02d}:{s:02d} (DOS local, unknown tz)"
    try:
        dt = datetime(y, mo, d, h, mi, s, tzinfo=timezone.utc)
    except ValueError:
        dt = None
    return PreservedTimestamp(
        dt_utc=dt,
        raw_value=raw,
        tz_known=False,
        source="zip_dos_local",
    )


def parse_7z_slt_timestamp(value: str) -> PreservedTimestamp:
    """Parses UTC timestamp strings from `7z l -slt` (with TZ=UTC), including optional subseconds or TZ offset."""
    v = value.strip()
    if not v:
        return PreservedTimestamp(dt_utc=None, raw_value="", tz_known=False, source="7z_utc")

    # Separate optional timezone suffix (+HH:MM / -HH:MM / Z) before trimming nanoseconds.
    tz_suffix = ""
    core = v.replace("T", " ")
    if core.endswith("Z"):
        core = core[:-1]
        tz_suffix = "+00:00"
    elif len(core) > 6 and core[-6] in ("+", "-") and core[-3] == ":":
        tz_suffix = core[-6:]
        core = core[:-6]

    if "." in core:
        base, frac = core.split(".", 1)
        frac = frac[:6].ljust(6, "0")
        core = f"{base}.{frac}"

    try:
        if tz_suffix:
            dt = datetime.fromisoformat(f"{core}{tz_suffix}").astimezone(timezone.utc)
        else:
            fmt = "%Y-%m-%d %H:%M:%S.%f" if "." in core else "%Y-%m-%d %H:%M:%S"
            dt = datetime.strptime(core, fmt).replace(tzinfo=timezone.utc)
        return PreservedTimestamp(dt_utc=dt, raw_value=dt.isoformat(), tz_known=True, source="7z_utc")
    except ValueError:
        return PreservedTimestamp(dt_utc=None, raw_value=v, tz_known=False, source="7z_utc")


def apply_file_mtime(path: Path, ts: PreservedTimestamp | None) -> None:
    if ts is None or ts.dt_utc is None or not path.exists():
        return
    epoch = ts.epoch_seconds()
    if epoch is not None and epoch > 0:
        os.utime(path, (epoch, epoch))
