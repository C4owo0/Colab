from __future__ import annotations

from .base import BaseDownloader, DownloadedFile, compute_sha256, detect_host, run_aria2c, verify_download
from .gofile import GofileDownloader
from .mega import MegaDownloader
from .other_hosts import BuzzheavierDownloader, CatboxDownloader, DirectDownloader, WorkuploadDownloader
from .pixeldrain import PixeldrainDownloader


def get_downloader(url: str, pixeldrain_api_key: str = "", password: str | None = None) -> BaseDownloader:
    host = detect_host(url)
    if host == "pixeldrain":
        return PixeldrainDownloader(api_key=pixeldrain_api_key)
    if host == "gofile":
        return GofileDownloader(password=password)
    if host == "mega":
        return MegaDownloader()
    if host == "buzzheavier":
        return BuzzheavierDownloader()
    if host == "workupload":
        return WorkuploadDownloader()
    if host == "catbox":
        return CatboxDownloader()
    return DirectDownloader()


__all__ = [
    "BaseDownloader",
    "DownloadedFile",
    "PixeldrainDownloader",
    "GofileDownloader",
    "MegaDownloader",
    "BuzzheavierDownloader",
    "WorkuploadDownloader",
    "CatboxDownloader",
    "DirectDownloader",
    "compute_sha256",
    "detect_host",
    "get_downloader",
    "run_aria2c",
    "verify_download",
]
