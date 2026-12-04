from __future__ import annotations

from collections.abc import Iterator
from urllib.parse import urlsplit

IMAGE_CONTENT_TYPES = {
    "png": "image/png",
    "jpg": "image/jpeg",
    "jpeg": "image/jpeg",
    "webp": "image/webp",
    "gif": "image/gif",
}


def parse_s3_uri(uri: str) -> tuple[str, str] | None:
    try:
        parts = urlsplit(uri, allow_fragments=False)
    except ValueError:
        return None
    if parts.scheme != "s3" or not parts.netloc:
        return None
    key = parts.path.removeprefix("/")
    if not key:
        return None
    if parts.query:
        key += "?" + parts.query
    return parts.netloc, key


def content_type(key: str) -> str:
    suffix = key.rsplit(".", 1)[-1].lower() if "." in key else ""
    return IMAGE_CONTENT_TYPES.get(suffix, "application/octet-stream")


def iter_body(body, chunk_size: int = 64 * 1024) -> Iterator[bytes]:
    try:
        yield from body.iter_chunks(chunk_size=chunk_size)
    finally:
        body.close()
