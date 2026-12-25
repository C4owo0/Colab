from __future__ import annotations

import os
import shutil
import subprocess
from pathlib import Path


def remux_lossless_faststart(src_path: Path, dst_path: Path) -> Path:
    """
    Losslessly remuxes a video to MP4 with `+faststart+use_metadata_tags` (no re-encoding!),
    preserving all existing metadata and filesystem timestamps without ever fabricating `creation_time`.
    """
    ffmpeg = shutil.which("ffmpeg")
    if not ffmpeg:
        raise RuntimeError("ffmpeg binary not installed (apt-get install -y ffmpeg)")

    dst_path.parent.mkdir(parents=True, exist_ok=True)
    orig_stat = src_path.stat()

    cmd = [
        ffmpeg,
        "-y",
        "-hide_banner",
        "-loglevel",
        "error",
        "-i",
        str(src_path),
        "-c",
        "copy",
        "-map",
        "0:V?",
        "-map",
        "0:a?",
        "-map_metadata",
        "0",
        "-movflags",
        "+faststart+use_metadata_tags",
        str(dst_path),
    ]
    proc = subprocess.run(cmd, capture_output=True, text=True, check=False)
    if proc.returncode != 0 or not dst_path.exists() or dst_path.stat().st_size == 0:
        dst_path.unlink(missing_ok=True)
        raise RuntimeError(f"Lossless remux failed for {src_path.name}: {proc.stderr[-600:]}")

    # Restore exact filesystem timestamps from source file.
    os.utime(dst_path, (orig_stat.st_atime, orig_stat.st_mtime))
    return dst_path
