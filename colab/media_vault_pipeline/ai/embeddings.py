from __future__ import annotations

import gc
import inspect
import logging
import math
from pathlib import Path

logger = logging.getLogger(__name__)


def _empty_cuda_cache() -> None:
    try:
        import torch

        if torch.cuda.is_available():
            torch.cuda.empty_cache()
    except Exception:
        pass


def _resolve_torch_device(device: str | None) -> str:
    norm = (device or "").strip().lower()
    if norm and norm != "auto":
        return norm
    try:
        import torch

        if torch.cuda.is_available():
            return "cuda"
    except Exception:
        pass
    return "cpu"


def l2_normalize(vec: list[float]) -> list[float]:
    norm = math.sqrt(sum(float(x) * float(x) for x in vec))
    if norm == 0.0:
        return [float(x) for x in vec]
    inv = 1.0 / norm
    return [float(x) * inv for x in vec]


def pool_embeddings(vectors: list[list[float]]) -> list[float] | None:
    """Computes L2-normalized mean pooling across scene embeddings for media-level retrieval."""
    valid = [v for v in vectors if v]
    if not valid:
        return None
    dim = len(valid[0])
    acc = [0.0] * dim
    for v in valid:
        for i in range(min(dim, len(v))):
            acc[i] += float(v[i])
    mean = [x / len(valid) for x in acc]
    return l2_normalize(mean)


class BgeM3Embedder:
    """Multilingual EN/VI text embedder (`BAAI/bge-m3`, 1024-d halfvec) for captions & descriptions."""

    def __init__(self, model_id: str = "BAAI/bge-m3", device: str | None = None):
        self.model_id = model_id
        self.device = device
        self._flag_model = None
        self._hf_model = None
        self._hf_tokenizer = None

    def load(self) -> None:
        if self._flag_model is not None or self._hf_model is not None:
            return
        target_device = _resolve_torch_device(self.device)
        use_cuda = target_device.startswith("cuda")
        try:
            from FlagEmbedding import BGEM3FlagModel

            try:
                sig_params = inspect.signature(BGEM3FlagModel.__init__).parameters
            except (TypeError, ValueError):
                sig_params = {}

            if "devices" in sig_params:
                self._flag_model = BGEM3FlagModel(self.model_id, use_fp16=use_cuda, devices=[target_device])
                return
            if "device" in sig_params:
                self._flag_model = BGEM3FlagModel(self.model_id, use_fp16=use_cuda, device=target_device)
                return
            if use_cuda:
                self._flag_model = BGEM3FlagModel(self.model_id, use_fp16=True)
                return
            logger.info(
                "BGEM3FlagModel does not expose device/devices parameter; using HuggingFace AutoModel on %s",
                target_device,
            )
        except ImportError:
            pass

        import torch
        from transformers import AutoModel, AutoTokenizer

        dtype = torch.float16 if use_cuda else torch.float32
        self._hf_tokenizer = AutoTokenizer.from_pretrained(self.model_id)
        self._hf_model = AutoModel.from_pretrained(self.model_id, torch_dtype=dtype).eval()
        self._hf_model = self._hf_model.to(target_device)

    def unload(self) -> None:
        self._flag_model = None
        self._hf_model = None
        self._hf_tokenizer = None
        gc.collect()
        _empty_cuda_cache()

    def embed_texts(self, texts: list[str], batch_size: int = 32) -> list[list[float]]:
        if not texts:
            return []
        self.load()
        step = max(1, int(batch_size))
        results: list[list[float]] = []

        if self._flag_model is not None:
            for start in range(0, len(texts), step):
                chunk = texts[start : start + step]
                out = self._flag_model.encode(chunk, return_dense=True, return_sparse=False, return_colbert_vecs=False)
                vecs = out["dense_vecs"]
                if hasattr(vecs, "ndim") and vecs.ndim == 1:
                    vecs = [vecs]
                results.extend(l2_normalize(v.tolist() if hasattr(v, "tolist") else list(v)) for v in vecs)
            return results

        import torch

        model_device = next(self._hf_model.parameters()).device
        for start in range(0, len(texts), step):
            chunk = texts[start : start + step]
            inputs = self._hf_tokenizer(chunk, padding=True, truncation=True, max_length=512, return_tensors="pt")
            inputs = {k: v.to(model_device) for k, v in inputs.items()}
            with torch.inference_mode():
                hidden = self._hf_model(**inputs).last_hidden_state
                # CLS pooling matches BGE-M3 dense representation
                cls_vecs = hidden[:, 0, :].float().cpu().tolist()
            results.extend(l2_normalize(v) for v in cls_vecs)
        return results


class SiglipEmbedder:
    """Visual embedder (`google/siglip-so400m-patch14-384`, 1152-d halfvec) powering 'Similar' recommendations."""

    def __init__(self, model_id: str = "google/siglip-so400m-patch14-384", device: str | None = None):
        self.model_id = model_id
        self.device = device
        self._model = None
        self._processor = None

    def load(self) -> None:
        if self._model is not None:
            return
        import torch
        from transformers import AutoModel, AutoProcessor

        target_device = _resolve_torch_device(self.device)
        use_cuda = target_device.startswith("cuda")
        dtype = torch.float16 if use_cuda else torch.float32
        self._processor = AutoProcessor.from_pretrained(self.model_id)
        self._model = AutoModel.from_pretrained(self.model_id, torch_dtype=dtype).eval()
        self._model = self._model.to(target_device)

    def unload(self) -> None:
        self._model = None
        self._processor = None
        gc.collect()
        _empty_cuda_cache()

    def embed_images(self, image_paths: list[Path], batch_size: int = 16) -> list[list[float]]:
        if not image_paths:
            return []
        self.load()
        import torch
        from PIL import Image, ImageOps

        step = max(1, int(batch_size))
        device = next(self._model.parameters()).device
        dtype = next(self._model.parameters()).dtype
        results: list[list[float]] = []

        for start in range(0, len(image_paths), step):
            chunk = image_paths[start : start + step]
            imgs = []
            for p in chunk:
                with Image.open(p) as im:
                    imgs.append(ImageOps.exif_transpose(im).convert("RGB"))

            inputs = self._processor(images=imgs, return_tensors="pt")
            # Cast floating pixel_values to model dtype (fp16 on CUDA) to prevent FloatTensor vs HalfTensor crash.
            inputs = {
                k: (v.to(device=device, dtype=dtype) if torch.is_floating_point(v) else v.to(device=device))
                for k, v in inputs.items()
            }
            with torch.inference_mode():
                feats = self._model.get_image_features(**inputs)
                if not isinstance(feats, torch.Tensor):
                    feats = getattr(feats, "pooler_output", feats[0])
                vecs = feats.float().cpu().tolist()
            results.extend(l2_normalize(v) for v in vecs)
        return results
