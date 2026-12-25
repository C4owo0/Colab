from __future__ import annotations

import io
import shutil
import struct
import zipfile
from datetime import datetime, timezone
from pathlib import Path

from media_vault_pipeline.archives.extractor import iter_extract_group
from media_vault_pipeline.archives.planner import (
    group_archive_files,
    parse_7z_slt_output,
    resolve_password_candidates,
)


def test_multipart_archive_grouping_and_staging_threshold(tmp_path: Path):
    files = [
        tmp_path / "PackA.zip.002",
        tmp_path / "PackA.zip.001",
        tmp_path / "PackB.part02.rar",
        tmp_path / "PackB.part01.rar",
        tmp_path / "PackC.z01",
        tmp_path / "PackC.z02",
        tmp_path / "PackC.zip",
        tmp_path / "PackD.7z.001",
        tmp_path / "PackD.7z.002",
        tmp_path / "readme.txt",
    ]
    for f in files:
        f.write_bytes(b"x" * 1024)

    groups = group_archive_files(files, staging_threshold_gb=150.0)
    by_entry = {g.entry_file.name: g for g in groups}

    assert "PackA.zip.001" in by_entry
    assert by_entry["PackA.zip.001"].is_multipart is True
    assert [p.name for p in by_entry["PackA.zip.001"].parts] == ["PackA.zip.001", "PackA.zip.002"]

    assert "PackB.part01.rar" in by_entry
    assert by_entry["PackB.part01.rar"].archive_format == "rar"
    assert len(by_entry["PackB.part01.rar"].parts) == 2

    # For .z01/.z02 + .zip, the .zip file holds the central directory and is entry_file!
    assert "PackC.zip" in by_entry
    assert by_entry["PackC.zip"].is_multipart is True
    assert len(by_entry["PackC.zip"].parts) == 3

    assert "PackD.7z.001" in by_entry
    assert by_entry["PackD.7z.001"].archive_format == "7z"

    # Non-archive files preserved as single_file
    assert "readme.txt" in by_entry
    assert by_entry["readme.txt"].archive_format == "single_file"

    # Trigger > threshold staging decision with tiny threshold
    staged = group_archive_files([tmp_path / "PackA.zip.001", tmp_path / "PackA.zip.002"], staging_threshold_gb=0.000001)
    assert staged[0].use_drive_staging is True


def test_parse_7z_slt_solid_and_blocks():
    sample_stdout = """
7-Zip [64] 16.02
Path = solid_pack.7z
Type = 7z
Physical Size = 12345678
Solid = +
Blocks = 2

----------
Path = FolderA
Folder = +
Size = 0
Modified = 2024-08-01 12:00:00

Path = FolderA\\video1.mp4
Size = 500000
Modified = 2024-08-01 12:05:10
Block = 0
Encrypted = +

Path = FolderB\\notes.txt
Size = 128
Modified = 2024-08-02 09:00:00
Block = 1
Encrypted = +
"""
    is_solid, entries = parse_7z_slt_output(sample_stdout)
    assert is_solid is True
    assert len(entries) == 3
    assert entries[0].is_dir is True
    assert entries[1].path_in_archive == "FolderA/video1.mp4"
    assert entries[1].block_index == 0
    assert entries[1].encrypted is True
    assert entries[1].mtime.tz_known is True
    assert entries[2].block_index == 1


def test_nested_zip_extraction_preserves_structure_non_media_and_timestamps(tmp_path: Path):
    inner_buf = io.BytesIO()
    inner_ts = datetime(2023, 10, 5, 16, 20, 0, tzinfo=timezone.utc)
    ext_0x5455 = struct.pack("<HHBI", 0x5455, 5, 0x01, int(inner_ts.timestamp()))

    with zipfile.ZipFile(inner_buf, "w") as izf:
        zi = zipfile.ZipInfo("Bonus/secret_clip.mp4", date_time=(2023, 10, 5, 16, 20, 0))
        zi.extra = ext_0x5455
        izf.writestr(zi, b"MP4BYTES")
        izf.writestr("Bonus/info.nfo", b"Release notes text")

    outer_zip = tmp_path / "outer.zip"
    with zipfile.ZipFile(outer_zip, "w") as ozf:
        ozf.writestr("Main/nested_pack.zip", inner_buf.getvalue())
        ozf.writestr("Main/readme.txt", b"Keep non-media files!")
        # Path traversal attempt must be sanitized cleanly
        ozf.writestr("../../evil/clip.png", b"PNG")

    groups = group_archive_files([outer_zip])
    extracted = []
    work_dir = tmp_path / "work"
    for item in iter_extract_group(groups[0], work_dir=work_dir):
        extracted.append((item.path_in_archive, item.local_path.read_bytes(), item.mtime.tz_known, item.local_path.stat().st_mtime))
        if item.cleanup_dir:
            shutil.rmtree(item.cleanup_dir, ignore_errors=True)

    by_vpath = {vp: (data, tzk, mt) for vp, data, tzk, mt in extracted}
    assert "Main/nested_pack/Bonus/secret_clip.mp4" in by_vpath
    assert by_vpath["Main/nested_pack/Bonus/secret_clip.mp4"][0] == b"MP4BYTES"
    assert by_vpath["Main/nested_pack/Bonus/secret_clip.mp4"][1] is True
    assert abs(by_vpath["Main/nested_pack/Bonus/secret_clip.mp4"][2] - inner_ts.timestamp()) < 2.0
    assert "Main/nested_pack/Bonus/info.nfo" in by_vpath
    assert "Main/readme.txt" in by_vpath
    assert "evil/clip.png" in by_vpath


def test_password_candidate_order():
    cands = resolve_password_candidates("linkpass", ["f95zone", "linkpass", "other"])
    assert cands == [None, "linkpass", "f95zone", "other"]
