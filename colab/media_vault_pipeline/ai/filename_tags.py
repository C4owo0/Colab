from __future__ import annotations

import re
from pathlib import PurePosixPath
from typing import Any

from ..media.inspect import MediaInspection

_GENERIC_FOLDER_STOPWORDS = {
    "video", "videos", "vid", "vids", "movie", "movies", "clip", "clips",
    "image", "images", "img", "imgs", "pic", "pics", "picture", "pictures", "photo", "photos",
    "gif", "gifs", "loop", "loops", "still", "stills", "render", "renders",
    "4k", "2k", "1080p", "720p", "2160p", "60fps", "30fps", "hd", "uhd", "hq", "sd",
    "final", "bonus", "extra", "extras", "alt", "alts", "other", "misc", "new", "old",
    "mp4", "mkv", "png", "jpg", "webp", "original", "originals", "full", "uncensored",
    "sound", "no_sound", "nosound", "audio", "silent", "vr", "preview", "pack",
    "part1", "part2", "part3", "vol1", "vol2", "v1", "v2", "v3",
}

_BRACKET_RE = re.compile(r"\[([^\[\]]{2,64})\]")
_PAREN_RE = re.compile(r"\(([^()]{2,64})\)")
_TECH_NOISE_RE = re.compile(
    r"^(?:\d{3,4}p|\d{2,3}fps|4k|8k|2k|uhd|fhd|hd|hevc|x264|x265|h264|h265|av1|aac|opus|60f|30f|v\d+(?:\.\d+)?|\d{4}[-_.]\d{2}(?:[-_.]\d{2})?)$",
    re.I,
)


def normalize_tag_name(raw: str) -> str:
    s = raw.strip().lower()
    s = re.sub(r"[\s\-]+", "_", s)
    s = re.sub(r"[^a-z0-9_]+", "", s)
    s = re.sub(r"_+", "_", s).strip("_")
    return s


def extract_filename_and_folder_tags(
    collection_name: str,
    path_in_archive: str,
    original_name: str,
) -> list[dict[str, Any]]:
    """
    Extracts candidate metadata tags from `[Artist]`, `(Series)`, folder names, and collection name.
    All rule-extracted tags enter `status='pending'` so the user confirms or rejects them cleanly in the web UI.
    """
    candidates: dict[str, dict[str, Any]] = {}

    def add_candidate(raw: str, category: str, source: str, confidence: float = 0.75) -> None:
        norm = normalize_tag_name(raw)
        if not norm or len(norm) < 2 or len(norm) > 64:
            return
        if norm.isdigit() or norm in _GENERIC_FOLDER_STOPWORDS or _TECH_NOISE_RE.match(norm):
            return
        existing = candidates.get(norm)
        if existing is None or confidence > existing["confidence"]:
            candidates[norm] = {
                "name": norm,
                "category": category,
                "source": source,
                "confidence": confidence,
                "status": "pending",
            }

    stem = PurePosixPath(original_name).stem

    # 1. Bracketed tokens `[Artist / Studio]` in filename or folders -> artist candidate
    for match in _BRACKET_RE.findall(stem):
        add_candidate(match, category="artist", source="filename", confidence=0.82)

    # 2. Parenthesized tokens `(Series / Copyright)` -> series candidate
    for match in _PAREN_RE.findall(stem):
        add_candidate(match, category="series", source="filename", confidence=0.78)

    # 3. Folder segments in path_in_archive
    posix_parts = [p for p in path_in_archive.replace("\\", "/").split("/") if p]
    folder_segments = posix_parts[:-1]  # exclude filename itself
    for seg in folder_segments:
        bracket_hits = _BRACKET_RE.findall(seg)
        for bh in bracket_hits:
            add_candidate(bh, category="artist", source="folder", confidence=0.84)
        paren_hits = _PAREN_RE.findall(seg)
        for ph in paren_hits:
            add_candidate(ph, category="series", source="folder", confidence=0.80)
        cleaned_seg = _PAREN_RE.sub(" ", _BRACKET_RE.sub(" ", seg)).strip()
        if cleaned_seg:
            add_candidate(cleaned_seg, category="general", source="folder", confidence=0.70)

    # 4. Collection name itself (if meaningful)
    cleaned_col = _PAREN_RE.sub(" ", _BRACKET_RE.sub(" ", collection_name)).strip()
    for bh in _BRACKET_RE.findall(collection_name):
        add_candidate(bh, category="artist", source="collection", confidence=0.85)
    if cleaned_col:
        add_candidate(cleaned_col, category="series", source="collection", confidence=0.68)

    return list(candidates.values())


def generate_tech_tags(info: MediaInspection, remuxed: bool = False) -> list[dict[str, Any]]:
    """Generates deterministic, auto-approved technical tags (resolution, fps, audio, duration, codec)."""
    tags: list[str] = []

    if info.kind == "gif":
        tags.append("gif")

    # Resolution tier
    w, h = info.width or 0, info.height or 0
    if w >= 3800 or h >= 2100:
        tags.append("4k")
    elif h >= 1400:
        tags.append("1440p")
    elif h >= 1000:
        tags.append("1080p")
    elif h >= 700:
        tags.append("720p")
    elif h > 0:
        tags.append("sd")

    if info.kind == "video":
        if info.has_audio:
            tags.append("has_audio")
        else:
            tags.append("no_audio")

        if info.fps:
            if info.fps >= 110:
                tags.append("120fps")
            elif info.fps >= 55:
                tags.append("60fps")

        if info.duration_sec is not None:
            if info.duration_sec < 60:
                tags.append("short_video")
            elif info.duration_sec <= 300:
                tags.append("medium_video")
            else:
                tags.append("long_video")

        if info.video_codec in ("hevc", "h265"):
            tags.append("hevc")
        elif info.video_codec == "av1":
            tags.append("av1")
        if not info.browser_playable:
            if info.video_codec in ("hevc", "h265"):
                tags.append("needs_hw_decode")
            else:
                tags.append("unsupported_codec")
        if remuxed:
            tags.append("faststart_remuxed")

    seen: set[str] = set()
    out: list[dict[str, Any]] = []
    for name in tags:
        if name not in seen:
            seen.add(name)
            out.append(
                {
                    "name": name,
                    "category": "tech",
                    "source": "tech",
                    "confidence": 1.0,
                    "status": "approved",
                }
            )
    return out
