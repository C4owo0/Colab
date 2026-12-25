from __future__ import annotations

import shutil
import subprocess
from dataclasses import dataclass
from pathlib import Path


@dataclass
class SceneSpan:
    scene_index: int
    start_sec: float
    end_sec: float

    @property
    def duration(self) -> float:
        return max(0.0, self.end_sec - self.start_sec)


def merge_short_scenes(spans: list[tuple[float, float]], min_scene_sec: float = 3.0) -> list[SceneSpan]:
    """
    Merges any scene shorter than `min_scene_sec` into its shorter adjacent neighbor
    so flash cuts do not create noisy micro-scenes. Always returns contiguous sorted SceneSpans.
    """
    cleaned = [(round(float(s), 3), round(float(e), 3)) for s, e in spans if float(e) > float(s)]
    if not cleaned:
        return []
    if len(cleaned) == 1 or min_scene_sec <= 0:
        return [SceneSpan(scene_index=i, start_sec=s, end_sec=e) for i, (s, e) in enumerate(cleaned)]

    merged = list(cleaned)
    while len(merged) > 1:
        # Find shortest scene below threshold
        shortest_idx = -1
        shortest_dur = min_scene_sec
        for i, (s, e) in enumerate(merged):
            d = e - s
            if d < shortest_dur:
                shortest_dur = d
                shortest_idx = i
        if shortest_idx == -1:
            break

        s, e = merged[shortest_idx]
        if shortest_idx == 0:
            # Merge forward into next scene
            ns, ne = merged[1]
            merged[1] = (s, ne)
            merged.pop(0)
        elif shortest_idx == len(merged) - 1:
            # Merge backward into previous scene
            ps, pe = merged[shortest_idx - 1]
            merged[shortest_idx - 1] = (ps, e)
            merged.pop(shortest_idx)
        else:
            prev_dur = merged[shortest_idx - 1][1] - merged[shortest_idx - 1][0]
            next_dur = merged[shortest_idx + 1][1] - merged[shortest_idx + 1][0]
            if prev_dur <= next_dur:
                ps, _ = merged[shortest_idx - 1]
                merged[shortest_idx - 1] = (ps, e)
                merged.pop(shortest_idx)
            else:
                _, ne = merged[shortest_idx + 1]
                merged[shortest_idx + 1] = (s, ne)
                merged.pop(shortest_idx)

    return [SceneSpan(scene_index=i, start_sec=round(s, 3), end_sec=round(e, 3)) for i, (s, e) in enumerate(merged)]


def sample_scene_timestamps(start_sec: float, end_sec: float, count: int = 3) -> list[float]:
    """Returns `count` evenly distributed timestamps inside a scene (default 20%, 50%, 80%)."""
    dur = max(0.0, end_sec - start_sec)
    if count <= 1 or dur <= 0.05:
        return [round(start_sec + dur * 0.5, 3)]
    if count == 3:
        fracs = [0.20, 0.50, 0.80]
    else:
        fracs = [(i + 1) / (count + 1) for i in range(count)]
    return [round(start_sec + dur * f, 3) for f in fracs]


def detect_scenes_adaptive(video_path: Path, duration_sec: float | None, min_scene_sec: float = 3.0) -> list[SceneSpan]:
    """Runs PySceneDetect AdaptiveDetector and merges scenes shorter than min_scene_sec."""
    dur = float(duration_sec or 0.0)
    if dur > 0 and dur <= max(min_scene_sec, 1.0):
        return [SceneSpan(scene_index=0, start_sec=0.0, end_sec=round(dur, 3))]

    spans: list[tuple[float, float]] = []
    try:
        from scenedetect import AdaptiveDetector, detect

        raw = detect(str(video_path), AdaptiveDetector())
        spans = [(s.get_seconds(), e.get_seconds()) for s, e in raw]
    except Exception:
        # Animated GIFs or exotic codecs can fail OpenCV video open -> safely fall back to single scene.
        spans = []

    if not spans:
        if dur <= 0:
            dur = 1.0
        return [SceneSpan(scene_index=0, start_sec=0.0, end_sec=round(dur, 3))]
    return merge_short_scenes(spans, min_scene_sec=min_scene_sec)


def extract_scene_frames(
    video_path: Path,
    scenes: list[SceneSpan],
    out_dir: Path,
    frames_per_scene: int = 3,
) -> dict[int, tuple[list[Path], Path | None]]:
    """
    Extracts `frames_per_scene` JPEG frames per scene for tagging/embedding plus a 480w WebP keyframe
    of the middle frame (for R2 upload & captioning).
    Returns map: scene_index -> (frame_paths, middle_keyframe_webp_path).
    """
    ffmpeg = shutil.which("ffmpeg")
    if not ffmpeg:
        raise RuntimeError("ffmpeg binary not installed")

    out_dir.mkdir(parents=True, exist_ok=True)
    result: dict[int, tuple[list[Path], Path | None]] = {}

    is_gif = video_path.suffix.lower() == ".gif"
    for sc in scenes:
        ts_list = sample_scene_timestamps(sc.start_sec, sc.end_sec, count=frames_per_scene)
        frame_paths: list[Path] = []
        for f_idx, ts in enumerate(ts_list):
            fpath = out_dir / f"scene_{sc.scene_index:04d}_f{f_idx}.jpg"
            # GIFs have no keyframe index so `-ss` must follow `-i`; fall back to 0.0s when a sampled
            # timestamp exceeds a short GIF's actual duration. Videos try fast seek first, then accurate fallback.
            if is_gif:
                ts_str = f"{ts:.3f}"
                attempts = [
                    [ffmpeg, "-y", "-hide_banner", "-loglevel", "error", "-i", str(video_path), "-ss", ts_str, "-vframes", "1", "-q:v", "3", str(fpath)]
                ]
                if ts_str != "0.000":
                    attempts.append(
                        [ffmpeg, "-y", "-hide_banner", "-loglevel", "error", "-i", str(video_path), "-ss", "0.000", "-vframes", "1", "-q:v", "3", str(fpath)]
                    )
            else:
                attempts = [
                    [ffmpeg, "-y", "-hide_banner", "-loglevel", "error", "-ss", f"{ts:.3f}", "-i", str(video_path), "-map", "0:V:0", "-vframes", "1", "-q:v", "3", str(fpath)],
                    [ffmpeg, "-y", "-hide_banner", "-loglevel", "error", "-i", str(video_path), "-ss", f"{ts:.3f}", "-map", "0:V:0", "-vframes", "1", "-q:v", "3", str(fpath)],
                ]
            for cmd in attempts:
                proc = subprocess.run(cmd, capture_output=True, check=False)
                if proc.returncode == 0 and fpath.exists() and fpath.stat().st_size > 0:
                    frame_paths.append(fpath)
                    break

        keyframe_webp: Path | None = None
        if frame_paths:
            mid_frame = frame_paths[len(frame_paths) // 2]
            kf_path = out_dir / f"scene_{sc.scene_index:04d}.webp"
            proc = subprocess.run(
                [
                    ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
                    "-i", str(mid_frame),
                    "-vf", "scale='min(480,iw)':-2",
                    "-c:v", "libwebp",
                    "-quality", "80",
                    str(kf_path),
                ],
                capture_output=True,
                check=False,
            )
            if proc.returncode == 0 and kf_path.exists() and kf_path.stat().st_size > 0:
                keyframe_webp = kf_path

        result[sc.scene_index] = (frame_paths, keyframe_webp)
    return result
