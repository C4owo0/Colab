from __future__ import annotations

import csv
import gc
import logging
from dataclasses import dataclass
from pathlib import Path
from typing import Any

logger = logging.getLogger(__name__)

# SmilingWolf WD tagger CSV category IDs: 0=general, 4=character, 3=copyright, 9=rating
_WD_CAT_MAP = {
    0: "general",
    3: "copyright",
    4: "character",
}


@dataclass(frozen=True)
class TagSpec:
    name: str
    category: str


def classify_tag_predictions(
    scores: dict[str, tuple[str, float]],
    auto_threshold: float = 0.45,
    pending_threshold: float = 0.25,
    character_threshold: float = 0.65,
) -> list[dict[str, Any]]:
    """
    Applies dual-threshold acceptance:
      - score >= auto_threshold (or character_threshold for character tags) -> 'approved'
      - pending_threshold <= score < auto_threshold -> 'pending' (review queue)
      - score < pending_threshold -> dropped
    """
    results: list[dict[str, Any]] = []
    for name, (category, conf) in scores.items():
        norm = name.strip().lower().replace(" ", "_")
        if not norm:
            continue
        hi = character_threshold if category == "character" else auto_threshold
        lo = min(pending_threshold, hi)
        if conf >= hi:
            status = "approved"
        elif conf >= lo:
            status = "pending"
        else:
            continue
        results.append(
            {
                "name": norm,
                "category": category,
                "source": "wd_tagger",
                "confidence": round(float(conf), 4),
                "status": status,
            }
        )
    results.sort(key=lambda x: x["confidence"], reverse=True)
    return results


def aggregate_scene_tags_to_media(scene_tag_lists: list[list[dict[str, Any]]]) -> list[dict[str, Any]]:
    """Aggregates per-scene tags to video level by taking max confidence & promoting approved status."""
    merged: dict[str, dict[str, Any]] = {}
    for tags in scene_tag_lists:
        for t in tags:
            key = t["name"]
            prev = merged.get(key)
            if prev is None:
                merged[key] = dict(t)
            else:
                if t["confidence"] > prev["confidence"]:
                    prev["confidence"] = t["confidence"]
                if t["status"] == "approved":
                    prev["status"] = "approved"
    out = list(merged.values())
    out.sort(key=lambda x: x["confidence"], reverse=True)
    return out


class WDEva02Tagger:
    """WD EVA02-large v3 ONNX tagger (`SmilingWolf/wd-eva02-large-tagger-v3`) running on Colab GPU."""

    def __init__(
        self,
        model_repo: str = "SmilingWolf/wd-eva02-large-tagger-v3",
        auto_threshold: float = 0.45,
        pending_threshold: float = 0.25,
        character_threshold: float = 0.65,
        low_vram: bool = False,
        device: str | None = None,
    ):
        self.model_repo = model_repo
        self.auto_threshold = auto_threshold
        self.pending_threshold = pending_threshold
        self.character_threshold = character_threshold
        self.low_vram = low_vram
        self.device = device
        self._session = None
        self._using_cuda: bool = False
        self._input_name: str = ""
        self._input_size: int = 448
        self._tags: list[tuple[int, TagSpec]] = []

    def load(self) -> None:
        if self._session is not None:
            return
        import onnxruntime as ort
        from huggingface_hub import hf_hub_download

        model_path = hf_hub_download(repo_id=self.model_repo, filename="model.onnx")
        csv_path = hf_hub_download(repo_id=self.model_repo, filename="selected_tags.csv")

        avail = ort.get_available_providers()
        force_cpu = (self.device or "").strip().lower() == "cpu"
        use_cuda = (not force_cpu) and ("CUDAExecutionProvider" in avail)

        sess_options = None
        if hasattr(ort, "SessionOptions"):
            sess_options = ort.SessionOptions()
            if self.low_vram:
                sess_options.enable_mem_pattern = False

        if use_cuda:
            cuda_opts = {"arena_extend_strategy": "kSameAsRequested"}
            chosen: list[Any] = [("CUDAExecutionProvider", cuda_opts), "CPUExecutionProvider"]
            try:
                kwargs: dict[str, Any] = {"providers": chosen}
                if sess_options is not None:
                    kwargs["sess_options"] = sess_options
                self._session = ort.InferenceSession(model_path, **kwargs)
                self._using_cuda = True
            except Exception as exc:
                logger.warning("WD tagger CUDAExecutionProvider init failed (%s); falling back to CPUExecutionProvider", exc)
                cpu_kwargs: dict[str, Any] = {"providers": ["CPUExecutionProvider"]}
                if sess_options is not None:
                    cpu_kwargs["sess_options"] = sess_options
                self._session = ort.InferenceSession(model_path, **cpu_kwargs)
                self._using_cuda = False
        else:
            kwargs = {"providers": ["CPUExecutionProvider"]}
            if sess_options is not None:
                kwargs["sess_options"] = sess_options
            self._session = ort.InferenceSession(model_path, **kwargs)
            self._using_cuda = False
        inp = self._session.get_inputs()[0]
        self._input_name = inp.name
        if len(inp.shape) >= 3 and isinstance(inp.shape[1], int):
            self._input_size = inp.shape[1]

        self._tags = []
        with open(csv_path, "r", encoding="utf-8", newline="") as f:
            reader = csv.DictReader(f)
            for idx, row in enumerate(reader):
                cat_id = int(row["category"])
                mapped = _WD_CAT_MAP.get(cat_id)
                if mapped:
                    self._tags.append((idx, TagSpec(name=row["name"], category=mapped)))

    def unload(self) -> None:
        self._session = None
        self._using_cuda = False
        gc.collect()
        try:
            import torch

            if torch.cuda.is_available():
                torch.cuda.empty_cache()
        except Exception:
            pass

    def _preprocess(self, image_path: Path):
        import numpy as np
        from PIL import Image, ImageOps

        with Image.open(image_path) as img:
            img = ImageOps.exif_transpose(img).convert("RGBA")
            canvas = Image.new("RGBA", img.size, (255, 255, 255, 255))
            canvas.alpha_composite(img)
            rgb = canvas.convert("RGB")

            max_dim = max(rgb.size)
            padded = Image.new("RGB", (max_dim, max_dim), (255, 255, 255))
            padded.paste(rgb, ((max_dim - rgb.width) // 2, (max_dim - rgb.height) // 2))
            resized = padded.resize((self._input_size, self._input_size), Image.Resampling.BICUBIC)

            arr = np.asarray(resized, dtype=np.float32)
            # WD v3 expects contiguous BGR channel order in 0..255 float32
            arr = np.ascontiguousarray(arr[:, :, ::-1])
            return np.expand_dims(arr, axis=0)

    def tag_frames(self, image_paths: list[Path]) -> list[dict[str, Any]]:
        if not image_paths:
            return []
        self.load()
        assert self._session is not None

        best_scores: dict[str, tuple[str, float]] = {}
        for p in image_paths:
            inp = self._preprocess(p)
            try:
                probs = self._session.run(None, {self._input_name: inp})[0][0]
            except Exception as exc:
                if not self._using_cuda:
                    raise
                logger.warning("WD tagger CUDA inference failed (%s); reloading on CPUExecutionProvider", exc)
                self.unload()
                self.device = "cpu"
                self.load()
                assert self._session is not None
                probs = self._session.run(None, {self._input_name: inp})[0][0]
            for idx, spec in self._tags:
                score = float(probs[idx])
                if score < self.pending_threshold:
                    continue
                prev = best_scores.get(spec.name)
                if prev is None or score > prev[1]:
                    best_scores[spec.name] = (spec.category, score)

        return classify_tag_predictions(
            best_scores,
            auto_threshold=self.auto_threshold,
            pending_threshold=self.pending_threshold,
            character_threshold=self.character_threshold,
        )
