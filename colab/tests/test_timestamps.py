from __future__ import annotations

import struct
import zipfile
from datetime import datetime, timezone
from pathlib import Path

from media_vault_pipeline.archives.timestamps import (
    apply_file_mtime,
    parse_7z_slt_timestamp,
    parse_zip_extra_timestamp,
    read_zipinfo_timestamp,
)


def _make_ext_ts_0x5455(unix_sec: int) -> bytes:
    # Header ID 0x5455, size 5, flags=0x01 (mtime), 4-byte uint32 unix timestamp
    return struct.pack("<HHBI", 0x5455, 5, 0x01, unix_sec)


def _make_ntfs_0x000a(unix_sec: int) -> bytes:
    ticks = int((unix_sec + 11644473600) * 10_000_000)
    # 4 bytes reserved + tag 0x0001 + size 24 + mtime/atime/ctime (3 * uint64)
    body = struct.pack("<IHHQQQ", 0, 0x0001, 24, ticks, ticks, ticks)
    return struct.pack("<HH", 0x000A, len(body)) + body


def test_parse_zip_0x5455_utc():
    target = datetime(2024, 11, 18, 14, 30, 0, tzinfo=timezone.utc)
    extra = _make_ext_ts_0x5455(int(target.timestamp()))
    ts = parse_zip_extra_timestamp(extra)
    assert ts is not None
    assert ts.tz_known is True
    assert ts.source == "zip_0x5455"
    assert ts.dt_utc == target


def test_parse_zip_ntfs_0x000a_utc():
    target = datetime(2023, 5, 10, 8, 15, 22, tzinfo=timezone.utc)
    extra = _make_ntfs_0x000a(int(target.timestamp()))
    ts = parse_zip_extra_timestamp(extra)
    assert ts is not None
    assert ts.tz_known is True
    assert ts.source == "zip_ntfs"
    assert int(ts.dt_utc.timestamp()) == int(target.timestamp())


def test_read_zipinfo_prefers_extended_and_flags_dos_local(tmp_path: Path):
    zpath = tmp_path / "sample.zip"
    exact_utc = datetime(2024, 3, 22, 19, 45, 10, tzinfo=timezone.utc)

    with zipfile.ZipFile(zpath, "w") as zf:
        # Entry 1: has 0x5455 Extended Timestamp in central directory
        zi1 = zipfile.ZipInfo("with_utc/clip.mp4", date_time=(2024, 3, 22, 12, 45, 10))
        zi1.extra = _make_ext_ts_0x5455(int(exact_utc.timestamp()))
        zf.writestr(zi1, b"fake video")

        # Entry 2: plain DOS timestamp only (no extra field)
        zi2 = zipfile.ZipInfo("dos_only/photo.png", date_time=(2022, 7, 4, 21, 10, 30))
        zf.writestr(zi2, b"fake image")

    with zipfile.ZipFile(zpath, "r") as zf:
        ts1 = read_zipinfo_timestamp(zf, zf.getinfo("with_utc/clip.mp4"))
        assert ts1.tz_known is True
        assert ts1.source == "zip_0x5455"
        assert ts1.dt_utc == exact_utc

        ts2 = read_zipinfo_timestamp(zf, zf.getinfo("dos_only/photo.png"))
        assert ts2.tz_known is False
        assert ts2.source == "zip_dos_local"
        assert "DOS local" in ts2.raw_value
        assert ts2.dt_utc == datetime(2022, 7, 4, 21, 10, 30, tzinfo=timezone.utc)

    # Apply mtime to real file on disk and verify os.stat matches
    f = tmp_path / "restored.bin"
    f.write_bytes(b"hello")
    apply_file_mtime(f, ts1)
    assert abs(f.stat().st_mtime - exact_utc.timestamp()) < 2.0


def test_parse_7z_slt_timestamp():
    ts = parse_7z_slt_timestamp("2024-11-18 14:30:05.1234567")
    assert ts.tz_known is True
    assert ts.dt_utc == datetime(2024, 11, 18, 14, 30, 5, 123456, tzinfo=timezone.utc)

    ts2 = parse_7z_slt_timestamp("2024-11-18 14:30:05")
    assert ts2.tz_known is True
    assert ts2.dt_utc == datetime(2024, 11, 18, 14, 30, 5, tzinfo=timezone.utc)
