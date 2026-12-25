from __future__ import annotations

import mimetypes
from pathlib import Path


def make_r2_key(media_id: str, relative_name: str) -> str:
    clean = relative_name.lstrip("/")
    return f"media/{media_id}/{clean}"


class R2Uploader:
    """Uploads private thumbnail, hover clip, sprite sheet, WebVTT, and scene keyframe assets to Cloudflare R2."""

    def __init__(self, endpoint_url: str, bucket: str, access_key_id: str, secret_access_key: str):
        import boto3
        from botocore.config import Config

        self.bucket = bucket
        cfg_kwargs = {
            "signature_version": "s3v4",
            "retries": {"max_attempts": 4, "mode": "standard"},
            "s3": {"addressing_style": "path"},
        }
        # boto3 >= 1.36 enables default CRC32 checksum headers that Cloudflare R2 rejects with 501/400.
        try:
            botocore_cfg = Config(
                **cfg_kwargs,
                request_checksum_calculation="when_required",
                response_checksum_validation="when_required",
            )
        except TypeError:
            botocore_cfg = Config(**cfg_kwargs)
        self.client = boto3.client(
            "s3",
            endpoint_url=endpoint_url.rstrip("/"),
            aws_access_key_id=access_key_id,
            aws_secret_access_key=secret_access_key,
            region_name="auto",
            config=botocore_cfg,
        )

    def upload_file(self, local_path: Path, key: str, content_type: str | None = None) -> str:
        ct = content_type
        if not ct:
            ext = local_path.suffix.lower()
            if ext == ".webp":
                ct = "image/webp"
            elif ext == ".vtt":
                ct = "text/vtt; charset=utf-8"
            elif ext == ".mp4":
                ct = "video/mp4"
            else:
                ct, _ = mimetypes.guess_type(local_path.name)
                ct = ct or "application/octet-stream"

        self.client.upload_file(
            str(local_path),
            self.bucket,
            key.lstrip("/"),
            ExtraArgs={
                "ContentType": ct,
                "CacheControl": "private, max-age=31536000, immutable",
            },
        )
        return key.lstrip("/")
