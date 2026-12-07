"""The private bucket client and the S3 URI form."""

from __future__ import annotations

import pytest

from grimoire import images, ingest, s3


@pytest.mark.parametrize(
    ("bucket", "key"),
    [
        ("grimoire", "books/sample-book/raw/img/a.png"),
        ("other-bucket", 'img, with "quotes".png'),
        ("grimoire", "books/sample-book/raw/img/"),
    ],
)
def test_s3_uri_is_the_form_that_parse_s3_uri_reads(bucket, key):
    uri = s3.s3_uri(bucket, key)
    assert uri == "s3" + "://" + bucket + "/" + key
    assert images.parse_s3_uri(uri) == (bucket, key)


def test_build_s3_client_stops_without_an_endpoint(monkeypatch):
    monkeypatch.delenv("AWS_ENDPOINT_URL", raising=False)
    with pytest.raises(RuntimeError, match="AWS_ENDPOINT_URL unset"):
        ingest.build_s3_client()


def test_build_s3_client_uses_the_private_bucket_environment(monkeypatch):
    monkeypatch.setenv("AWS_ENDPOINT_URL", "http://objects.example.test:3900")
    monkeypatch.setenv("AWS_REGION", "garage")
    monkeypatch.setenv("AWS_ACCESS_KEY_ID", "from-the-environment")
    monkeypatch.setenv("AWS_SECRET_ACCESS_KEY", "from-the-environment")
    s3.shared_client.cache_clear()
    try:
        client = ingest.build_s3_client()
        assert client is ingest.build_s3_client()
        assert client.meta.endpoint_url == "http://objects.example.test:3900"
        assert client.meta.region_name == "garage"
        assert client.meta.config.s3["addressing_style"] == "path"
        assert client._request_signer._credentials.access_key == "from-the-environment"
    finally:
        s3.shared_client.cache_clear()
