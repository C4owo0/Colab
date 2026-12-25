from __future__ import annotations

import gc
import logging
import re
from pathlib import Path

logger = logging.getLogger(__name__)

SCENE_CAPTION_PROMPT = (
    "Describe this frame in 1 to 2 clear, factual English sentences focusing on the subject, "
    "appearance, pose, action, clothing, setting, and lighting. Avoid speculation or filler phrases."
)


def aggregate_scene_captions(scene_captions: list[str], max_chars: int = 1200) -> str:
    """
    Aggregates per-scene English captions into a concise, deduplicated video-level description
    without needing an extra LLM pass.
    """
    cleaned: list[str] = []
    seen_norm: set[str] = set()
    for cap in scene_captions:
        c = re.sub(r"\s+", " ", (cap or "").strip())
        if not c:
            continue
        norm = re.sub(r"[^a-z0-9 ]+", "", c.lower())
        if norm in seen_norm:
            continue
        seen_norm.add(norm)
        if not c.endswith((".", "!", "?")):
            c += "."
        cleaned.append(c)

    if not cleaned:
        return ""
    if len(cleaned) == 1:
        return cleaned[0][:max_chars]

    # Join representative scenes (beginning, middle, end + distinct scenes within budget)
    parts: list[str] = []
    total = 0
    for idx, sentence in enumerate(cleaned, start=1):
        prefix = f"Scene {idx}: " if len(cleaned) <= 6 else ""
        piece = prefix + sentence
        if total + len(piece) + 1 > max_chars and parts:
            break
        parts.append(piece)
        total += len(piece) + 1
    return " ".join(parts)


class SceneCaptioner:
    """
    Pluggable local VLM captioner for Colab GPU:
      - backend='qwen2.5-vl'    : unsloth/Qwen2.5-VL-7B-Instruct-bnb-4bit (~5.8GB pre-quantized 4-bit, fast load)
      - backend='qwen2.5-vl-3b' : unsloth/Qwen2.5-VL-3B-Instruct-bnb-4bit (~2.5GB pre-quantized 4-bit, fastest)
      - backend='joycaption'    : JoyCaption (4-bit quantized NF4 for T4 16GB)
    """

    def __init__(
        self,
        backend: str = "qwen2.5-vl",
        qwen_model_id: str = "unsloth/Qwen2.5-VL-7B-Instruct-bnb-4bit",
        qwen3b_model_id: str = "unsloth/Qwen2.5-VL-3B-Instruct-bnb-4bit",
        joycaption_model_id: str = "fancyfeast/llama-joycaption-alpha-two-hf-llava",
    ):
        self.backend = backend.lower().strip()
        self.qwen_model_id = qwen_model_id
        self.qwen3b_model_id = qwen3b_model_id
        self.joycaption_model_id = joycaption_model_id
        self._model = None
        self._processor = None

    def load(self) -> None:
        if self._model is not None:
            return
        import torch

        if self.backend == "joycaption":
            from transformers import AutoProcessor, BitsAndBytesConfig, LlavaForConditionalGeneration

            bnb = BitsAndBytesConfig(
                load_in_4bit=True,
                bnb_4bit_quant_type="nf4",
                bnb_4bit_compute_dtype=torch.float16,
                bnb_4bit_use_double_quant=True,
            )
            self._processor = AutoProcessor.from_pretrained(self.joycaption_model_id)
            self._model = LlavaForConditionalGeneration.from_pretrained(
                self.joycaption_model_id,
                quantization_config=bnb,
                device_map="auto",
            )
            self._model.eval()
            return

        # Pre-quantized 4-bit Qwen2.5-VL loads directly without downloading 16GB fp16 or re-quantizing on the fly.
        from transformers import AutoProcessor, BitsAndBytesConfig, Qwen2_5_VLForConditionalGeneration

        is_3b = self.backend in ("qwen2.5-vl-3b", "qwen3b", "3b")
        primary_id = self.qwen3b_model_id if is_3b else self.qwen_model_id
        fallback_id = "Qwen/Qwen2.5-VL-3B-Instruct" if is_3b else "Qwen/Qwen2.5-VL-7B-Instruct"

        try:
            logger.info("[ai] Loading captioner %s...", primary_id)
            self._processor = AutoProcessor.from_pretrained(primary_id)
            self._model = Qwen2_5_VLForConditionalGeneration.from_pretrained(
                primary_id,
                torch_dtype="auto",
                device_map="auto",
            )
            self._model.eval()
        except Exception as exc:
            if primary_id == fallback_id:
                raise
            logger.warning("Primary captioner %s load failed (%s); falling back to 4-bit NF4 %s", primary_id, exc, fallback_id)
            bnb = BitsAndBytesConfig(
                load_in_4bit=True,
                bnb_4bit_quant_type="nf4",
                bnb_4bit_compute_dtype=torch.float16,
                bnb_4bit_use_double_quant=True,
            )
            self._processor = AutoProcessor.from_pretrained(fallback_id)
            self._model = Qwen2_5_VLForConditionalGeneration.from_pretrained(
                fallback_id,
                quantization_config=bnb,
                device_map="auto",
            )
            self._model.eval()

    def unload(self) -> None:
        self._model = None
        self._processor = None
        gc.collect()
        try:
            import torch

            if torch.cuda.is_available():
                torch.cuda.empty_cache()
        except Exception:
            pass

    @staticmethod
    def _prepare_image(image_path: Path, max_side: int = 1024):
        """Applies EXIF orientation and bounds 4K inputs to max_side px to prevent T4 16GB OOM."""
        from PIL import Image, ImageOps

        with Image.open(image_path) as img:
            rgb = ImageOps.exif_transpose(img).convert("RGB")
            if max(rgb.size) > max_side:
                rgb.thumbnail((max_side, max_side), Image.Resampling.LANCZOS)
            return rgb

    def caption_image(self, image_path: Path, prompt: str = SCENE_CAPTION_PROMPT) -> str:
        self.load()
        import torch

        rgb = self._prepare_image(image_path, max_side=1024)

        if self.backend == "joycaption":
            convo = [
                {"role": "system", "content": "You are a concise, objective image captioner."},
                {"role": "user", "content": prompt},
            ]
            convo_str = self._processor.apply_chat_template(convo, tokenize=False, add_generation_prompt=True)
            if "<image>" not in convo_str and "<|image|>" not in convo_str:
                image_tok = getattr(self._processor, "image_token", "<image>")
                convo_str = f"{image_tok}\n{convo_str}"
            inputs = self._processor(text=[convo_str], images=[rgb], return_tensors="pt")
            model_dtype = getattr(self._model, "dtype", torch.float16)
            inputs = {
                k: (v.to(self._model.device, dtype=model_dtype) if torch.is_floating_point(v) else v.to(self._model.device))
                for k, v in inputs.items()
            }
            with torch.inference_mode():
                out_ids = self._model.generate(
                    **inputs,
                    max_new_tokens=96,
                    do_sample=False,
                )
            trimmed = out_ids[0][inputs["input_ids"].shape[1] :]
            return self._processor.tokenizer.decode(trimmed, skip_special_tokens=True).strip()

        # Qwen2.5-VL path
        messages = [
            {
                "role": "user",
                "content": [
                    {"type": "image", "image": rgb},
                    {"type": "text", "text": prompt},
                ],
            }
        ]
        text_prompt = self._processor.apply_chat_template(messages, tokenize=False, add_generation_prompt=True)
        inputs = self._processor(text=[text_prompt], images=[rgb], padding=True, return_tensors="pt").to(self._model.device)
        with torch.inference_mode():
            out_ids = self._model.generate(**inputs, max_new_tokens=96, do_sample=False)
        trimmed = [out_ids[i][len(inputs.input_ids[i]) :] for i in range(len(out_ids))]
        decoded = self._processor.batch_decode(trimmed, skip_special_tokens=True)
        return (decoded[0] if decoded else "").strip()
