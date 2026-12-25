from __future__ import annotations

import json
import zipfile
from datetime import datetime, timezone
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock

from PIL import Image

from media_vault_pipeline.ai.captioner import SceneCaptioner
from media_vault_pipeline.archives.planner import inspect_archive_7z
from media_vault_pipeline.archives.timestamps import parse_7z_slt_timestamp
from media_vault_pipeline.config import BatchInputSpec, CollectionJobSpec, PipelineConfig
from media_vault_pipeline.db import safe_json_dumps, sanitize_pg_text
from media_vault_pipeline.downloaders.base import DownloadedFile
from media_vault_pipeline.media.inspect import inspect_file
from media_vault_pipeline.pipeline import MediaVaultPipeline
from media_vault_pipeline.storage.drive import DriveUploader, build_drive_file_metadata


def test_batch_yaml_top_level_list():
    raw = """
- collection: "TopListPack"
  links:
    - "https://pixeldrain.com/u/abc123"
"""
    spec = BatchInputSpec.from_yaml(raw)
    assert len(spec.jobs) == 1
    assert spec.jobs[0].collection == "TopListPack"
    assert spec.common_passwords == []


def test_7z_timestamp_parses_iso_offset():
    ts = parse_7z_slt_timestamp("2024-11-18 21:30:00.1234567+07:00")
    assert ts.tz_known is True
    assert ts.dt_utc == datetime(2024, 11, 18, 14, 30, 0, 123456, tzinfo=timezone.utc)


def test_7z_unencrypted_headers_encrypted_data_probes_password_and_sets_utc_env(monkeypatch, tmp_path: Path):
    archive = tmp_path / "secret.rar"
    archive.write_bytes(b"fake")

    seen_calls: list[tuple[list[str], str | None]] = []

    slt_output = """
7-Zip 23.01

Solid = -

----------
Path = clips/video.mp4
Folder = -
Size = 1024
Modified = 2024-11-18 14:30:00
Encrypted = +
"""

    def fake_run(cmd, capture_output=True, text=True, check=False, env=None):
        seen_calls.append((list(cmd), (env or {}).get("TZ")))
        if cmd[1] == "l":
            # Unencrypted headers succeed with empty password `-p`!
            return SimpleNamespace(returncode=0, stdout=slt_output, stderr="")
        if cmd[1] == "t":
            if "-pcorrectpw" in cmd:
                return SimpleNamespace(returncode=0, stdout="Everything is Ok", stderr="")
            return SimpleNamespace(returncode=2, stdout="", stderr="Wrong password")
        raise AssertionError(f"unexpected cmd: {cmd}")

    monkeypatch.setattr("media_vault_pipeline.archives.planner.shutil.which", lambda name: "/usr/bin/7z")
    monkeypatch.setattr("media_vault_pipeline.archives.planner.subprocess.run", fake_run)

    is_solid, entries, working_pw = inspect_archive_7z(archive, [None, "wrongpw", "correctpw"])
    assert is_solid is False
    assert len(entries) == 1
    assert working_pw == "correctpw"
    # Every 7z call must enforce TZ=UTC and -scsUTF-8
    assert all(tz == "UTC" for _, tz in seen_calls)
    assert all("-scsUTF-8" in cmd for cmd, _ in seen_calls)


def test_drive_metadata_utf8_byte_limit_and_zero_byte_upload(tmp_path: Path):
    # Multi-byte Vietnamese / Japanese string must stay <= 124 UTF-8 bytes including key!
    vn_val = "Thư viện cá nhân chất lượng 4K nguyên bản " * 10
    meta = build_drive_file_metadata(
        name="clip.mp4",
        parent_id="root",
        created_time=datetime(2024, 5, 1, 10, 0, 0),  # naive datetime safely coerced to UTC
        app_properties={"collection": vn_val},
    )
    assert meta["createdTime"].endswith("Z")
    k, v = "collection", meta["appProperties"]["collection"]
    assert len(k.encode("utf-8")) + len(v.encode("utf-8")) <= 124

    # Test 0-byte upload avoids resumable MediaFileUpload and calls metadata create directly
    empty_file = tmp_path / ".nomedia"
    empty_file.write_bytes(b"")

    uploader = DriveUploader.__new__(DriveUploader)
    uploader._folder_cache = {("root", "Library"): "folder-lib"}
    mock_files = MagicMock()
    mock_files.create.return_value.execute.return_value = {"id": "empty-drive-id"}
    uploader.service = MagicMock()
    uploader.service.files.return_value = mock_files

    file_id = uploader.upload_resumable(empty_file, "/Library")
    assert file_id == "empty-drive-id"
    # Ensure media_body was NOT passed for 0-byte files
    call_kwargs = mock_files.create.call_args.kwargs
    assert "media_body" not in call_kwargs

    # Verify single-quote escaping in folder search queries
    mock_files.list.return_value.execute.return_value = {"files": [{"id": "sub-id"}]}
    sub_id = uploader.ensure_folder_path("/Library/Artist's Pack")
    assert sub_id == "sub-id"
    listed_q = mock_files.list.call_args.kwargs["q"]
    assert r"name='Artist\'s Pack'" in listed_q


def test_db_sanitize_pg_json_and_text_strips_nul_and_nan():
    assert sanitize_pg_text("hello\x00world") == "helloworld"
    dumped = safe_json_dumps(
        {
            "bad\x00key": "val\x00ue",
            "nan_num": float("nan"),
            "inf_num": float("inf"),
            "nested": [1, "a\x00b", float("-inf")],
        }
    )
    parsed = json.loads(dumped)
    assert parsed == {"badkey": "value", "nan_num": None, "inf_num": None, "nested": [1, "ab", None]}


def test_inspect_skips_attached_pic_and_checks_container_playability(monkeypatch, tmp_path: Path):
    vid = tmp_path / "movie.mkv"
    vid.write_bytes(b"\x1a\x45\xdf\xa3fake")

    fake_probe = {
        "format": {"duration": "120.5", "bit_rate": "8000000"},
        "streams": [
            {
                "codec_type": "video",
                "codec_name": "mjpeg",
                "width": 600,
                "height": 600,
                "disposition": {"attached_pic": 1},
            },
            {
                "codec_type": "video",
                "codec_name": "h264",
                "width": 3840,
                "height": 2160,
                "avg_frame_rate": "60/1",
                "disposition": {"attached_pic": 0},
            },
            {
                "codec_type": "audio",
                "codec_name": "ac3",
            },
        ],
    }
    monkeypatch.setattr("media_vault_pipeline.media.inspect.run_ffprobe", lambda _p: fake_probe)

    info = inspect_file(vid)
    assert info.video_codec == "h264"
    assert info.width == 3840 and info.height == 2160
    assert info.audio_codec == "ac3"
    # MKV + AC3 cannot be losslessly remuxed to browser-compatible MP4 -> must NOT be marked browser_playable!
    assert info.needs_remux is False
    assert info.browser_playable is False


def test_captioner_prepare_image_downscales_4k(tmp_path: Path):
    img_path = tmp_path / "4k.png"
    Image.new("RGB", (3840, 2160), (20, 40, 80)).save(img_path, format="PNG")
    prepared = SceneCaptioner._prepare_image(img_path, max_side=1024)
    assert max(prepared.size) == 1024
    assert prepared.size == (1024, 576)


class _FakeDB:
    def __init__(self):
        self.jobs: dict[str, dict] = {}
        self.archives: list[dict] = []
        self.media: dict[str, dict] = {}

    def close(self):
        pass

    def upsert_collection(self, name, slug, notes="", f95_thread_url=""):
        return "col-1"

    def upsert_source(self, *args, **kwargs):
        return "src-1"

    def get_job(self, key):
        return self.jobs.get(key)

    def is_job_done(self, key):
        j = self.jobs.get(key)
        return bool(j and j["status"] == "done")

    def start_job(self, key, stage, collection_id=None, checkpoint=None):
        prev = self.jobs.get(key, {})
        merged_cp = dict(prev.get("checkpoint") or {})
        merged_cp.update(checkpoint or {})
        self.jobs[key] = {"job_key": key, "stage": stage, "status": "running", "checkpoint": merged_cp}
        return self.jobs[key]

    def complete_job(self, key, checkpoint=None, status="done"):
        merged_cp = dict(self.jobs[key].get("checkpoint") or {})
        merged_cp.update(checkpoint or {})
        self.jobs[key]["status"] = status
        self.jobs[key]["checkpoint"] = merged_cp

    def fail_job(self, key, err):
        self.jobs.setdefault(key, {"job_key": key, "checkpoint": {}})
        self.jobs[key]["status"] = "failed"
        self.jobs[key]["error_message"] = err

    def insert_archive(self, **kwargs):
        self.archives.append(kwargs)
        return f"arch-{len(self.archives)}"

    def write_media_bundle(self, media_record, media_tags, scenes):
        self.media[media_record["id"]] = dict(media_record)
        return media_record["id"]


class _FakeDrive:
    def __init__(self, fail_on_name: str | None = None):
        self.uploads: list[tuple[str, str]] = []
        self.fail_on_name = fail_on_name

    def upload_resumable(self, local_path, drive_folder_path, filename=None, **kwargs):
        name = filename or local_path.name
        if self.fail_on_name and name == self.fail_on_name:
            raise RuntimeError("simulated Drive outage")
        self.uploads.append((drive_folder_path, name))
        return f"drv-{len(self.uploads)}"


class _FakeR2:
    def __init__(self):
        self.keys: list[str] = []

    def upload_file(self, local_path, key, content_type=None):
        self.keys.append(key)
        return key


def test_pipeline_no_cross_archive_collision_staged_backfill_and_keep_on_failure(monkeypatch, tmp_path: Path):
    # Create two separate zips in the same collection containing an identically named image `01.png`
    img_bytes_path = tmp_path / "seed.png"
    Image.new("RGB", (600, 400), (180, 90, 60)).save(img_bytes_path, format="PNG")
    img_bytes = img_bytes_path.read_bytes()

    dl_dir = tmp_path / "work" / "downloads" / "pack"
    dl_dir.mkdir(parents=True)
    zip_a = dl_dir / "pack_a.zip"
    zip_b = dl_dir / "pack_b.zip"
    with zipfile.ZipFile(zip_a, "w") as zf:
        zf.writestr("01.png", img_bytes)
    with zipfile.ZipFile(zip_b, "w") as zf:
        zf.writestr("01.png", img_bytes)

    def make_fake_downloader(path_map):
        class _DL:
            def download(self, url, dest_dir):
                p = path_map[url]
                return [DownloadedFile(local_path=p, original_filename=p.name, source_url=url, host="direct", size_bytes=p.stat().st_size, sha256="abc")]

        return lambda url, **kwargs: _DL()

    monkeypatch.setattr(
        "media_vault_pipeline.pipeline.get_downloader",
        make_fake_downloader({"https://x/a.zip": zip_a, "https://x/b.zip": zip_b}),
    )

    fake_db = _FakeDB()
    fake_drive = _FakeDrive()
    fake_r2 = _FakeR2()

    # Phase P1: upload originals only (no previews, no AI)
    cfg = PipelineConfig(work_dir=tmp_path / "work", generate_previews=False, run_ai_analysis=False, upload_original_archives=True)
    pipe = MediaVaultPipeline.__new__(MediaVaultPipeline)
    pipe.cfg = cfg
    pipe.db = fake_db
    pipe.drive = fake_drive
    pipe.r2 = None
    pipe._tagger = pipe._captioner = pipe._bge = pipe._siglip = None

    spec = CollectionJobSpec(collection="Pack", links=["https://x/a.zip", "https://x/b.zip"])
    res_p1 = pipe.process_collection(spec, common_passwords=[])
    assert res_p1 == {"ingested": 2, "skipped": 0, "failed": 0}
    # Both identically named `01.png` across zip_a and zip_b MUST be preserved separately (no dedup/collision!)
    assert len(fake_db.media) == 2
    assert all(len(a["entries"]) == 1 for a in fake_db.archives)
    p1_drive_uploads = len(fake_drive.uploads)

    # Re-create zips to simulate Phase P2 incremental backfill (generate_previews=True)
    with zipfile.ZipFile(zip_a, "w") as zf:
        zf.writestr("01.png", img_bytes)
    with zipfile.ZipFile(zip_b, "w") as zf:
        zf.writestr("01.png", img_bytes)

    pipe.cfg.generate_previews = True
    pipe.r2 = fake_r2
    res_p2 = pipe.process_collection(spec, common_passwords=[])
    assert res_p2 == {"ingested": 2, "skipped": 0, "failed": 0}
    # P2 MUST reuse existing media_id & drive_file_id without re-uploading originals to Drive!
    assert len(fake_db.media) == 2
    assert len(fake_drive.uploads) == p1_drive_uploads
    assert len(fake_r2.keys) == 4  # thumb.webp + view_1600.webp for each of 2 images

    # Re-run P2 again -> now everything is skipped cleanly!
    with zipfile.ZipFile(zip_a, "w") as zf:
        zf.writestr("01.png", img_bytes)
    with zipfile.ZipFile(zip_b, "w") as zf:
        zf.writestr("01.png", img_bytes)
    res_p2_again = pipe.process_collection(spec, common_passwords=[])
    assert res_p2_again == {"ingested": 0, "skipped": 2, "failed": 0}

    # Verify partial failure preserves local archive on disk instead of unlinking it!
    zip_fail = dl_dir / "pack_fail.zip"
    with zipfile.ZipFile(zip_fail, "w") as zf:
        zf.writestr("boom.png", img_bytes)
    monkeypatch.setattr("media_vault_pipeline.pipeline.get_downloader", make_fake_downloader({"https://x/fail.zip": zip_fail}))
    pipe.drive = _FakeDrive(fail_on_name="boom.png")
    pipe.cfg.upload_original_archives = False
    res_fail = pipe.process_collection(CollectionJobSpec(collection="PackFail", links=["https://x/fail.zip"]), common_passwords=[])
    assert res_fail["failed"] == 1
    assert zip_fail.exists()


def test_gif_previews_emit_numeric_fps_filter(monkeypatch, tmp_path: Path):
    from media_vault_pipeline.media.previews import generate_gif_previews

    gif_path = tmp_path / "anim.gif"
    gif_path.write_bytes(b"GIF89a")

    recorded_vfs: list[str] = []

    def fake_run(cmd, check=False, **kwargs):
        if "-vf" in cmd:
            vf = cmd[cmd.index("-vf") + 1]
            if str(cmd[-1]).endswith(".mp4"):
                recorded_vfs.append(vf)
        Path(cmd[-1]).write_bytes(b"out")
        return SimpleNamespace(returncode=0, stdout=b"", stderr=b"")

    monkeypatch.setattr("media_vault_pipeline.media.previews.shutil.which", lambda _n: "/usr/bin/ffmpeg")
    monkeypatch.setattr("media_vault_pipeline.media.previews.subprocess.run", fake_run)

    # 100fps GIF capped to 30.000
    generate_gif_previews(gif_path, tmp_path / "out_100", source_fps=100.0)
    # 12.5fps GIF preserved as 12.500
    generate_gif_previews(gif_path, tmp_path / "out_12", source_fps=12.5)
    # Unknown / invalid source_fps defaults to 24.000
    generate_gif_previews(gif_path, tmp_path / "out_none", source_fps=None)
    generate_gif_previews(gif_path, tmp_path / "out_zero", source_fps=0.0)
    generate_gif_previews(gif_path, tmp_path / "out_nan", source_fps=float("nan"))

    assert recorded_vfs[0].startswith("fps=30.000,")
    assert recorded_vfs[1].startswith("fps=12.500,")
    assert recorded_vfs[2].startswith("fps=24.000,")
    assert recorded_vfs[3].startswith("fps=24.000,")
    assert recorded_vfs[4].startswith("fps=24.000,")
    assert all("min(" not in vf.split(",")[0] for vf in recorded_vfs)


def test_gif_extract_scene_frames_falls_back_to_zero_seek(monkeypatch, tmp_path: Path):
    from media_vault_pipeline.ai.scenes import SceneSpan, extract_scene_frames

    gif_path = tmp_path / "short.gif"
    gif_path.write_bytes(b"GIF89a")
    calls: list[list[str]] = []

    def fake_run(cmd, capture_output=True, check=False):
        calls.append(list(cmd))
        out_path = Path(cmd[-1])
        if out_path.suffix == ".webp":
            out_path.write_bytes(b"WEBP")
            return SimpleNamespace(returncode=0, stdout=b"", stderr=b"")
        ss_val = cmd[cmd.index("-ss") + 1]
        # Simulate short 0.1s GIF where timestamps > 0.1s fail, while 0.000 fallback succeeds.
        if float(ss_val) > 0.1:
            return SimpleNamespace(returncode=1, stdout=b"", stderr=b"eof")
        out_path.write_bytes(b"JPEG")
        return SimpleNamespace(returncode=0, stdout=b"", stderr=b"")

    monkeypatch.setattr("media_vault_pipeline.ai.scenes.shutil.which", lambda _n: "/usr/bin/ffmpeg")
    monkeypatch.setattr("media_vault_pipeline.ai.scenes.subprocess.run", fake_run)

    res = extract_scene_frames(gif_path, [SceneSpan(scene_index=0, start_sec=0.0, end_sec=1.0)], tmp_path / "frames", frames_per_scene=3)
    frames, kf = res[0]
    assert len(frames) == 3
    assert kf is not None and kf.exists()
    # Confirm 0.000 fallback was attempted for each out-of-range sampled timestamp
    fallback_calls = [c for c in calls if "-ss" in c and c[c.index("-ss") + 1] == "0.000"]
    assert len(fallback_calls) == 3


def test_low_vram_config_batched_ai_phases_ort_options_and_unload(monkeypatch, tmp_path: Path):
    import sys
    from media_vault_pipeline.ai.captioner import SceneCaptioner
    from media_vault_pipeline.ai.embeddings import BgeM3Embedder, SiglipEmbedder
    from media_vault_pipeline.ai.scenes import SceneSpan
    from media_vault_pipeline.ai.tagger import WDEva02Tagger
    from media_vault_pipeline.config import resolve_low_vram_mode
    from media_vault_pipeline.media.inspect import MediaInspection

    # 1. resolve_low_vram_mode explicit & auto (T4 16GB vs A100 40GB)
    assert resolve_low_vram_mode("true") is True
    assert resolve_low_vram_mode("false") is False

    fake_torch_t4 = SimpleNamespace(
        cuda=SimpleNamespace(
            is_available=lambda: True,
            get_device_properties=lambda _idx: SimpleNamespace(total_memory=16 * 1024**3),
            empty_cache=MagicMock(),
        )
    )
    monkeypatch.setitem(sys.modules, "torch", fake_torch_t4)
    assert resolve_low_vram_mode("auto") is True

    fake_torch_a100 = SimpleNamespace(
        cuda=SimpleNamespace(
            is_available=lambda: True,
            get_device_properties=lambda _idx: SimpleNamespace(total_memory=40 * 1024**3),
            empty_cache=MagicMock(),
        )
    )
    monkeypatch.setitem(sys.modules, "torch", fake_torch_a100)
    assert resolve_low_vram_mode("auto") is False

    monkeypatch.setenv("COLAB_LOW_VRAM", "true")
    cfg_low = PipelineConfig.from_env()
    assert cfg_low.is_low_vram() is True

    # 2. Pipeline places BGE & SigLIP on CPU when low_vram=True, while keeping VLM on GPU
    pipe = MediaVaultPipeline.__new__(MediaVaultPipeline)
    pipe.cfg = PipelineConfig(work_dir=tmp_path, low_vram="true")
    pipe.db = _FakeDB()
    pipe.drive = _FakeDrive()
    pipe.r2 = _FakeR2()
    pipe._tagger = pipe._captioner = pipe._bge = pipe._siglip = None

    assert pipe._get_bge().device == "cpu"
    assert pipe._get_siglip().device == "cpu"
    assert pipe._get_tagger().low_vram is True

    # 3. WDEva02Tagger configures CUDAExecutionProvider with kSameAsRequested + falls back to CPU on CUDA error
    csv_file = tmp_path / "selected_tags.csv"
    csv_file.write_text("tag_id,name,category,count\n0,1girl,0,1000\n", encoding="utf-8")
    seen_ort_providers: list = []

    class _FakeSession:
        def get_inputs(self):
            return [SimpleNamespace(name="input", shape=[1, 448, 448, 3])]

    def fake_inference_session(model_path, providers=None, sess_options=None):
        seen_ort_providers.append(providers)
        if isinstance(providers[0], tuple) and providers[0][0] == "CUDAExecutionProvider":
            raise RuntimeError("simulated CUDA init OOM")
        return _FakeSession()

    class _FakeSessionOptions:
        enable_mem_pattern = True

    fake_ort = SimpleNamespace(
        get_available_providers=lambda: ["CUDAExecutionProvider", "CPUExecutionProvider"],
        SessionOptions=_FakeSessionOptions,
        InferenceSession=fake_inference_session,
    )
    fake_hf = SimpleNamespace(hf_hub_download=lambda repo_id, filename: str(csv_file if filename.endswith(".csv") else tmp_path / "model.onnx"))
    monkeypatch.setitem(sys.modules, "onnxruntime", fake_ort)
    monkeypatch.setitem(sys.modules, "huggingface_hub", fake_hf)

    tagger_real = WDEva02Tagger(low_vram=True)
    tagger_real.load()
    assert seen_ort_providers[0][0] == ("CUDAExecutionProvider", {"arena_extend_strategy": "kSameAsRequested"})
    assert seen_ort_providers[1] == ["CPUExecutionProvider"]
    tagger_real.unload()
    assert tagger_real._session is None

    # 4. Batched phase ordering & single batched calls to bge.embed_texts and siglip.embed_images
    events: list[str] = []
    bge_calls: list[list[str]] = []
    siglip_calls: list[list[Path]] = []

    class _MockTagger:
        def tag_frames(self, paths):
            events.append(f"tag:{len(paths)}")
            return [{"name": "1girl", "category": "general", "source": "wd_tagger", "confidence": 0.9, "status": "approved"}]

        def unload(self):
            events.append("unload:tagger")

    class _MockCaptioner:
        def __init__(self):
            self.n = 0

        def caption_image(self, path):
            self.n += 1
            events.append(f"cap:{path.name}")
            # Scene 2 returns empty caption to verify index alignment when a scene has no caption
            return "" if self.n == 2 else f"Caption {self.n}."

        def unload(self):
            events.append("unload:captioner")

    class _MockBGE:
        def embed_texts(self, texts):
            events.append(f"bge:{len(texts)}")
            bge_calls.append(list(texts))
            return [[float(i + 1), 0.0] for i in range(len(texts))]

        def unload(self):
            events.append("unload:bge")

    class _MockSiglip:
        def embed_images(self, paths):
            events.append(f"siglip:{len(paths)}")
            siglip_calls.append(list(paths))
            return [[1.0, 0.0], [0.0, 1.0], [1.0, 0.0]]

        def unload(self):
            events.append("unload:siglip")

    scenes = [
        SceneSpan(0, 0.0, 5.0),
        SceneSpan(1, 5.0, 10.0),
        SceneSpan(2, 10.0, 15.0),
    ]
    extracted = {}
    for idx in range(3):
        f0 = tmp_path / f"s{idx}_0.jpg"
        f1 = tmp_path / f"s{idx}_mid.jpg"
        f2 = tmp_path / f"s{idx}_2.jpg"
        kf = tmp_path / f"s{idx}.webp"
        for p in (f0, f1, f2, kf):
            p.write_bytes(b"x")
        extracted[idx] = ([f0, f1, f2], kf)

    monkeypatch.setattr("media_vault_pipeline.pipeline.detect_scenes_adaptive", lambda *a, **kw: scenes)
    monkeypatch.setattr("media_vault_pipeline.pipeline.extract_scene_frames", lambda *a, **kw: extracted)
    empty_cache_calls = []
    monkeypatch.setattr("media_vault_pipeline.pipeline._empty_cuda_cache", lambda: empty_cache_calls.append(1))

    pipe._tagger = _MockTagger()
    pipe._captioner = _MockCaptioner()
    pipe._bge = _MockBGE()
    pipe._siglip = _MockSiglip()

    res = pipe._run_ai_for_media("med-1", tmp_path / "vid.mp4", MediaInspection(kind="video", mime_type="video/mp4", duration_sec=15.0), tmp_path / "ai")

    # Strict phase ordering in low_vram=True: all tags -> unload tagger -> all captions -> 1 batch bge -> 1 batch siglip
    assert events == [
        "tag:3", "tag:3", "tag:3",
        "unload:tagger",
        "cap:s0_mid.jpg", "cap:s1_mid.jpg", "cap:s2_mid.jpg",
        "bge:3",     # 2 non-empty scene captions + 1 aggregated media description
        "siglip:3",  # all 3 middle frames in one call
    ]
    assert len(bge_calls) == 1 and len(bge_calls[0]) == 3
    assert len(siglip_calls) == 1 and [p.name for p in siglip_calls[0]] == ["s0_mid.jpg", "s1_mid.jpg", "s2_mid.jpg"]
    assert res["scenes"][0]["text_emb"] == [1.0, 0.0]
    assert res["scenes"][1]["text_emb"] is None
    assert res["scenes"][2]["text_emb"] == [2.0, 0.0]
    assert res["text_emb"] == [3.0, 0.0]
    assert res["img_emb"] is not None
    assert len(empty_cache_calls) >= 4

    # Verify unload() helpers exist and work cleanly on real wrapper classes too
    for obj in (BgeM3Embedder(), SiglipEmbedder(), SceneCaptioner()):
        obj.unload()
    pipe.close()
    assert "unload:captioner" in events

    # 5. BgeM3Embedder(device="cpu") passes `devices=["cpu"]` on FlagEmbedding 1.3+ (never silently grabbing CUDA)
    captured_flag_kwargs: list[dict] = []

    class _FakeFlagV13:
        def __init__(self, model_name, use_fp16=True, devices=None, **kwargs):
            captured_flag_kwargs.append({"model_name": model_name, "use_fp16": use_fp16, "devices": devices, **kwargs})

    monkeypatch.setitem(sys.modules, "FlagEmbedding", SimpleNamespace(BGEM3FlagModel=_FakeFlagV13))
    bge_cpu = BgeM3Embedder(device="cpu")
    bge_cpu.load()
    assert captured_flag_kwargs == [{"model_name": "BAAI/bge-m3", "use_fp16": False, "devices": ["cpu"]}]

    # 6. WDEva02Tagger runtime CUDA inference error falls back cleanly to CPUExecutionProvider
    run_attempts: list[str] = []

    class _FlakyCudaSession:
        def get_inputs(self):
            return [SimpleNamespace(name="input", shape=[1, 448, 448, 3])]

        def run(self, _out, _feed):
            run_attempts.append("cuda")
            raise RuntimeError("CUDA OOM during run")

    class _HealthyCpuSession:
        def get_inputs(self):
            return [SimpleNamespace(name="input", shape=[1, 448, 448, 3])]

        def run(self, _out, _feed):
            run_attempts.append("cpu")
            return [[[0.9]]]

    def fake_session_runtime_fallback(model_path, providers=None, sess_options=None):
        if isinstance(providers[0], tuple) and providers[0][0] == "CUDAExecutionProvider":
            return _FlakyCudaSession()
        return _HealthyCpuSession()

    monkeypatch.setitem(
        sys.modules,
        "onnxruntime",
        SimpleNamespace(
            get_available_providers=lambda: ["CUDAExecutionProvider", "CPUExecutionProvider"],
            SessionOptions=_FakeSessionOptions,
            InferenceSession=fake_session_runtime_fallback,
        ),
    )
    img_tag_test = tmp_path / "tag_me.png"
    Image.new("RGB", (32, 32), (255, 0, 0)).save(img_tag_test, format="PNG")
    tagger_fallback = WDEva02Tagger(low_vram=True)
    monkeypatch.setattr(tagger_fallback, "_preprocess", lambda _p: [[[0.0]]])
    tags_out = tagger_fallback.tag_frames([img_tag_test])
    assert run_attempts == ["cuda", "cpu"]
    assert tagger_fallback.device == "cpu"
    assert len(tags_out) == 1 and tags_out[0]["name"] == "1girl"


def test_downloader_estimate_size_and_drive_staging_routing_cleanup_and_quota(monkeypatch, tmp_path: Path, caplog):
    from media_vault_pipeline.downloaders.gofile import GofileDownloader
    from media_vault_pipeline.downloaders.other_hosts import CatboxDownloader, DirectDownloader
    from media_vault_pipeline.downloaders.pixeldrain import PixeldrainDownloader

    # 1. estimate_size for Pixeldrain (file & list), Gofile, Direct/Catbox
    def fake_get(url, **kwargs):
        if "/api/file/abc/info" in url:
            return SimpleNamespace(raise_for_status=lambda: None, json=lambda: {"size": 12345})
        if "/api/list/lst" in url:
            return SimpleNamespace(raise_for_status=lambda: None, json=lambda: {"files": [{"size": 100}, {"size": 250}]})
        raise AssertionError(url)

    monkeypatch.setattr("media_vault_pipeline.downloaders.pixeldrain.requests.get", fake_get)
    pd = PixeldrainDownloader()
    assert pd.estimate_size("https://pixeldrain.com/u/abc") == 12345
    assert pd.estimate_size("https://pixeldrain.com/l/lst") == 350

    monkeypatch.setattr(
        "media_vault_pipeline.downloaders.base.requests.head",
        lambda url, **kw: SimpleNamespace(status_code=200, headers={"Content-Length": "987654"}),
    )
    assert DirectDownloader().estimate_size("https://example.com/big.7z") == 987654
    assert CatboxDownloader().estimate_size("https://files.catbox.moe/big.zip") == 987654

    gf = GofileDownloader()
    monkeypatch.setattr(gf, "_create_guest_token", lambda s: "tok")
    monkeypatch.setattr(gf, "_fetch_wt", lambda s: "wt")
    monkeypatch.setattr(gf, "_collect_files", lambda s, cid, tok, wt, rel: [(Path("."), {"size": 500}), (Path("sub"), {"size": 700})])
    assert gf.estimate_size("https://gofile.io/d/folder1") == 1200

    # 2. >150GB archive routes Stage 2 downloads directly to Drive _staging/downloads/<slug>,
    #    cleans up single_file downloads and Drive _staging subdirs on 0 failures, and logs quota warning >=85%.
    drive_mount = tmp_path / "drive" / "MyDrive"
    drive_mount.mkdir(parents=True)
    staging_dir = drive_mount / "_staging"

    img_seed = tmp_path / "seed.png"
    Image.new("RGB", (64, 64), (10, 20, 30)).save(img_seed, format="PNG")
    img_bytes = img_seed.read_bytes()

    observed_dest_dirs: list[Path] = []
    downloaded_paths: list[Path] = []

    class _BigSingleFileDownloader:
        def estimate_size(self, url):
            return 160 * (1024**3)  # 160 GiB > 150 GiB threshold

        def download(self, url, dest_dir: Path):
            observed_dest_dirs.append(dest_dir)
            out = dest_dir / "huge_render.png"
            out.write_bytes(img_bytes)
            downloaded_paths.append(out)
            return [
                DownloadedFile(
                    local_path=out,
                    original_filename=out.name,
                    source_url=url,
                    host="direct",
                    size_bytes=len(img_bytes),
                    sha256="abc",
                )
            ]

    monkeypatch.setattr("media_vault_pipeline.pipeline.get_downloader", lambda url, **kw: _BigSingleFileDownloader())

    class _QuotaDrive(_FakeDrive):
        def get_storage_quota(self):
            return {
                "limit_bytes": 100 * 1024**3,
                "usage_bytes": 90 * 1024**3,
                "usage_in_drive_bytes": 90 * 1024**3,
                "used_percent": 90.0,
                "warning": True,
            }

    cfg = PipelineConfig(
        work_dir=tmp_path / "work",
        drive_staging_dir=staging_dir,
        staging_threshold_gb=150.0,
        generate_previews=False,
        run_ai_analysis=False,
        upload_original_archives=False,
    )
    pipe = MediaVaultPipeline.__new__(MediaVaultPipeline)
    pipe.cfg = cfg
    pipe.db = _FakeDB()
    pipe.drive = _QuotaDrive()
    pipe.r2 = None
    pipe._tagger = pipe._captioner = pipe._bge = pipe._siglip = None

    # Pre-create staging extract dir too so we verify both _staging/<slug> and _staging/downloads/<slug> get cleaned.
    (staging_dir / "huge-pack").mkdir(parents=True)
    (staging_dir / "huge-pack" / "leftover.tmp").write_bytes(b"tmp")

    batch = BatchInputSpec(jobs=[CollectionJobSpec(collection="Huge Pack", links=["https://example.com/huge_render.png"])])
    with caplog.at_level("WARNING"):
        stats = pipe.run_batch(batch)

    assert stats["files_ingested"] == 1 and stats["files_failed"] == 0
    assert observed_dest_dirs == [staging_dir / "downloads" / "huge-pack"]
    # single_file download MUST be cleaned up on success
    assert not downloaded_paths[0].exists()
    # Both Drive _staging collection directories MUST be removed once collection finishes with 0 failures
    assert not (staging_dir / "huge-pack").exists()
    assert not (staging_dir / "downloads" / "huge-pack").exists()
    # Quota warning >= 85% logged in run_batch
    assert any("quota warning" in rec.message.lower() for rec in caplog.records)

    # 3. Low local disk headroom (<25GB remaining after download) ALSO routes to Drive _staging even if < 150GB
    monkeypatch.setattr(
        "media_vault_pipeline.pipeline.shutil.disk_usage",
        lambda _p: SimpleNamespace(total=200 * 1024**3, used=170 * 1024**3, free=30 * 1024**3),
    )
    routed = pipe._resolve_download_dir(
        spec=CollectionJobSpec(collection="Headroom Pack", links=["https://example.com/a.zip"]),
        estimated_bytes=10 * (1024**3),  # 30GB free - 10GB = 20GB < 25GB headroom
        local_dir=cfg.work_dir / "downloads" / "headroom-pack",
        staging_dl_dir=staging_dir / "downloads" / "headroom-pack",
        threshold_bytes=150 * (1024**3),
    )
    assert routed == staging_dir / "downloads" / "headroom-pack"


def test_db_write_media_bundle_preserves_rejected_tags():
    from media_vault_pipeline.db import DatabaseClient

    executed_sql: list[str] = []

    class _FakeCursor:
        def __enter__(self):
            return self

        def __exit__(self, *args):
            return False

        def execute(self, sql, params=None):
            executed_sql.append(" ".join(sql.split()))

        def fetchone(self):
            last = executed_sql[-1]
            if "INSERT INTO tags" in last:
                return {"id": 42, "alias_of": None}
            if "INSERT INTO scenes" in last:
                return {"id": "scene-uuid-1"}
            return {"id": "row-1"}

    class _FakeConn:
        closed = False

        def cursor(self):
            return _FakeCursor()

        def commit(self):
            pass

        def rollback(self):
            pass

    client = DatabaseClient.__new__(DatabaseClient)
    client.database_url = "postgres://fake"
    client._conn = _FakeConn()

    client.write_media_bundle(
        media_record={
            "id": "med-1",
            "collection_id": "col-1",
            "kind": "video",
            "drive_path": "/Library/Pack/a.mp4",
            "path_in_archive": "a.mp4",
            "original_name": "a.mp4",
        },
        media_tags=[{"name": "1girl", "category": "general", "source": "wd_tagger", "confidence": 0.9, "status": "approved"}],
        scenes=[
            {
                "scene_index": 0,
                "start_sec": 0.0,
                "end_sec": 5.0,
                "caption": "hello",
                "tags": [{"name": "1girl", "category": "general", "source": "wd_tagger", "confidence": 0.9, "status": "approved"}],
            }
        ],
    )

    media_tag_sql = next(s for s in executed_sql if "INSERT INTO media_tags" in s)
    scene_tag_sql = next(s for s in executed_sql if "INSERT INTO scene_tags" in s)

    assert "WHEN media_tags.status = 'rejected' THEN 'rejected'" in media_tag_sql
    assert "WHEN scene_tags.status = 'rejected' THEN 'rejected'" in scene_tag_sql
    assert "updated_at" not in scene_tag_sql
    # Ensure rejected check precedes approved promotion in SQL CASE evaluation order
    assert media_tag_sql.index("= 'rejected'") < media_tag_sql.index("= 'approved'")
    assert scene_tag_sql.index("= 'rejected'") < scene_tag_sql.index("= 'approved'")


def test_gif_inspect_fps_falls_back_from_zero_avg_frame_rate(monkeypatch, tmp_path: Path):
    gif = tmp_path / "anim.gif"
    gif.write_bytes(b"GIF89a")

    fake_probe = {
        "format": {"duration": "2.0"},
        "streams": [
            {
                "codec_type": "video",
                "codec_name": "gif",
                "width": 640,
                "height": 480,
                "avg_frame_rate": "0/0",
                "r_frame_rate": "15/1",
            }
        ],
    }
    monkeypatch.setattr("media_vault_pipeline.media.inspect.run_ffprobe", lambda _p: fake_probe)
    info = inspect_file(gif)
    assert info.fps == 15.0

    fake_probe["streams"][0]["avg_frame_rate"] = "0/1"
    fake_probe["streams"][0]["r_frame_rate"] = "100/1"
    info2 = inspect_file(gif)
    assert info2.fps == 100.0


def test_multipart_mid_collection_staging_relocation_and_no_headroom_double_count(monkeypatch, tmp_path: Path):
    drive_mount = tmp_path / "drive" / "MyDrive"
    drive_mount.mkdir(parents=True)
    staging_dir = drive_mount / "_staging"

    cfg = PipelineConfig(
        work_dir=tmp_path / "work",
        drive_staging_dir=staging_dir,
        staging_threshold_gb=150.0,
        generate_previews=False,
        run_ai_analysis=False,
        upload_original_archives=False,
    )
    pipe = MediaVaultPipeline.__new__(MediaVaultPipeline)
    pipe.cfg = cfg
    pipe.db = _FakeDB()
    pipe.drive = _FakeDrive()
    pipe.r2 = None
    pipe._tagger = pipe._captioner = pipe._bge = pipe._siglip = None

    # 1. Headroom check must NOT double-count already-on-local-disk bytes:
    #    60GB already on local disk + 60GB pending = 120GB total (<=150GB), 100GB free - 60GB pending = 40GB (>=25GB) -> stays local!
    monkeypatch.setattr(
        "media_vault_pipeline.pipeline.shutil.disk_usage",
        lambda _p: SimpleNamespace(total=200 * 1024**3, used=100 * 1024**3, free=100 * 1024**3),
    )
    local_dir = cfg.work_dir / "downloads" / "resume-pack"
    staging_dl_dir = staging_dir / "downloads" / "resume-pack"
    chosen = pipe._resolve_download_dir(
        spec=CollectionJobSpec(collection="Resume Pack", links=["https://example.com/p1", "https://example.com/p2"]),
        estimated_bytes=120 * (1024**3),
        additional_local_bytes=60 * (1024**3),
        local_dir=local_dir,
        staging_dl_dir=staging_dl_dir,
        threshold_bytes=150 * (1024**3),
    )
    assert chosen == local_dir

    # 2. Mid-collection transition from local -> staging relocates earlier parts so multi-part archives stay together!
    disk_calls = {"n": 0}

    def dynamic_disk_usage(_p):
        disk_calls["n"] += 1
        # Initial check + Part 1 check: plenty of space (100GB free).
        # Part 2 check: drops to 10GB free (<25GB headroom) -> must switch to Drive staging AND relocate Part 1!
        if disk_calls["n"] <= 2:
            return SimpleNamespace(total=200 * 1024**3, used=100 * 1024**3, free=100 * 1024**3)
        return SimpleNamespace(total=200 * 1024**3, used=190 * 1024**3, free=10 * 1024**3)

    monkeypatch.setattr("media_vault_pipeline.pipeline.shutil.disk_usage", dynamic_disk_usage)

    class _UnknownSizePartDL:
        def estimate_size(self, _url):
            return None

        def download(self, url, dest_dir: Path):
            fname = "splitpack.7z.001" if url.endswith("1") else "splitpack.7z.002"
            out = dest_dir / fname
            out.write_bytes(b"partdata")
            return [
                DownloadedFile(
                    local_path=out,
                    original_filename=fname,
                    source_url=url,
                    host="mega",
                    size_bytes=8,
                    sha256="abc",
                )
            ]

    monkeypatch.setattr("media_vault_pipeline.pipeline.get_downloader", lambda url, **kw: _UnknownSizePartDL())

    seen_groups = []
    from media_vault_pipeline.archives.planner import group_archive_files as real_group

    def capture_group(paths, staging_threshold_gb=150.0):
        groups = real_group(paths, staging_threshold_gb=staging_threshold_gb)
        seen_groups.extend(groups)
        return groups

    monkeypatch.setattr("media_vault_pipeline.pipeline.group_archive_files", capture_group)
    monkeypatch.setattr("media_vault_pipeline.pipeline.iter_extract_group", lambda *a, **kw: iter([]))

    spec = CollectionJobSpec(collection="Split Pack", links=["https://mega.nz/file/part1", "https://mega.nz/file/part2"])
    res = pipe.process_collection(spec, common_passwords=[])
    assert res["failed"] == 0
    # Both parts MUST end up in ONE unified ArchiveGroup inside Drive staging (never split across directories)!
    assert len(seen_groups) == 1
    assert seen_groups[0].is_multipart is True
    assert [p.name for p in seen_groups[0].parts] == ["splitpack.7z.001", "splitpack.7z.002"]
    assert all(p.parent == staging_dir / "downloads" / "split-pack" for p in seen_groups[0].parts)
    # DB checkpoint for Part 1 must also be updated to the relocated Drive staging path!
    from media_vault_pipeline.db import make_job_key

    j1 = pipe.db.get_job(make_job_key("Split Pack", "download", "https://mega.nz/file/part1"))
    assert j1["checkpoint"]["local_paths"] == [str(staging_dir / "downloads" / "split-pack" / "splitpack.7z.001")]


def test_run_aria2c_streams_live_download_speed(monkeypatch, tmp_path: Path, caplog):
    import io
    from media_vault_pipeline.downloaders.base import run_aria2c

    dest = tmp_path / "dl"
    dest.mkdir()

    class _FakePopen:
        def __init__(self, cmd, **kwargs):
            (dest / "pack.zip").write_bytes(b"0" * 4096)
            self.stdout = io.StringIO("[#1a2b3c 120MiB/1.0GiB(12%) CN:8 DL:85.4MiB ETA:10s]\r\nDownload complete.\n")

        def wait(self):
            return 0

    monkeypatch.setattr("media_vault_pipeline.downloaders.base.shutil.which", lambda _n: "/usr/bin/aria2c")
    monkeypatch.setattr("media_vault_pipeline.downloaders.base.subprocess.Popen", _FakePopen)

    with caplog.at_level("INFO"):
        out = run_aria2c("https://pixeldrain.com/api/file/abc?download", dest, filename="pack.zip")

    assert out == dest / "pack.zip"
    msgs = [rec.message for rec in caplog.records]
    assert any("DL:85.4MiB" in m for m in msgs)
    assert any("Finished pack.zip" in m and "MB/s" in m for m in msgs)
