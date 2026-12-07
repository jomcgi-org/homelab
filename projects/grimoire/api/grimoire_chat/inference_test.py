"""The chat inference client, exercised only against a synthetic httpx transport."""

from __future__ import annotations

import json

import httpx
import pytest

from grimoire_chat import inference, limits

MESSAGES = [
    {"role": "system", "content": "Synthetic"},
    {"role": "user", "content": "question"},
]


def _frames(*chunks) -> bytes:
    lines = [f"data: {json.dumps(chunk)}\n\n" for chunk in chunks]
    return ("".join(lines) + "data: [DONE]\n\n").encode()


@pytest.fixture
def endpoint(monkeypatch):
    seen: list[httpx.Request] = []

    def install(body: bytes = b"", status: int = 200):
        def handler(request: httpx.Request) -> httpx.Response:
            seen.append(request)
            return httpx.Response(status, content=body)

        monkeypatch.setattr(inference, "_TRANSPORT", httpx.MockTransport(handler))
        return seen

    monkeypatch.setattr(inference, "INFERENCE_URL", "https://chat.invalid/base/")
    monkeypatch.setattr(inference, "MODEL", "grimoire-test-model")
    monkeypatch.delenv("GRIMOIRE_CHAT_API_KEY", raising=False)
    return install


def test_payload_has_no_tools():
    body = inference._payload(MESSAGES, max_tokens=32, stream=True)
    assert "tools" not in body
    assert "functions" not in body
    assert set(body) <= {"model", "messages", "max_tokens", "stream", "stream_options"}


@pytest.mark.asyncio
async def test_stream_yields_text_then_reported_usage(endpoint):
    seen = endpoint(
        _frames(
            {"choices": [{"delta": {"content": "Hello"}}]},
            {"choices": [{"delta": {"content": " there"}}]},
            {"choices": [], "usage": {"prompt_tokens": 7, "completion_tokens": 2}},
        )
    )
    output = [item async for item in inference.stream_chat(MESSAGES, max_tokens=321)]
    assert output == [
        inference.TokenDelta("Hello"),
        inference.TokenDelta(" there"),
        inference.Usage(prompt_tokens=7, completion_tokens=2),
    ]
    (request,) = seen
    assert str(request.url) == "https://chat.invalid/base/v1/chat/completions"
    assert "authorization" not in request.headers
    body = json.loads(request.content)
    assert body["model"] == "grimoire-test-model"
    assert body["max_tokens"] == 321
    assert body["stream_options"] == {"include_usage": True}
    assert "tools" not in body


@pytest.mark.asyncio
async def test_stream_estimates_usage_when_the_endpoint_reports_none(endpoint):
    endpoint(_frames({"choices": [{"delta": {"content": "abcdefgh"}}]}))
    output = [item async for item in inference.stream_chat(MESSAGES, max_tokens=8)]
    assert output[-1] == inference.Usage(
        limits.estimate_tokens("Syntheticquestion"),
        limits.estimate_tokens("abcdefgh"),
        estimated=True,
    )


@pytest.mark.asyncio
async def test_credential_is_sent_only_when_set(endpoint, monkeypatch):
    seen = endpoint(_frames())
    monkeypatch.setenv("GRIMOIRE_CHAT_API_KEY", "synthetic-credential")
    [item async for item in inference.stream_chat(MESSAGES, max_tokens=8)]
    assert seen[0].headers["authorization"] == "Bearer synthetic-credential"


@pytest.mark.asyncio
async def test_http_error_becomes_inference_error(endpoint):
    endpoint(status=503)
    with pytest.raises(inference.InferenceError):
        [item async for item in inference.stream_chat(MESSAGES, max_tokens=8)]


@pytest.mark.asyncio
@pytest.mark.parametrize("url,model", [("", "m"), ("https://chat.invalid", "")])
async def test_unset_endpoint_or_model_refuses(monkeypatch, url, model):
    monkeypatch.setattr(inference, "INFERENCE_URL", url)
    monkeypatch.setattr(inference, "MODEL", model)
    with pytest.raises(inference.InferenceError):
        await anext(inference.stream_chat(MESSAGES, max_tokens=8))
    with pytest.raises(inference.InferenceError):
        await inference.complete(MESSAGES, max_tokens=8)


@pytest.mark.asyncio
async def test_complete_returns_message_content(endpoint):
    seen = endpoint(
        json.dumps({"choices": [{"message": {"content": "summary"}}]}).encode()
    )
    assert await inference.complete(MESSAGES, max_tokens=16) == "summary"
    assert json.loads(seen[0].content)["stream"] is False


@pytest.mark.asyncio
@pytest.mark.parametrize("body", [{"choices": []}, {"choices": [{"message": {}}]}])
async def test_complete_rejects_a_bad_shape(endpoint, body):
    endpoint(json.dumps(body).encode())
    with pytest.raises(inference.InferenceError):
        await inference.complete(MESSAGES, max_tokens=16)


@pytest.mark.asyncio
@pytest.mark.parametrize("url", ["http://chat.invalid", "ftp://chat.invalid"])
async def test_credential_is_never_sent_without_https(endpoint, monkeypatch, url):
    seen = endpoint(_frames())
    monkeypatch.setattr(inference, "INFERENCE_URL", url)
    monkeypatch.setenv("GRIMOIRE_CHAT_API_KEY", "synthetic-credential")
    with pytest.raises(inference.InferenceError, match="not https"):
        await anext(inference.stream_chat(MESSAGES, max_tokens=8))
    with pytest.raises(inference.InferenceError, match="not https"):
        await inference.complete(MESSAGES, max_tokens=8)
    assert seen == []


@pytest.mark.asyncio
@pytest.mark.parametrize("url", ["http://localhost:8000", "http://127.0.0.1:8000"])
async def test_credential_may_use_plain_http_to_the_loopback(
    endpoint, monkeypatch, url
):
    seen = endpoint(_frames())
    monkeypatch.setattr(inference, "INFERENCE_URL", url)
    monkeypatch.setenv("GRIMOIRE_CHAT_API_KEY", "synthetic-credential")
    [item async for item in inference.stream_chat(MESSAGES, max_tokens=8)]
    assert seen[0].headers["authorization"] == "Bearer synthetic-credential"


@pytest.mark.asyncio
async def test_plain_http_without_a_credential_is_allowed(endpoint, monkeypatch):
    seen = endpoint(_frames())
    monkeypatch.setattr(inference, "INFERENCE_URL", "http://chat.invalid")
    [item async for item in inference.stream_chat(MESSAGES, max_tokens=8)]
    assert "authorization" not in seen[0].headers
