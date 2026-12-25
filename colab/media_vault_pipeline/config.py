from __future__ import annotations

import os
import re
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

import yaml


@dataclass
class CollectionJobSpec:
    collection: str
    links: list[str]
    password: str | None = None
    f95_thread: str = ""
    notes: str = ""

    @property
    def slug(self) -> str:
        s = re.sub(r"[^a-zA-Z0-9]+", "-", self.collection.strip().lower()).strip("-")
        return s or "collection"


@dataclass
class BatchInputSpec:
    jobs: list[CollectionJobSpec] = field(default_factory=list)
    common_passwords: list[str] = field(default_factory=list)

    @classmethod
    def from_yaml(cls, raw_yaml: str) -> "BatchInputSpec":
        data = yaml.safe_load(raw_yaml)
        if data is None:
            return cls()
        if isinstance(data, list):
            common_pw: list[str] = []
            raw_items = data
        elif isinstance(data, dict):
            common_pw = [str(p) for p in (data.get("common_passwords") or []) if p is not None and str(p) != ""]
            raw_items = data.get("collections") or data.get("jobs") or data.get("items") or []
        else:
            return cls()
        jobs: list[CollectionJobSpec] = []
        for item in raw_items:
            if not isinstance(item, dict):
                continue
            col = str(item.get("collection", "")).strip()
            links = [str(u).strip() for u in (item.get("links") or []) if str(u).strip()]
            if not col or not links:
                continue
            pw = item.get("password")
            jobs.append(
                CollectionJobSpec(
                    collection=col,
                    links=links,
                    password=str(pw) if pw not in (None, "") else None,
                    f95_thread=str(item.get("f95_thread", "") or ""),
                    notes=str(item.get("notes", "") or ""),
                )
            )
        return cls(jobs=jobs, common_passwords=common_pw)


@dataclass
class PipelineConfig:
    database_url: str = ""
    pixeldrain_api_key: str = ""

    # Google Drive OAuth2 (shared Desktop client with Go backend, drive.file scope)
    google_token_json: str = ""
    google_token_file: str = ""

    # Cloudflare R2 (private bucket)
    r2_account_id: str = ""
    r2_bucket: str = ""
    r2_access_key_id: str = ""
    r2_secret_access_key: str = ""
    r2_endpoint: str = ""

    # Disk / staging thresholds (Colab has ~230GB disk; <=150GB stays local)
    work_dir: Path = field(default_factory=lambda: Path("/content/mediavault_work"))
    staging_threshold_gb: float = 150.0
    drive_staging_dir: Path = field(default_factory=lambda: Path("/content/drive/MyDrive/_staging"))

    # Stage toggles
    upload_original_archives: bool = True
    generate_previews: bool = True
    run_ai_analysis: bool = True

    # AI analysis parameters (matches plan.md)
    low_vram: str = "auto"  # "auto" (enables low-VRAM when CUDA total memory <= 20 GiB), "true", or "false"
    min_scene_sec: float = 3.0
    frames_per_scene: int = 3
    wd_model_repo: str = "SmilingWolf/wd-eva02-large-tagger-v3"
    wd_auto_threshold: float = 0.45
    wd_pending_threshold: float = 0.25
    wd_character_threshold: float = 0.65
    caption_backend: str = "qwen2.5-vl-3b"  # "qwen2.5-vl-3b" (fastest native fp16/bf16), "qwen2.5-vl" (7B), or "joycaption"
    qwen_model_id: str = "Qwen/Qwen2.5-VL-7B-Instruct"
    joycaption_model_id: str = "fancyfeast/llama-joycaption-alpha-two-hf-llava"
    bge_model_id: str = "BAAI/bge-m3"
    siglip_model_id: str = "google/siglip-so400m-patch14-384"

    # Small non-media text files stored in DB
    max_text_file_bytes: int = 256 * 1024

    @classmethod
    def from_env(cls, overrides: dict[str, Any] | None = None) -> "PipelineConfig":
        acct = os.getenv("R2_ACCOUNT_ID", "").strip()
        endpoint = os.getenv("R2_ENDPOINT", "").strip()
        if not endpoint and acct:
            endpoint = f"https://{acct}.r2.cloudflarestorage.com"

        cfg = cls(
            database_url=os.getenv("DATABASE_URL", "").strip(),
            pixeldrain_api_key=os.getenv("PIXELDRAIN_API_KEY", "").strip(),
            google_token_json=os.getenv("GOOGLE_TOKEN_JSON", "").strip(),
            google_token_file=os.getenv("GOOGLE_TOKEN_FILE", "").strip(),
            r2_account_id=acct,
            r2_bucket=os.getenv("R2_BUCKET", "").strip(),
            r2_access_key_id=os.getenv("R2_ACCESS_KEY_ID", "").strip(),
            r2_secret_access_key=os.getenv("R2_SECRET_ACCESS_KEY", "").strip(),
            r2_endpoint=endpoint,
            work_dir=Path(os.getenv("COLAB_WORK_DIR", "/content/mediavault_work")),
            staging_threshold_gb=float(os.getenv("COLAB_STAGING_THRESHOLD_GB", "150")),
            low_vram=os.getenv("COLAB_LOW_VRAM", "auto").strip().lower(),
            caption_backend=os.getenv("COLAB_CAPTION_MODEL", "qwen2.5-vl-3b").strip().lower(),
            wd_auto_threshold=float(os.getenv("COLAB_WD_AUTO_THRESHOLD", "0.45")),
            wd_pending_threshold=float(os.getenv("COLAB_WD_PENDING_THRESHOLD", "0.25")),
            min_scene_sec=float(os.getenv("COLAB_MIN_SCENE_SEC", "3.0")),
        )
        if overrides:
            for k, v in overrides.items():
                if hasattr(cfg, k):
                    setattr(cfg, k, v)
        return cfg

    @property
    def r2_enabled(self) -> bool:
        return bool(self.r2_endpoint and self.r2_bucket and self.r2_access_key_id and self.r2_secret_access_key)

    def is_low_vram(self) -> bool:
        """Resolves `low_vram` ('auto'|'true'|'false'|bool); 'auto' enables when CUDA total memory <= 20 GiB."""
        return resolve_low_vram_mode(self.low_vram)


def resolve_low_vram_mode(mode: str | bool) -> bool:
    """Returns True when low-VRAM mode should be active (explicit true or auto with <= 20 GiB CUDA VRAM)."""
    if isinstance(mode, bool):
        return mode
    norm = str(mode or "auto").strip().lower()
    if norm in ("true", "1", "yes", "on"):
        return True
    if norm in ("false", "0", "no", "off"):
        return False
    # Default / 'auto': check CUDA total VRAM <= 20 GiB
    try:
        import torch

        if torch.cuda.is_available():
            props = torch.cuda.get_device_properties(0)
            total_bytes = int(getattr(props, "total_memory", 0) or 0)
            return 0 < total_bytes <= 20 * (1024**3)
    except Exception:
        pass
    return False
