from __future__ import annotations

import logging
import os
from collections.abc import Iterator
from functools import cache
from hashlib import sha256
from io import BytesIO
from urllib.parse import urlsplit

logger = logging.getLogger(__name__)

# The largest original the route reads into memory. The largest object of the
# copied corpus is far below this.
MAX_SOURCE_BYTES = 32 * 1024 * 1024
# The largest original the route decodes: 40 megapixels is about 160 MiB as RGBA.
MAX_SOURCE_PIXELS = 40_000_000
SOURCE_FORMATS = ("PNG", "JPEG", "WEBP", "GIF")
# WebP stores at most 16383 pixels on a side.
WEBP_MAX_SIDE = 16383
DISPLAY_BOX = (1920, 1080)
CONNECT_TIMEOUT_SECONDS = 3
READ_TIMEOUT_SECONDS = 5
STORAGE_ATTEMPTS = 2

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


def corpus_key(image_ref: str | None) -> str | None:
    """The corpus object key of ``image_ref``, or None when the route refuses it.

    Only the key part is used: the rows name the hub bucket, and the bucket
    always comes from the environment. A key must be under ``books/`` and have
    no ``..`` segment, query or fragment.
    """
    parsed = parse_s3_uri(image_ref) if image_ref else None
    if parsed is None:
        return None
    key = parsed[1]
    if not key.startswith("books/") or "?" in key or "#" in key:
        return None
    if ".." in key.split("/"):
        return None
    return key


class StorageUnavailable(RuntimeError):
    """Image storage has no settings or did not answer; the route returns 503."""


def _setting(name: str) -> str:
    value = os.environ.get(name)
    if not value:
        raise StorageUnavailable(f"{name} unset")
    return value


@cache
def _client(prefix: str):
    """One path-style client for each Garage claim Secret.

    The Secret gives the endpoint, region and key pair. ``prefix`` is the
    ``envFrom`` prefix of the Secret. boto3 loads on the first image request.
    A failed build is not cached, so the next request reads the environment
    again.
    """
    import boto3
    from botocore.config import Config
    from botocore.exceptions import BotoCoreError

    try:
        return boto3.client(
            "s3",
            endpoint_url=_setting(prefix + "AWS_ENDPOINT_URL"),
            region_name=_setting(prefix + "AWS_REGION"),
            aws_access_key_id=_setting(prefix + "AWS_ACCESS_KEY_ID"),
            aws_secret_access_key=_setting(prefix + "AWS_SECRET_ACCESS_KEY"),
            config=Config(
                s3={"addressing_style": "path"},
                connect_timeout=CONNECT_TIMEOUT_SECONDS,
                read_timeout=READ_TIMEOUT_SECONDS,
                retries={"total_max_attempts": STORAGE_ATTEMPTS, "mode": "standard"},
            ),
        )
    except (BotoCoreError, ValueError) as exc:
        raise StorageUnavailable(f"{prefix}AWS_* settings are not valid") from exc


def storage():
    """Read client for the corpus bucket named by ``BUCKET``."""
    return _client("")


def derivative_storage():
    """Read and write client for the bucket named by ``DERIVATIVES_BUCKET``."""
    return _client("DERIVATIVES_")


class _TooLarge(Exception):
    pass


def _read(client, bucket: str, key: str) -> bytes | None:
    """The whole object, or None when it does not exist.

    Raises ``_TooLarge`` above ``MAX_SOURCE_BYTES`` without reading the body,
    and ``StorageUnavailable`` for any other storage failure, including one in
    the middle of the body.
    """
    from botocore.exceptions import BotoCoreError, ClientError
    from urllib3.exceptions import HTTPError

    try:
        response = client.get_object(Bucket=bucket, Key=key)
    except ClientError as exc:
        if exc.response["Error"]["Code"] in {"NoSuchKey", "NotFound", "404"}:
            return None
        raise StorageUnavailable(f"get {bucket} failed") from exc
    except BotoCoreError as exc:
        raise StorageUnavailable(f"get {bucket} failed") from exc
    body = response["Body"]
    try:
        if response.get("ContentLength", 0) > MAX_SOURCE_BYTES:
            raise _TooLarge
        data = body.read(MAX_SOURCE_BYTES + 1)
    except (BotoCoreError, HTTPError, OSError) as exc:
        raise StorageUnavailable(f"read {bucket} failed") from exc
    finally:
        body.close()
    if len(data) > MAX_SOURCE_BYTES:
        raise _TooLarge
    return data


def _pillow():
    """Pillow, with its decompression-bomb warning raised as an error.

    The filter is set on each call, because a caller can reset the filters.
    """
    import warnings

    from PIL import Image, ImageOps

    warnings.simplefilter("error", Image.DecompressionBombWarning)
    return Image, ImageOps


def render(data: bytes, preset: str) -> bytes | None:
    """``data`` as WebP, or None when it is not an image the route accepts.

    Refuses a format outside ``SOURCE_FORMATS`` and an image above
    ``MAX_SOURCE_PIXELS`` before it decodes any pixel. ``display`` fits
    ``DISPLAY_BOX``; ``full`` keeps the size up to the WebP side limit.
    """
    Image, ImageOps = _pillow()
    try:
        with Image.open(BytesIO(data), formats=SOURCE_FORMATS) as image:
            if image.width * image.height > MAX_SOURCE_PIXELS:
                return None
            image = ImageOps.exif_transpose(image)
            box = DISPLAY_BOX if preset == "display" else (WEBP_MAX_SIDE,) * 2
            image.thumbnail(box, Image.Resampling.LANCZOS)
            output = BytesIO()
            image.save(output, "WEBP", quality=82 if preset == "display" else 90)
    except Exception:
        # Pillow raises many types on a corrupt file: OSError, SyntaxError,
        # struct.error, EOFError and its decompression-bomb error and warning.
        return None
    return output.getvalue()


def derivative(key: str, preset: str) -> bytes | None:
    """The WebP derivative of the corpus object ``key``.

    The first request makes the derivative and stores it; later requests read
    the stored object. Returns None when the corpus object is missing, is over
    a cap or is not an image Pillow can read: nothing is stored then. A failed
    store still returns the rendered bytes, and the next request renders again.
    """
    from botocore.exceptions import BotoCoreError, ClientError

    bucket = _setting("DERIVATIVES_BUCKET")
    client = derivative_storage()
    digest = sha256(key.encode()).hexdigest()
    target = f"derivatives/{preset}/{digest}.webp"
    try:
        cached = _read(client, bucket, target)
        if cached is not None:
            return cached
        source = _read(storage(), _setting("BUCKET"), key)
    except _TooLarge:
        return None
    data = render(source, preset) if source is not None else None
    if data is None:
        return None
    try:
        client.put_object(
            Bucket=bucket, Key=target, Body=data, ContentType="image/webp"
        )
    except (BotoCoreError, ClientError):
        logger.warning("image derivative was not stored", exc_info=True)
    return data
