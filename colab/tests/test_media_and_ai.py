from __future__ import annotations

import struct
from datetime import datetime, timezone
from pathlib import Path

from media_vault_pipeline.ai.captioner import aggregate_scene_captions
from media_vault_pipeline.ai.embeddings import l2_normalize, pool_embeddings
from media_vault_pipeline.ai.filename_tags import extract_filename_and_folder_tags, generate_tech_tags
from media_vault_pipeline.ai.scenes import merge_short_scenes, sample_scene_timestamps
from media_vault_pipeline.ai.tagger import aggregate_scene_tags_to_media, classify_tag_predictions
from media_vault_pipeline.config import BatchInputSpec
from media_vault_pipeline.db import format_halfvec, make_job_key
from media_vault_pipeline.downloaders.base import detect_host
from media_vault_pipeline.downloaders.pixeldrain import PixeldrainDownloader
from media_vault_pipeline.media.inspect import (
    MediaInspection,
    classify_media_kind,
    decide_remux,
    inspect_file,
    mp4_moov_after_mdat,
    parse_creation_time_str,
)
from media_vault_pipeline.media.previews import build_sprite_vtt, compute_hover_segments, generate_image_previews
from media_vault_pipeline.storage.drive import build_drive_file_metadata
from media_vault_pipeline.storage.r2 import make_r2_key


def _box(box_type: bytes, payload: bytes) -> bytes:
    return struct.pack(">I4s", 8 + len(payload), box_type) + payload


def _box64(box_type: bytes, payload: bytes) -> bytes:
    return struct.pack(">I4sQ", 1, box_type, 16 + len(payload)) + payload


def test_mp4_moov_after_mdat_standard_and_64bit(tmp_path: Path):
    faststart = tmp_path / "fast.mp4"
    faststart.write_bytes(_box(b"ftyp", b"isom0000") + _box(b"moov", b"header") + _box(b"mdat", b"video" * 10))
    assert mp4_moov_after_mdat(faststart) is False

    slowstart = tmp_path / "slow.mp4"
    slowstart.write_bytes(_box(b"ftyp", b"isom0000") + _box(b"mdat", b"video" * 10) + _box(b"moov", b"header"))
    assert mp4_moov_after_mdat(slowstart) is True

    # 64-bit extended size box (>4GB 4K MP4 layout!)
    large64 = tmp_path / "large64.mp4"
    large64.write_bytes(_box(b"ftyp", b"isom0000") + _box64(b"mdat", b"video" * 10) + _box(b"moov", b"header"))
    assert mp4_moov_after_mdat(large64) is True

    need_fast, _ = decide_remux(faststart, "h264", "aac")
    assert need_fast is False
    need_slow, reason = decide_remux(slowstart, "h264", "aac")
    assert need_slow is True and "moov" in reason

    mkv = tmp_path / "clip.mkv"
    mkv.write_bytes(b"mkv")
    need_mkv, _ = decide_remux(mkv, "h264", "aac")
    assert need_mkv is True
    need_mkv_vp9, _ = decide_remux(mkv, "vp9", "opus")
    assert need_mkv_vp9 is False


def test_image_exif_and_webp_previews(tmp_path: Path):
    from PIL import Image

    img_path = tmp_path / "render_4k.jpg"
    img = Image.new("RGB", (2400, 1600), color=(40, 120, 200))
    exif = img.getexif()
    exif[0x9003] = "2024:09:14 18:22:11"  # DateTimeOriginal
    exif[0x0131] = "Blender 4.2"          # Software
    img.save(img_path, format="JPEG", exif=exif)

    insp = inspect_file(img_path)
    assert insp.kind == "image"
    assert insp.width == 2400 and insp.height == 1600
    assert insp.meta_creation_time == datetime(2024, 9, 14, 18, 22, 11, tzinfo=timezone.utc)
    assert insp.exif.get("Software") == "Blender 4.2"

    arts = generate_image_previews(img_path, tmp_path / "prev")
    assert arts.thumb_path and arts.thumb_path.exists()
    assert arts.preview_path and arts.preview_path.exists()
    with Image.open(arts.thumb_path) as t_im:
        assert max(t_im.size) == 400
    with Image.open(arts.preview_path) as v_im:
        assert max(v_im.size) == 1600


def test_merge_short_scenes_and_sampling():
    # Empty
    assert merge_short_scenes([], min_scene_sec=3.0) == []
    # Single short clip kept intact
    single = merge_short_scenes([(0.0, 1.8)], min_scene_sec=3.0)
    assert len(single) == 1 and single[0].end_sec == 1.8

    # Multiple scenes with leading, middle, and trailing flash cuts (<3s)
    raw = [(0.0, 1.2), (1.2, 8.0), (8.0, 9.5), (9.5, 16.0), (16.0, 17.5)]
    merged = merge_short_scenes(raw, min_scene_sec=3.0)
    assert all(sc.duration >= 3.0 for sc in merged)
    assert merged[0].start_sec == 0.0
    assert merged[-1].end_sec == 17.5
    assert [sc.scene_index for sc in merged] == list(range(len(merged)))

    ts3 = sample_scene_timestamps(10.0, 20.0, count=3)
    assert ts3 == [12.0, 15.0, 18.0]


def test_filename_folder_and_tech_tag_extraction():
    cands = extract_filename_and_folder_tags(
        collection_name="[Studio Lumina] Mega 4K Pack",
        path_in_archive="4K/Videos/[ArtistX] (Final Fantasy)/Tifa_Midnight_2160p_60fps.mp4",
        original_name="[ArtistX] Tifa_Midnight (Final Fantasy) 2160p.mp4",
    )
    by_name = {t["name"]: t for t in cands}
    assert by_name["artistx"]["category"] == "artist"
    assert by_name["artistx"]["status"] == "pending"
    assert by_name["final_fantasy"]["category"] == "series"
    assert by_name["studio_lumina"]["category"] == "artist"
    # Stopwords & resolution noise must NOT pollute pending tags
    assert "videos" not in by_name
    assert "4k" not in by_name
    assert "2160p" not in by_name

    insp = MediaInspection(
        kind="video", mime_type="video/mp4", width=3840, height=2160,
        duration_sec=180.0, fps=60.0, video_codec="hevc", has_audio=True, browser_playable=False,
    )
    tech = {t["name"]: t for t in generate_tech_tags(insp, remuxed=True)}
    for expected in ("4k", "60fps", "has_audio", "medium_video", "hevc", "needs_hw_decode", "faststart_remuxed"):
        assert expected in tech and tech[expected]["status"] == "approved"


def test_wd_dual_threshold_and_scene_aggregation():
    preds = {
        "1girl": ("general", 0.92),
        "bedroom": ("general", 0.33),          # gray zone -> pending
        "blurry_noise": ("general", 0.12),     # below pending -> dropped
        "tifa_lockhart": ("character", 0.55),  # below char auto 0.65 -> pending
        "aerith": ("character", 0.81),         # above char auto 0.65 -> approved
    }
    res = {t["name"]: t for t in classify_tag_predictions(preds, auto_threshold=0.45, pending_threshold=0.25, character_threshold=0.65)}
    assert res["1girl"]["status"] == "approved"
    assert res["bedroom"]["status"] == "pending"
    assert "blurry_noise" not in res
    assert res["tifa_lockhart"]["status"] == "pending"
    assert res["aerith"]["status"] == "approved"

    agg = aggregate_scene_tags_to_media([
        [{"name": "bedroom", "category": "general", "source": "wd_tagger", "confidence": 0.35, "status": "pending"}],
        [{"name": "bedroom", "category": "general", "source": "wd_tagger", "confidence": 0.72, "status": "approved"}],
    ])
    assert len(agg) == 1 and agg[0]["status"] == "approved" and agg[0]["confidence"] == 0.72


def test_captions_embeddings_vtt_hosts_yaml_and_keys():
    desc = aggregate_scene_captions(["A woman stands by the window.", "a woman stands by the window", "Camera zooms in warmly"])
    assert "Scene 1:" in desc and "Scene 2:" in desc and desc.count("window") == 1

    pooled = pool_embeddings([[1.0, 0.0], [0.0, 1.0]])
    assert pooled is not None
    assert abs(pooled[0] - 0.70710678) < 1e-5
    assert format_halfvec(l2_normalize([3.0, 4.0])) == "[0.600000,0.800000]"

    vtt = build_sprite_vtt(duration_sec=20.0, cols=5, rows=2, tile_w=160, tile_h=90, frame_count=10)
    assert "WEBVTT" in vtt and "sprite.webp#xywh=0,0,160,90" in vtt and "sprite.webp#xywh=640,90,160,90" in vtt
    assert len(compute_hover_segments(120.0, target_clips=8, clip_len=1.0)) == 8
    assert len(compute_hover_segments(3.5, target_clips=8, clip_len=1.0)) == 3

    assert detect_host("https://pixeldrain.com/u/AbCd1234") == "pixeldrain"
    assert PixeldrainDownloader.parse_url("https://pixeldrain.com/l/List99") == ("list", "List99")
    assert detect_host("https://gofile.io/d/XyZ789") == "gofile"
    assert detect_host("https://mega.nz/folder/abc#key") == "mega"
    assert detect_host("https://buzzheavier.com/f/12345") == "buzzheavier"
    assert detect_host("https://workupload.com/file/abcd1234") == "workupload"
    assert detect_host("https://files.catbox.moe/test.zip") == "catbox"

    batch = BatchInputSpec.from_yaml("""
common_passwords: [f95zone, secret]
collections:
  - collection: "Test Pack"
    password: "pw1"
    f95_thread: "https://f95zone.to/threads/1/"
    links:
      - "https://pixeldrain.com/u/abc"
""")
    assert len(batch.jobs) == 1 and batch.jobs[0].slug == "test-pack" and batch.common_passwords == ["f95zone", "secret"]

    assert make_job_key("Pack A", "ingest_file", "sub/a.mp4") == make_job_key("pack a", "INGEST_FILE", "sub/a.mp4")
    assert make_r2_key("uuid-1", "/thumb.webp") == "media/uuid-1/thumb.webp"
    meta = build_drive_file_metadata("vid.mp4", "parent1", created_time=datetime(2024, 1, 1, tzinfo=timezone.utc), app_properties={"sha256": "abc"})
    assert meta["createdTime"].startswith("2024-01-01T00:00:00") and meta["appProperties"]["sha256"] == "abc"
    assert classify_media_kind(Path("a.gif")) == "gif"
    assert parse_creation_time_str("2024-11-18T14:30:00.000000Z") == datetime(2024, 11, 18, 14, 30, 0, tzinfo=timezone.utc)
