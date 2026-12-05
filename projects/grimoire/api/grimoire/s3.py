"""Path-style S3 client for the private Garage bucket.

The Garage claim Secret gives the worker ``AWS_ENDPOINT_URL``,
``AWS_ACCESS_KEY_ID``, ``AWS_SECRET_ACCESS_KEY`` and ``AWS_REGION``. boto3 reads
the two key variables itself. boto3 is imported lazily so that importing this
module never loads it.
"""

import os
from functools import lru_cache
from urllib.parse import urlunsplit


def s3_uri(bucket: str, key: str) -> str:
    """The S3 URI of ``key`` in ``bucket``, the form that ``image_ref`` stores."""
    return urlunsplit(("s3", bucket, "/" + key, "", ""))


@lru_cache(maxsize=4)
def shared_client(endpoint: str):
    """Return one process-wide client for each endpoint.

    boto3 clients are thread-safe but costly to build. Credentials come from
    the pod environment, fixed for the process lifetime.
    """
    import boto3
    from botocore.config import Config

    return boto3.client(
        "s3",
        endpoint_url=endpoint,
        region_name=os.environ.get("AWS_REGION", "garage"),
        config=Config(s3={"addressing_style": "path"}),
    )
