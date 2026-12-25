from __future__ import annotations

import math
import shutil
import subprocess
from dataclasses import dataclass
from pathlib import Path


@dataclass
class PreviewArtifacts:
    thumb_path: Path | None = None
    preview_path: Path | None = None
    sprite_path: Path | None = None
    sprite_vtt_path: Path | None = None


def format_vtt_time(seconds: float) -> str:
    ms_total = max(0, int(round(seconds * 1000)))
    hours, rem = divmod(ms_total, 3_600_000)
    minutes, rem = divmod(rem, 60_000)
    secs, ms = divmod(rem, 1000)
    return f"{hours:02d}:{minutes:02d}:{secs:02d}.{ms:03d}"


def build_sprite_vtt(
    duration_sec: float,
    cols: int,
    rows: int,
    tile_w: int,
    tile_h: int,
    sprite_filename: str = "sprite.webp",
    frame_count: int | None = None,
) -> str:
    """Generates accurate WebVTT cues with `#xywh=x,y,w,h` coordinates for hover scrubbing."""
    total_frames = frame_count if frame_count is not None else cols * rows
    if total_frames <= 0 or duration_sec <= 0:
        return "WEBVTT\n\n"

    step = duration_sec / total_frames
    lines = ["WEBVTT", ""]
    for idx in range(total_frames):
        start = idx * step
        end = min(duration_sec, (idx + 1) * step)
        col = idx % cols
        row = idx // cols
        x = col * tile_w
        y = row * tile_h
        lines.append(f"{format_vtt_time(start)} --> {format_vtt_time(end)}")
        lines.append(f"{sprite_filename}#xywh={x},{y},{tile_w},{tile_h}")
        lines.append("")
    return "\n".join(lines)


def compute_hover_segments(duration_sec: float, target_clips: int = 8, clip_len: float = 1.0) -> list[tuple[float, float]]:
    """Computes evenly distributed `(start_sec, duration_sec)` hover-preview clips across a video."""
    if duration_sec <= 0:
        return []
    if duration_sec <= clip_len * 1.5:
        return [(0.0, round(duration_sec, 3))]

    n = min(target_clips, max(1, int(duration_sec // clip_len)))
    margin = min(duration_sec * 0.05, 2.0)
    usable = max(0.1, duration_sec - 2 * margin - clip_len)
    if n == 1:
        return [(round(max(0.0, (duration_sec - clip_len) / 2.0), 3), clip_len)]

    step = usable / (n - 1)
    segs: list[tuple[float, float]] = []
    for i in range(n):
        start = round(margin + i * step, 3)
        segs.append((start, clip_len))
    return segs


def generate_image_previews(src_path: Path, out_dir: Path) -> PreviewArtifacts:
    """Generates 400px WebP thumbnail + 1600px WebP quick view without altering the original image."""
    from PIL import Image, ImageOps

    out_dir.mkdir(parents=True, exist_ok=True)
    thumb_path = out_dir / "thumb.webp"
    view_path = out_dir / "view_1600.webp"

    with Image.open(src_path) as img:
        img = ImageOps.exif_transpose(img)
        if img.mode not in ("RGB", "RGBA"):
            img = img.convert("RGB")

        t = img.copy()
        t.thumbnail((400, 400), Image.Resampling.LANCZOS)
        t.save(thumb_path, format="WEBP", quality=82, method=4)

        v = img.copy()
        v.thumbnail((1600, 1600), Image.Resampling.LANCZOS)
        v.save(view_path, format="WEBP", quality=86, method=4)

    return PreviewArtifacts(thumb_path=thumb_path, preview_path=view_path)


def generate_gif_previews(src_path: Path, out_dir: Path, source_fps: float | None = None) -> PreviewArtifacts:
    """Generates WebP first-frame thumbnail + smooth silent 480p H.264 MP4 hover preview for heavy 4K GIFs."""
    ffmpeg = shutil.which("ffmpeg")
    if not ffmpeg:
        raise RuntimeError("ffmpeg binary not installed")

    out_dir.mkdir(parents=True, exist_ok=True)
    thumb_path = out_dir / "thumb.webp"
    preview_path = out_dir / "preview.mp4"

    if source_fps is not None and math.isfinite(source_fps) and source_fps >= 0.001:
        target_fps = min(30.0, float(source_fps))
    else:
        target_fps = 24.0

    # First frame WebP thumbnail (max 480px width)
    subprocess.run(
        [
            ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
            "-i", str(src_path),
            "-vframes", "1",
            "-vf", "scale='min(480,iw)':-2",
            "-c:v", "libwebp",
            "-quality", "82",
            str(thumb_path),
        ],
        check=True,
    )

    # 480p H.264 MP4 preview (faststart, numeric capped fps to prevent 100fps GIF bloat, even dimensions, yuv420p)
    subprocess.run(
        [
            ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
            "-i", str(src_path),
            "-an",
            "-vf", f"fps={target_fps:.3f},scale='min(854,iw)':'min(480,ih)':force_original_aspect_ratio=decrease,pad=ceil(iw/2)*2:ceil(ih/2)*2",
            "-c:v", "libx264", "-preset", "veryfast", "-crf", "26",
            "-pix_fmt", "yuv420p",
            "-movflags", "+faststart",
            str(preview_path),
        ],
        check=True,
    )

    return PreviewArtifacts(thumb_path=thumb_path, preview_path=preview_path)


def generate_video_previews(src_path: Path, out_dir: Path, duration_sec: float | None) -> PreviewArtifacts:
    """Generates WebP thumbnail + silent 360p 8x1s MP4 hover clip + WebP sprite sheet + WebVTT."""
    ffmpeg = shutil.which("ffmpeg")
    if not ffmpeg:
        raise RuntimeError("ffmpeg binary not installed")

    out_dir.mkdir(parents=True, exist_ok=True)
    dur = float(duration_sec or 0.0)
    if dur <= 0:
        dur = 10.0

    thumb_path = out_dir / "thumb.webp"
    preview_path = out_dir / "preview.mp4"
    sprite_path = out_dir / "sprite.webp"
    vtt_path = out_dir / "sprite.vtt"

    # 1. Representative WebP thumbnail at 20% mark (480w), skipping attached_pic streams; fallback to 0s if empty.
    seek_thumb = max(0.0, min(dur * 0.2, max(0.0, dur - 0.5)))
    for attempt_seek in (seek_thumb, 0.0):
        proc = subprocess.run(
            [
                ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
                "-ss", f"{attempt_seek:.3f}",
                "-i", str(src_path),
                "-map", "0:V:0",
                "-vframes", "1",
                "-vf", "scale='min(480,iw)':-2",
                "-c:v", "libwebp",
                "-quality", "82",
                str(thumb_path),
            ],
            capture_output=True,
            check=False,
        )
        if proc.returncode == 0 and thumb_path.exists() and thumb_path.stat().st_size > 0:
            break

    # 2. Hover preview: 8x1s silent 360p H.264 MP4 concatenated with faststart
    segments = compute_hover_segments(dur, target_clips=8, clip_len=1.0)
    if segments:
        clip_files: list[Path] = []
        concat_list = out_dir / "_clips.txt"
        try:
            for idx, (start, clen) in enumerate(segments):
                cpath = out_dir / f"_clip_{idx:02d}.mp4"
                proc = subprocess.run(
                    [
                        ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
                        "-ss", f"{start:.3f}",
                        "-i", str(src_path),
                        "-t", f"{clen:.3f}",
                        "-map", "0:V:0",
                        "-an",
                        "-vf", "scale=-2:'min(360,ih)',fps=24,pad=ceil(iw/2)*2:ceil(ih/2)*2",
                        "-c:v", "libx264", "-preset", "veryfast", "-crf", "28",
                        "-pix_fmt", "yuv420p",
                        str(cpath),
                    ],
                    capture_output=True,
                    check=False,
                )
                if proc.returncode == 0 and cpath.exists() and cpath.stat().st_size > 0:
                    clip_files.append(cpath)

            if clip_files:
                concat_list.write_text(
                    "\n".join(f"file '{p.name}'" for p in clip_files) + "\n",
                    encoding="utf-8",
                )
                subprocess.run(
                    [
                        ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
                        "-f", "concat", "-safe", "0",
                        "-i", str(concat_list),
                        "-c", "copy",
                        "-movflags", "+faststart",
                        str(preview_path),
                    ],
                    check=True,
                )
        finally:
            concat_list.unlink(missing_ok=True)
            for cf in clip_files:
                cf.unlink(missing_ok=True)

    # 3. Sprite sheet (up to 25 frames, 5x5 grid, 160x90 tiles) + WebVTT
    cols, tile_w, tile_h = 5, 160, 90
    total_frames = min(25, max(5, int(math.ceil(dur / 4.0))))
    rows = int(math.ceil(total_frames / cols))
    fps_expr = total_frames / max(dur, 1.0)

    vf_sprite = (
        f"fps={fps_expr:.6f},"
        f"scale={tile_w}:{tile_h}:force_original_aspect_ratio=decrease,"
        f"pad={tile_w}:{tile_h}:(ow-iw)/2:(oh-ih)/2:black,"
        f"tile={cols}x{rows}"
    )
    subprocess.run(
        [
            ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
            "-i", str(src_path),
            "-map", "0:V:0",
            "-vf", vf_sprite,
            "-frames:v", "1",
            "-c:v", "libwebp",
            "-quality", "75",
            str(sprite_path),
        ],
        check=True,
    )
    vtt_text = build_sprite_vtt(
        duration_sec=dur,
        cols=cols,
        rows=rows,
        tile_w=tile_w,
        tile_h=tile_h,
        sprite_filename="sprite.webp",
        frame_count=total_frames,
    )
    vtt_path.write_text(vtt_text, encoding="utf-8")

    return PreviewArtifacts(
        thumb_path=thumb_path if thumb_path.exists() else None,
        preview_path=preview_path if preview_path.exists() else None,
        sprite_path=sprite_path if sprite_path.exists() else None,
        sprite_vtt_path=vtt_path if vtt_path.exists() else None,
    )
