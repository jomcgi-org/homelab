"""The chat inference client, exercised only against a synthetic httpx transport."""

from __future__ import annotations

import gzip
import json
import traceback
from codecs import BOM_UTF8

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


def _text(content, **choice) -> dict:
    return {"choices": [{"delta": {"content": content}, **choice}]}


ANSWER = _frames(_text("Hi", finish_reason="stop"))


@pytest.fixture
def endpoint(monkeypatch):
    seen: list[httpx.Request] = []

    def install(body: bytes = b"", status: int = 200, headers: dict | None = None):
        def handler(request: httpx.Request) -> httpx.Response:
            seen.append(request)
            return httpx.Response(status, content=body, headers=headers)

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
            {"choices": [{"delta": {"content": "\n"}}]},
            {"choices": [{"delta": {"content": " there"}, "finish_reason": "stop"}]},
            {"choices": [], "usage": {"prompt_tokens": 7, "completion_tokens": 2}},
        )
    )
    output = [item async for item in inference.stream_chat(MESSAGES, max_tokens=321)]
    assert output == [
        inference.TokenDelta("Hello"),
        inference.TokenDelta("\n"),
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
    endpoint(_frames(_text("abcdefgh"), _text("ijklmnop", finish_reason="stop")))
    output = [item async for item in inference.stream_chat(MESSAGES, max_tokens=8)]
    assert output[-1] == inference.Usage(
        limits.estimate_tokens("Syntheticquestion"),
        limits.estimate_tokens("abcdefghijklmnop"),
        estimated=True,
    )


async def _read(output: list):
    async for item in inference.stream_chat(MESSAGES, max_tokens=8):
        output.append(item)


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "frame",
    [
        b"{",
        b"[]",
        b"[" * 100_000,
        b'{"choices": [null]}',
        b'{"choices": [{"delta": {"content": ["x"]}}]}',
        b'{"choices": [{"delta": {"content": 5}}]}',
        b'{"choices": [{"delta": {"content": "\xff"}}]}',
        b'{"usage": {"prompt_tokens": "PROVIDER-TEXT"}}',
        b'{"usage": {"prompt_tokens": 1e999}}',
        b'{"error": {"message": "PROVIDER-TEXT"}, "choices": []}',
        b'{"object": "error", "message": "PROVIDER-TEXT"}',
        b'{"choices": [{}, {"error": {"message": "PROVIDER-TEXT"}}]}',
        b'{"choices": [{"delta": {}, "finish_reason": "error"}]}',
    ],
    ids=[
        "cut",
        "list",
        "deep",
        "null",
        "parts",
        "number",
        "not-utf8",
        "usage",
        "infinite",
        "error",
        "error-object",
        "error-in-choice",
        "error-as-reason",
    ],
)
async def test_a_bad_frame_is_an_error(endpoint, frame):
    """To skip the frame would leave a hole in an answer that looks complete."""
    start = f"data: {json.dumps(_text('Start'))}\n\n".encode()
    endpoint(start + b"data: " + frame + b"\n\n" + _frames(_text(" end")))
    output = []
    with pytest.raises(inference.InferenceError) as caught:
        await _read(output)
    assert output == [inference.TokenDelta("Start")]
    # The caller logs the error with its cause.
    assert "PROVIDER-TEXT" not in "".join(traceback.format_exception(caught.value))


@pytest.mark.asyncio
async def test_an_error_line_is_an_error(endpoint):
    """Old llama.cpp servers send the error beside the data, and then the end."""
    start = f"data: {json.dumps(_text('Start'))}\n\n".encode()
    endpoint(start + b'error: {"message": "PROVIDER-TEXT"}\n\n' + _frames())
    output = []
    with pytest.raises(inference.InferenceError, match="error line") as caught:
        await _read(output)
    assert output == [inference.TokenDelta("Start")]
    assert "PROVIDER-TEXT" not in str(caught.value)


@pytest.mark.asyncio
async def test_an_error_frame_is_named_by_its_fields(endpoint):
    """A gateway that adds frames of its own is found by the log line."""
    endpoint(b'data: {"sources": ["PROVIDER-TEXT"], "done": true}\n\n')
    with pytest.raises(inference.InferenceError, match="fields: sources, done$"):
        await _read([])


@pytest.mark.asyncio
async def test_odd_frames_of_a_healthy_stream_are_read(endpoint):
    """Null fields, filter frames, typed parts, counts in two frames, CRLF."""
    thinking = {"type": "thinking", "thinking": [{"type": "text", "text": "Hm"}]}
    hello = _text([{"type": "text", "text": "Hello"}])
    hello["choices"].append({})
    frames = [
        {"choices": [], "prompt_filter_results": [], "error": None},
        {"choices": None, "error": {}},
        {"choices": [{"delta": None}]},
        {"choices": [{"content_filter_results": {}, "error": None}]},
        _text([thinking]),
        {**hello, "usage": {"prompt_tokens": None, "completion_tokens": None}},
        {"choices": [{"delta": {"content": None}, "finish_reason": "stop"}, {}]},
        {"usage": {"prompt_tokens": 7, "completion_tokens": 2.0}},
        {"choices": [], "usage": {}},
    ]
    lines = [": keep-alive", "event: chunk", *(f"data:{json.dumps(f)}" for f in frames)]
    endpoint("\r\n\r\n".join([*lines, "data: [DONE] ", "data: after"]).encode())
    output = []
    await _read(output)
    assert output == [inference.TokenDelta("Hello"), inference.Usage(7, 2)]
    assert type(output[-1].completion_tokens) is int


@pytest.mark.asyncio
@pytest.mark.parametrize("reason", [None, ""])
async def test_a_stream_that_closes_early_is_an_error(endpoint, reason):
    frame = _text("Half an ans", finish_reason=reason)
    endpoint(f"data: {json.dumps(frame)}\n\n".encode())
    output = []
    with pytest.raises(inference.InferenceError, match="stopped before the end"):
        await _read(output)
    assert output == [inference.TokenDelta("Half an ans")]


@pytest.mark.asyncio
@pytest.mark.parametrize("body", [b"", b'{"error": "busy"}', _frames()])
async def test_a_response_without_an_answer_is_an_error(endpoint, body):
    """It has no text and no counts, so it is no reply that a session pays for."""
    endpoint(body)
    with pytest.raises(inference.InferenceError, match="stopped before the end"):
        await _read([])


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "frame",
    [_text("Hi"), {"usage": {"prompt_tokens": 7, "completion_tokens": 2}}],
    ids=["text", "counts"],
)
async def test_text_or_counts_before_the_end_are_a_reply(endpoint, frame):
    endpoint(_frames(frame))
    output = []
    await _read(output)
    assert not output[-1].finished


@pytest.mark.asyncio
@pytest.mark.parametrize("failure", [httpx.ReadError, httpx.ReadTimeout])
async def test_a_connection_that_breaks_is_an_error(endpoint, failure):
    async def body():
        yield f"data: {json.dumps(_text('Half an ans'))}\n\n".encode()
        raise failure("gone")

    endpoint(body())
    output = []
    with pytest.raises(inference.InferenceError, match=failure.__name__):
        await _read(output)
    assert output == [inference.TokenDelta("Half an ans")]


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "reasons,finished",
    [
        (["stop"], True),
        (["eos"], True),
        (["eos_token"], True),
        (["length"], False),
        (["tool_calls"], False),
        (["made-up"], False),
        ([{"type": "stop"}], False),
        # A provider can flag the text after its end.
        (["stop", "content_filter"], False),
        # A gateway can hide a cut behind its own [DONE].
        ([], False),
    ],
)
async def test_usage_says_whether_the_answer_is_complete(
    endpoint, caplog, reasons, finished
):
    caplog.set_level("INFO", logger=inference.__name__)
    counts = {"prompt_tokens": 7, "completion_tokens": 2}
    ends = [_text(None, finish_reason=reason) for reason in reasons]
    endpoint(_frames({**_text("Hello"), "usage": counts}, *ends, {"choices": []}))
    output = []
    await _read(output)
    assert output == [
        inference.TokenDelta("Hello"),
        inference.Usage(**counts, finished=finished),
    ]
    # The log names the reason, because a server can have its own word for "stop".
    last = repr(reasons[-1]) if reasons else "None"
    assert caplog.messages == (
        [] if finished else [f"grimoire_chat.inference.unfinished reason={last}"]
    )


@pytest.mark.asyncio
@pytest.mark.parametrize("reason,finished", [("stop", True), ("length", False)])
async def test_a_finish_reason_ends_a_stream_without_done(endpoint, reason, finished):
    endpoint(f"data: {json.dumps(_text('Hi', finish_reason=reason))}".encode())
    output = []
    await _read(output)
    assert [output[0], output[1].finished] == [inference.TokenDelta("Hi"), finished]


@pytest.mark.asyncio
@pytest.mark.parametrize("size", [1, 7, 4096])
@pytest.mark.parametrize("end", ["\n", "\r", "\r\n"], ids=["lf", "cr", "crlf"])
async def test_text_survives_any_split_of_the_stream(endpoint, size, end):
    """U+2028 and U+0085 end a line in Python and not in an event stream."""
    text = "Caf\u00e9\u2028\u0085\N{DRAGON} end"
    frame = json.dumps(_text(text, finish_reason="stop"), ensure_ascii=False)
    lines = (end * 2).join([f"data: {frame}", "data:", "data: [DONE]"])
    body = BOM_UTF8 + lines.encode()

    async def parts():
        for start in range(0, len(body), size):
            yield body[start : start + size]

    endpoint(parts())
    output = []
    await _read(output)
    assert output[:-1] == [inference.TokenDelta(text)]
    assert output[-1].finished


@pytest.mark.asyncio
async def test_a_compressed_stream_is_read(endpoint):
    async def body():
        yield gzip.compress(ANSWER)

    endpoint(body(), headers={"content-encoding": "gzip"})
    output = []
    await _read(output)
    assert output[0] == inference.TokenDelta("Hi")


@pytest.mark.asyncio
async def test_credential_is_sent_only_when_set(endpoint, monkeypatch):
    seen = endpoint(ANSWER)
    monkeypatch.setenv("GRIMOIRE_CHAT_API_KEY", "synthetic-credential")
    [item async for item in inference.stream_chat(MESSAGES, max_tokens=8)]
    assert seen[0].headers["authorization"] == "Bearer synthetic-credential"


@pytest.mark.asyncio
async def test_http_error_becomes_inference_error(endpoint):
    endpoint(ANSWER, status=503)
    output = []
    with pytest.raises(inference.InferenceError, match="HTTPStatusError"):
        await _read(output)
    assert output == []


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
    seen = endpoint(ANSWER)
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
    seen = endpoint(ANSWER)
    monkeypatch.setattr(inference, "INFERENCE_URL", url)
    monkeypatch.setenv("GRIMOIRE_CHAT_API_KEY", "synthetic-credential")
    [item async for item in inference.stream_chat(MESSAGES, max_tokens=8)]
    assert seen[0].headers["authorization"] == "Bearer synthetic-credential"


@pytest.mark.asyncio
async def test_plain_http_without_a_credential_is_allowed(endpoint, monkeypatch):
    seen = endpoint(ANSWER)
    monkeypatch.setattr(inference, "INFERENCE_URL", "http://chat.invalid")
    [item async for item in inference.stream_chat(MESSAGES, max_tokens=8)]
    assert "authorization" not in seen[0].headers
