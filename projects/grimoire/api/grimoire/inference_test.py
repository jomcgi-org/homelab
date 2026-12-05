"""The worker inference helpers: embedding client, retry and output schema."""

from __future__ import annotations

import asyncio

import httpx
import pytest

from grimoire import inference


def serve(monkeypatch, handler):
    """Route every httpx.AsyncClient in grimoire.inference to ``handler``."""
    real = httpx.AsyncClient

    def client(**kwargs):
        return real(transport=httpx.MockTransport(handler), **kwargs)

    monkeypatch.setattr(inference.httpx, "AsyncClient", client)


@pytest.fixture(autouse=True)
def clean_environment(monkeypatch):
    for name in ("EMBEDDING_URL", "EMBEDDING_MODEL", "EMBEDDING_API_KEY"):
        monkeypatch.delenv(name, raising=False)


def vectors(request: httpx.Request) -> httpx.Response:
    # Out of order, so the client must sort by index.
    return httpx.Response(
        200,
        json={
            "data": [
                {"index": 1, "embedding": [2.0]},
                {"index": 0, "embedding": [1.0]},
            ]
        },
    )


def test_embed_batch_posts_the_model_and_sorts_by_index(monkeypatch):
    seen = []

    def handler(request):
        seen.append(request)
        return vectors(request)

    serve(monkeypatch, handler)
    monkeypatch.setenv("EMBEDDING_URL", "http://embed.example.test")
    client = inference.EmbeddingClient()
    assert asyncio.run(client.embed_batch(["a", "b"])) == [[1.0], [2.0]]
    assert str(seen[0].url) == "http://embed.example.test/v1/embeddings"
    assert seen[0].read() == b'{"input":["a","b"],"model":"voyage-4-nano"}'
    assert "authorization" not in seen[0].headers


def test_the_environment_sets_the_model_and_the_bearer_header(monkeypatch):
    seen = []

    def handler(request):
        seen.append(request)
        return vectors(request)

    serve(monkeypatch, handler)
    monkeypatch.setenv("EMBEDDING_URL", "http://embed.example.test")
    monkeypatch.setenv("EMBEDDING_MODEL", "other-model")
    monkeypatch.setenv("EMBEDDING_API_KEY", "from-the-environment")
    client = inference.EmbeddingClient()
    assert client.model == "other-model"
    asyncio.run(client.embed_batch(["a", "b"]))
    assert seen[0].headers["authorization"] == "Bearer from-the-environment"


def test_embed_batch_retries_a_server_error(monkeypatch):
    responses = [httpx.Response(503), None]
    delays = []

    def handler(request):
        return responses.pop(0) or vectors(request)

    async def no_sleep(delay):
        delays.append(delay)

    serve(monkeypatch, handler)
    monkeypatch.setattr(inference.asyncio, "sleep", no_sleep)
    client = inference.EmbeddingClient(base_url="http://embed.example.test")
    assert asyncio.run(client.embed("a")) == [1.0]
    assert delays == [inference.EMBED_RETRY_BASE_DELAY]


def test_embed_batch_does_not_retry_a_client_error(monkeypatch):
    calls = []

    def handler(request):
        calls.append(request)
        return httpx.Response(401)

    serve(monkeypatch, handler)
    client = inference.EmbeddingClient(base_url="http://embed.example.test")
    with pytest.raises(httpx.HTTPStatusError):
        asyncio.run(client.embed("a"))
    assert len(calls) == 1


def test_an_unexpected_response_shape_is_a_value_error(monkeypatch):
    serve(monkeypatch, lambda request: httpx.Response(200, json={"rows": []}))
    client = inference.EmbeddingClient(base_url="http://embed.example.test")
    with pytest.raises(ValueError, match="unexpected embedding response shape"):
        asyncio.run(client.embed("a"))


def test_async_retry_stops_at_the_sleep_budget():
    attempts = []

    async def operation():
        attempts.append(1)
        raise httpx.ConnectError("down")

    async def no_sleep(delay):
        pass

    with pytest.raises(httpx.ConnectError):
        asyncio.run(
            inference.async_retry(
                operation,
                is_retryable=inference.is_retryable,
                max_attempts=10,
                base_delay=1.0,
                max_delay=4.0,
                sleep_budget=3.0,
                on_retry=lambda attempt, delay, exc: None,
                sleep=no_sleep,
            )
        )
    # Sleeps of 1 and 2 fit the budget of 3. The third proposed sleep does not.
    assert len(attempts) == 3


def test_structured_output_gives_both_engines_the_same_schema():
    schema = {"type": "object"}
    body = inference.structured_output(schema, name="sample")
    assert body["guided_json"] is schema
    assert body["response_format"]["json_schema"] == {
        "name": "sample",
        "strict": True,
        "schema": schema,
    }
