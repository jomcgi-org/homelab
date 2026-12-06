"""Text-only streaming client for OpenAI-compatible chat inference.

Grimoire chat is text-in / text-out with NO tools and NO function-calling. Both
calls post to ``<base>/v1/chat/completions`` without tools or function-calling.
Streaming also requests a trailing usage chunk via
``stream_options.include_usage``. The in-flight slot in ``limits.py`` keeps
chat load bounded (the slot is held for the whole stream).

Ported from the hub's ``grimoire_chat/inference.py``. The hub streamed through
its shared ``text_stream`` transport and recorded usage metrics through its
shared inference module; neither exists here, so the single-line SSE decode is
inline and usage reaches only the session budget. ``grimoire.inference`` holds
no chat client (each worker reads its own endpoint), so chat reads its own:

- ``GRIMOIRE_CHAT_INFERENCE_URL``: the OpenAI-compatible base URL.
- ``GRIMOIRE_CHAT_MODEL``: the model name.
- ``GRIMOIRE_CHAT_API_KEY``: an optional bearer credential.

Every default is empty, so no endpoint or model is hidden in code. Which
endpoint and model serve chat is an open decision; until both are set, every
call raises ``InferenceError`` and the turn streams an error event.
"""

from __future__ import annotations

import json
import logging
import os
from collections.abc import AsyncIterator
from dataclasses import dataclass
from urllib.parse import urlsplit

import httpx

from grimoire_chat import limits

logger = logging.getLogger(__name__)

# OpenAI-compatible base URL and model. Empty defaults plus values injection
# mean there is no hidden network destination in code.
INFERENCE_URL = os.environ.get("GRIMOIRE_CHAT_INFERENCE_URL", "")
MODEL = os.environ.get("GRIMOIRE_CHAT_MODEL", "")

# A streamed generation runs for many seconds; allow a generous read timeout but
# a short connect timeout so an unreachable endpoint fails fast rather than
# hanging a held in-flight slot.
_TIMEOUT = httpx.Timeout(
    float(os.environ.get("GRIMOIRE_CHAT_INFERENCE_TIMEOUT_SECONDS", "120")),
    connect=float(
        os.environ.get("GRIMOIRE_CHAT_INFERENCE_CONNECT_TIMEOUT_SECONDS", "5")
    ),
)

# Tests replace this with an httpx.MockTransport; production uses the default.
_TRANSPORT: httpx.AsyncBaseTransport | None = None


class InferenceError(RuntimeError):
    """The inference endpoint is unset, unreachable, or returned a bad response."""


@dataclass
class TokenDelta:
    """One incremental text chunk from the model stream."""

    text: str


@dataclass
class Usage:
    """Final token accounting for a turn.

    ``estimated`` is True when the endpoint did not report usage and the counts are a
    coarse char-based fallback so the per-session budget still advances.
    """

    prompt_tokens: int
    completion_tokens: int
    estimated: bool = False


def _require_url() -> str:
    if not INFERENCE_URL or not MODEL:
        raise InferenceError(
            "GRIMOIRE_CHAT_INFERENCE_URL or GRIMOIRE_CHAT_MODEL is not set; "
            "refusing to call inference."
        )
    return INFERENCE_URL.rstrip("/")


# Hosts where plain http may carry the credential: the local loopback only.
_LOOPBACK_HOSTS = frozenset({"localhost", "127.0.0.1", "::1"})


def _headers(url: str) -> dict[str, str]:
    """The bearer header, sent only over https (or http to the loopback).

    Raises ``InferenceError`` before any request when a credential is set and
    the URL would carry it in clear text.
    """
    credential = os.environ.get("GRIMOIRE_CHAT_API_KEY", "")
    if not credential:
        return {}
    parsed = urlsplit(url)
    if parsed.scheme != "https" and not (
        parsed.scheme == "http" and parsed.hostname in _LOOPBACK_HOSTS
    ):
        raise InferenceError(
            "GRIMOIRE_CHAT_API_KEY is set but GRIMOIRE_CHAT_INFERENCE_URL is not "
            "https; refusing to send the credential."
        )
    return {"Authorization": f"Bearer {credential}"}


def _payload(messages: list[dict[str, str]], *, max_tokens: int, stream: bool) -> dict:
    """Build the request body. No ``tools``/``functions`` key ever, by design."""
    body: dict = {
        "model": MODEL,
        "messages": messages,
        "max_tokens": max_tokens,
        "stream": stream,
    }
    if stream:
        # Ask the endpoint for a trailing usage chunk so per-turn token accounting uses
        # real prompt+completion counts rather than an estimate.
        body["stream_options"] = {"include_usage": True}
    return body


async def stream_chat(
    messages: list[dict[str, str]],
    *,
    max_tokens: int,
) -> AsyncIterator[TokenDelta | Usage]:
    """Stream a text completion for ``messages`` from the inference endpoint.

    Yields a ``TokenDelta`` per text chunk as it arrives, then exactly one
    ``Usage`` at the end. Raises ``InferenceError`` if the endpoint is unset,
    unreachable, or returns a non-2xx status.
    """
    url = _require_url()
    headers = _headers(url)
    body = _payload(messages, max_tokens=max_tokens, stream=True)
    prompt_tokens = 0
    completion_tokens = 0
    usage_seen = False
    text_parts: list[str] = []
    try:
        async with httpx.AsyncClient(timeout=_TIMEOUT, transport=_TRANSPORT) as client:
            async with client.stream(
                "POST",
                f"{url}/v1/chat/completions",
                headers=headers,
                json=body,
            ) as response:
                response.raise_for_status()
                async for line in response.aiter_lines():
                    if not line or not line.startswith("data:"):
                        continue
                    data = line[len("data:") :].strip()
                    if data == "[DONE]":
                        break
                    try:
                        chunk = json.loads(data)
                    except ValueError:
                        continue
                    usage = chunk.get("usage")
                    if usage:
                        prompt_tokens = int(usage.get("prompt_tokens") or 0)
                        completion_tokens = int(usage.get("completion_tokens") or 0)
                        usage_seen = True
                    for choice in chunk.get("choices") or []:
                        text = (choice.get("delta") or {}).get("content")
                        if text:
                            text_parts.append(text)
                            yield TokenDelta(text=text)
    except httpx.HTTPError as exc:
        raise InferenceError(f"inference request failed: {type(exc).__name__}") from exc

    if usage_seen:
        yield Usage(prompt_tokens=prompt_tokens, completion_tokens=completion_tokens)
        return
    # The endpoint did not report usage: fall back to a coarse estimate so
    # budgets move.
    prompt_estimate = limits.estimate_tokens(
        "".join(m.get("content", "") for m in messages)
    )
    completion_estimate = limits.estimate_tokens("".join(text_parts))
    yield Usage(
        prompt_tokens=prompt_estimate,
        completion_tokens=completion_estimate,
        estimated=True,
    )


async def complete(messages: list[dict[str, str]], *, max_tokens: int) -> str:
    """Non-streaming completion, used by the compaction summariser.

    Returns the assistant message content. Raises ``InferenceError`` on a bad
    endpoint or an unexpected response shape.
    """
    url = _require_url()
    headers = _headers(url)
    body = _payload(messages, max_tokens=max_tokens, stream=False)
    try:
        async with httpx.AsyncClient(timeout=_TIMEOUT, transport=_TRANSPORT) as client:
            resp = await client.post(
                f"{url}/v1/chat/completions",
                headers=headers,
                json=body,
            )
            resp.raise_for_status()
            data = resp.json()
    except httpx.HTTPError as exc:
        raise InferenceError(f"inference request failed: {type(exc).__name__}") from exc
    try:
        content = data["choices"][0]["message"]["content"]
    except (AttributeError, KeyError, IndexError, TypeError, ValueError) as exc:
        raise InferenceError(f"unexpected LLM response shape: {exc}") from exc
    if not isinstance(content, str):
        raise InferenceError("unexpected LLM response shape: content is not text")
    return content
