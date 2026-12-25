from __future__ import annotations

import json
import math
import mimetypes
import shutil
import struct
import subprocess
from dataclasses import dataclass, field
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

VIDEO_EXTS = {".mp4", ".m4v", ".mkv", ".webm", ".mov", ".avi", ".wmv", ".flv", ".ts", ".m2ts", ".mpg", ".mpeg"}
IMAGE_EXTS = {".jpg", ".jpeg", ".png", ".webp", ".avif", ".bmp", ".tif", ".tiff", ".heic", ".heif", ".jxl"}
GIF_EXTS = {".gif"}
TEXT_EXTS = {".txt", ".nfo", ".url", ".md", ".ini", ".cfg", ".log", ".json", ".csv", ".yaml", ".yml"}

# Codecs browsers play natively inside MP4 (HEVC requires Windows HW decode, handled with flag note).
MP4_REMUX_VIDEO_CODECS = {"h264", "avc1", "hevc", "h265", "av1"}
MP4_REMUX_AUDIO_CODECS = {"", "aac", "mp3", "opus", "flac", "mp4a"}
BROWSER_NATIVE_VIDEO_CODECS = {"h264", "avc1", "vp8", "vp9", "av1", "gif"}
BROWSER_NATIVE_AUDIO_CODECS = {"", "aac", "mp3", "opus", "vorbis", "flac", "mp4a"}
BROWSER_NATIVE_CONTAINERS = {".mp4", ".m4v", ".webm"}


@dataclass
class MediaInspection:
    kind: str  # video, image, gif, other
    mime_type: str
    width: int | None = None
    height: int | None = None
    duration_sec: float | None = None
    fps: float | None = None
    video_codec: str = ""
    audio_codec: str = ""
    has_audio: bool = False
    bitrate: int | None = None
    browser_playable: bool = True
    meta_creation_time: datetime | None = None
    exif: dict[str, Any] = field(default_factory=dict)
    ffprobe: dict[str, Any] = field(default_factory=dict)
    text_content: str | None = None
    needs_remux: bool = False
    remux_reason: str = ""


def classify_media_kind(path: Path) -> str:
    ext = path.suffix.lower()
    if ext in GIF_EXTS:
        return "gif"
    if ext in VIDEO_EXTS:
        return "video"
    if ext in IMAGE_EXTS:
        return "image"
    return "other"


def mp4_moov_after_mdat(path: Path) -> bool:
    """
    Pure-Python ISO-BMFF (MP4/MOV) top-level box scanner.
    Returns True if a `mdat` atom appears before `moov` (meaning faststart remux is needed for instant seeking).
    """
    seen_mdat = False
    file_size = path.stat().st_size
    with path.open("rb") as f:
        offset = 0
        while offset + 8 <= file_size:
            f.seek(offset)
            hdr = f.read(8)
            if len(hdr) < 8:
                break
            size32, box_type = struct.unpack(">I4s", hdr)
            if size32 == 1:
                ext = f.read(8)
                if len(ext) < 8:
                    break
                box_size = struct.unpack(">Q", ext)[0]
                if box_size < 16:
                    break
            elif size32 == 0:
                box_size = file_size - offset
            else:
                box_size = size32
                if box_size < 8:
                    break

            if box_type == b"moov":
                return seen_mdat
            if box_type == b"mdat":
                seen_mdat = True

            offset += box_size
    return False


def parse_creation_time_str(raw: str | None) -> datetime | None:
    if not raw or not isinstance(raw, str):
        return None
    s = raw.strip()
    if not s or s.startswith("0000"):
        return None
    # Handle ISO 8601 (ffprobe creation_time)
    try:
        if s.endswith("Z"):
            return datetime.fromisoformat(s[:-1] + "+00:00").astimezone(timezone.utc)
        dt = datetime.fromisoformat(s)
        if dt.tzinfo is None:
            dt = dt.replace(tzinfo=timezone.utc)
        return dt.astimezone(timezone.utc)
    except ValueError:
        pass
    # Handle EXIF format "YYYY:MM:DD HH:MM:SS"
    for fmt in ("%Y:%m:%d %H:%M:%S", "%Y-%m-%d %H:%M:%S"):
        try:
            return datetime.strptime(s[:19], fmt).replace(tzinfo=timezone.utc)
        except ValueError:
            continue
    return None


def run_ffprobe(path: Path) -> dict[str, Any]:
    ffprobe = shutil.which("ffprobe")
    if not ffprobe:
        return {}
    cmd = [
        ffprobe,
        "-v",
        "quiet",
        "-print_format",
        "json",
        "-show_format",
        "-show_streams",
        str(path),
    ]
    proc = subprocess.run(cmd, capture_output=True, text=True, check=False)
    if proc.returncode != 0 or not proc.stdout.strip():
        return {}
    try:
        return json.loads(proc.stdout)
    except json.JSONDecodeError:
        return {}


def parse_fps(raw: str | None) -> float | None:
    if not raw or raw in ("0/0", "N/A"):
        return None
    if "/" in raw:
        num_s, den_s = raw.split("/", 1)
        try:
            num, den = float(num_s), float(den_s)
            if den <= 0 or num <= 0:
                return None
            val = round(num / den, 3)
            return val if math.isfinite(val) and val > 0 else None
        except ValueError:
            return None
    try:
        val = round(float(raw), 3)
        return val if math.isfinite(val) and val > 0 else None
    except ValueError:
        return None


def decide_remux(path: Path, video_codec: str, audio_codec: str) -> tuple[bool, str]:
    ext = path.suffix.lower()
    vc = video_codec.lower()
    ac = audio_codec.lower()

    if ext in (".mp4", ".m4v"):
        try:
            if mp4_moov_after_mdat(path):
                return True, "moov atom after mdat (faststart)"
        except OSError:
            return False, ""
        return False, ""

    if ext in (".mkv", ".avi", ".mov", ".flv", ".ts", ".m2ts"):
        if vc in MP4_REMUX_VIDEO_CODECS and ac in MP4_REMUX_AUDIO_CODECS:
            return True, f"container {ext} remuxed losslessly to faststart mp4"

    return False, ""


def _clean_exif_val(v: Any) -> Any:
    if isinstance(v, bytes):
        if len(v) > 128:
            return None
        return v.decode("utf-8", errors="replace").replace("\x00", "")
    if isinstance(v, bool):
        return v
    if isinstance(v, float):
        return v if math.isfinite(v) else None
    if isinstance(v, int):
        return v
    return str(v).replace("\x00", "")


def extract_image_exif(path: Path) -> tuple[int | None, int | None, dict[str, Any], datetime | None]:
    try:
        from PIL import ExifTags, Image
    except ImportError:
        return None, None, {}, None

    exif_clean: dict[str, Any] = {}
    meta_dt: datetime | None = None
    width: int | None = None
    height: int | None = None

    try:
        with Image.open(path) as img:
            width, height = img.size
            raw_exif = img.getexif()
            if raw_exif:
                tag_map = ExifTags.TAGS
                for k, v in raw_exif.items():
                    name = str(tag_map.get(k, k))
                    cleaned = _clean_exif_val(v)
                    if cleaned is not None:
                        exif_clean[name] = cleaned
                # Also inspect EXIF SubIFD (0x8769) where DateTimeOriginal lives!
                try:
                    sub_ifd = raw_exif.get_ifd(0x8769)
                    for k, v in sub_ifd.items():
                        name = str(tag_map.get(k, k))
                        cleaned = _clean_exif_val(v)
                        if cleaned is not None:
                            exif_clean[name] = cleaned
                except Exception:
                    pass

                for key in ("DateTimeOriginal", "CreateDate", "DateTimeDigitized", "DateTime"):
                    if key in exif_clean:
                        parsed = parse_creation_time_str(str(exif_clean[key]))
                        if parsed is not None:
                            meta_dt = parsed
                            break
    except Exception:
        pass

    return width, height, exif_clean, meta_dt


def read_small_text_file(path: Path, max_bytes: int = 256 * 1024) -> str | None:
    if path.suffix.lower() not in TEXT_EXTS:
        return None
    try:
        if path.stat().st_size > max_bytes:
            return None
        raw = path.read_bytes()
        try:
            text = raw.decode("utf-8")
        except UnicodeDecodeError:
            text = raw.decode("latin-1", errors="replace")
        # PostgreSQL TEXT columns forbid NUL bytes (\x00).
        return text.replace("\x00", "")
    except OSError:
        return None


def inspect_file(path: Path, max_text_bytes: int = 256 * 1024) -> MediaInspection:
    kind = classify_media_kind(path)
    guessed_mime, _ = mimetypes.guess_type(path.name)
    mime = guessed_mime or "application/octet-stream"

    info = MediaInspection(kind=kind, mime_type=mime)

    if kind == "other":
        info.text_content = read_small_text_file(path, max_bytes=max_text_bytes)
        return info

    if kind == "image":
        w, h, exif, meta_dt = extract_image_exif(path)
        info.width = w
        info.height = h
        info.exif = exif
        info.meta_creation_time = meta_dt
        info.browser_playable = path.suffix.lower() not in {".heic", ".heif", ".tif", ".tiff", ".jxl"}
        return info

    # Video or GIF -> inspect with ffprobe
    probe = run_ffprobe(path)
    info.ffprobe = probe

    fmt = probe.get("format") or {}
    streams = probe.get("streams") or []

    if fmt.get("duration"):
        try:
            info.duration_sec = round(float(fmt["duration"]), 3)
        except ValueError:
            pass
    if fmt.get("bit_rate"):
        try:
            info.bitrate = int(float(fmt["bit_rate"]))
        except ValueError:
            pass

    # Extract original creation_time strictly if present (NEVER fabricate!).
    fmt_tags = fmt.get("tags") or {}
    raw_ct = fmt_tags.get("creation_time") or fmt_tags.get("CREATION_TIME")
    if not raw_ct:
        for st in streams:
            st_tags = st.get("tags") or {}
            if st_tags.get("creation_time"):
                raw_ct = st_tags["creation_time"]
                break
    info.meta_creation_time = parse_creation_time_str(raw_ct)

    # Prefer genuine video streams and skip embedded album-art/cover-image streams (attached_pic=1).
    vstream = next(
        (
            s
            for s in streams
            if s.get("codec_type") == "video" and not ((s.get("disposition") or {}).get("attached_pic"))
        ),
        None,
    ) or next((s for s in streams if s.get("codec_type") == "video"), None)
    astream = next((s for s in streams if s.get("codec_type") == "audio"), None)

    if vstream:
        info.width = int(vstream["width"]) if vstream.get("width") else None
        info.height = int(vstream["height"]) if vstream.get("height") else None
        info.video_codec = str(vstream.get("codec_name") or "").lower()
        info.fps = parse_fps(vstream.get("avg_frame_rate")) or parse_fps(vstream.get("r_frame_rate"))
    elif kind == "gif":
        # Fallback to Pillow dimensions if ffprobe missing on test machines
        w, h, _, _ = extract_image_exif(path)
        info.width, info.height = w, h
        info.video_codec = "gif"

    if astream:
        info.has_audio = True
        info.audio_codec = str(astream.get("codec_name") or "").lower()

    if kind == "video":
        info.needs_remux, info.remux_reason = decide_remux(path, info.video_codec, info.audio_codec)
        ext = path.suffix.lower()
        container_ok = (ext in BROWSER_NATIVE_CONTAINERS) or info.needs_remux
        video_ok = (not info.video_codec) or (info.video_codec in BROWSER_NATIVE_VIDEO_CODECS)
        audio_ok = info.audio_codec in BROWSER_NATIVE_AUDIO_CODECS
        # HEVC plays only with HW decode in Edge/Chrome; non-native containers/codecs are flagged too.
        info.browser_playable = container_ok and video_ok and audio_ok
        if info.video_codec in ("hevc", "h265"):
            info.browser_playable = False
    else:
        info.browser_playable = True

    return info
