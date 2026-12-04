from __future__ import annotations

import os
from collections.abc import Iterator
from functools import cache
from hashlib import sha256
from io import BytesIO
from urllib.parse import urlsplit

import boto3
from botocore.exceptions import ClientError
from PIL import Image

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


@cache
def storage():
    return boto3.client("s3", region_name=os.environ["AWS_REGION"])


@cache
def derivative_storage():
    return boto3.client(
        "s3",
        region_name=os.environ["AWS_REGION"],
        aws_access_key_id=os.environ["DERIVATIVES_AWS_ACCESS_KEY_ID"],
        aws_secret_access_key=os.environ["DERIVATIVES_AWS_SECRET_ACCESS_KEY"],
    )


def _get(client, bucket, key):
    try:
        return client.get_object(Bucket=bucket, Key=key)["Body"]
    except ClientError as exc:
        if exc.response["Error"]["Code"] in {"NoSuchKey", "NotFound", "404"}:
            return None
        raise


def derivative(key, preset):
    client = derivative_storage()
    bucket = os.environ["DERIVATIVES_BUCKET"]
    digest = sha256(key.encode()).hexdigest()
    target = f"derivatives/{preset}/{digest}.webp"
    cached = _get(client, bucket, target)
    if cached is not None:
        return iter_body(cached)
    source = _get(storage(), os.environ["BUCKET"], key)
    if source is None:
        return None
    try:
        with Image.open(BytesIO(source.read())) as image:
            if preset == "display":
                image.thumbnail((1920, 1080), Image.Resampling.LANCZOS)
            output = BytesIO()
            image.save(output, "WEBP", quality=82 if preset == "display" else 90)
    finally:
        source.close()
    data = output.getvalue()
    client.put_object(Bucket=bucket, Key=target, Body=data, ContentType="image/webp")
    return iter((data,))
