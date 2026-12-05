from __future__ import annotations

import os
from collections.abc import Iterator
from functools import cache
from hashlib import sha256
from io import BytesIO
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
            config=Config(s3={"addressing_style": "path"}),
        )
    except (BotoCoreError, ValueError) as exc:
        raise StorageUnavailable(f"{prefix}AWS_* settings are not valid") from exc


def storage():
    """Read client for the corpus bucket named by ``BUCKET``."""
    return _client("")


def derivative_storage():
    """Read and write client for the bucket named by ``DERIVATIVES_BUCKET``."""
    return _client("DERIVATIVES_")


def _get(client, bucket, key):
    from botocore.exceptions import BotoCoreError, ClientError

    try:
        return client.get_object(Bucket=bucket, Key=key)["Body"]
    except ClientError as exc:
        if exc.response["Error"]["Code"] in {"NoSuchKey", "NotFound", "404"}:
            return None
        raise StorageUnavailable(f"get {bucket} failed") from exc
    except BotoCoreError as exc:
        raise StorageUnavailable(f"get {bucket} failed") from exc


def derivative(key: str, preset: str) -> Iterator[bytes] | None:
    """Stream the WebP derivative of the corpus object ``key``.

    ``key`` is the key part of ``image_ref``. The bucket always comes from the
    environment, never from the row. The first request makes the derivative and
    stores it; later requests stream the stored object. Returns None when the
    corpus object is missing or is not an image Pillow can read.
    """
    from botocore.exceptions import BotoCoreError, ClientError
    from PIL import Image

    bucket = _setting("DERIVATIVES_BUCKET")
    client = derivative_storage()
    digest = sha256(key.encode()).hexdigest()
    target = f"derivatives/{preset}/{digest}.webp"
    cached = _get(client, bucket, target)
    if cached is not None:
        return iter_body(cached)
    source = _get(storage(), _setting("BUCKET"), key)
    if source is None:
        return None
    try:
        with Image.open(BytesIO(source.read())) as image:
            if preset == "display":
                image.thumbnail((1920, 1080), Image.Resampling.LANCZOS)
            output = BytesIO()
            image.save(output, "WEBP", quality=82 if preset == "display" else 90)
    except (OSError, ValueError, Image.DecompressionBombError):
        return None
    finally:
        source.close()
    data = output.getvalue()
    try:
        client.put_object(
            Bucket=bucket, Key=target, Body=data, ContentType="image/webp"
        )
    except (BotoCoreError, ClientError) as exc:
        raise StorageUnavailable(f"put {bucket} failed") from exc
    return iter((data,))
