"""Inference settings and clients for the Grimoire workers.

Holds the parts of the hub's shared inference, embedding and retry modules
that the workers call. Every endpoint, model and credential comes from the
environment.
"""

from __future__ import annotations

import asyncio
import logging
import math
import os
from collections.abc import AsyncIterator, Awaitable, Callable, Iterator, Mapping
from typing import Any, TypeVar

import httpx

logger = logging.getLogger(__name__)

T = TypeVar("T")
K = TypeVar("K")

# Asynchronous callers (extraction, verification, background jobs) get exactly
# one decode slot each. Bulk work is throughput-shaped, so it must never be
# the reason an interactive caller waits. This bounds fan-out within one job
# process. It is not a semaphore across pods.
ASYNC_SLOT_BUDGET = 1


def structured_output(schema: dict[str, Any], *, name: str) -> dict[str, Any]:
    """Return vLLM and llama.cpp structured-output extensions for ``schema``.

    vLLM honors ``guided_json`` and llama.cpp honors the equivalent JSON Schema
    ``response_format``. Both reference the same schema, so the active engine
    applies the same constraint while the unsupported vendor field is inert.
    """
    return {
        "guided_json": schema,
        "response_format": {
            "type": "json_schema",
            "json_schema": {
                "name": name,
                "strict": True,
                "schema": schema,
            },
        },
    }


def is_retryable(exc: Exception) -> bool:
    if isinstance(
        exc,
        (
            httpx.ConnectError,
            httpx.ConnectTimeout,
            httpx.ReadTimeout,
            httpx.WriteError,
            httpx.RemoteProtocolError,
            httpx.PoolTimeout,
            httpx.NetworkError,
        ),
    ):
        return True
    return isinstance(exc, httpx.HTTPStatusError) and exc.response.status_code >= 500


async def async_retry(
    operation: Callable[[], Awaitable[T]],
    *,
    is_retryable: Callable[[Exception], bool],
    max_attempts: int,
    base_delay: float,
    max_delay: float,
    sleep_budget: float,
    on_retry: Callable[[int, float, Exception], None],
    sleep: Callable[[float], Awaitable[None]],
) -> T:
    """Preserve prospective sleep accounting, including the final attempt's sleep.

    The callback receives the one-based attempt, delay and exception only after
    the proposed cumulative sleep passes the budget check. Request resources
    belong to operation and must be released before it returns or raises.
    """
    elapsed = 0.0
    last_exc: Exception | None = None
    for attempt in range(max_attempts):
        try:
            return await operation()
        except Exception as exc:
            last_exc = exc
            if not is_retryable(exc):
                raise

            delay = min(base_delay * (2**attempt), max_delay)
            elapsed += delay
            if elapsed > sleep_budget:
                break

            on_retry(attempt + 1, delay, exc)
            await sleep(delay)

    raise last_exc  # type: ignore[misc]


DEFAULT_EMBEDDING_MODEL = "voyage-4-nano"

# Retry configuration, generous enough to survive a model reload.
EMBED_MAX_RETRIES = 12
EMBED_RETRY_BASE_DELAY = 2.0  # seconds
EMBED_RETRY_MAX_DELAY = 30.0  # cap per-retry wait
EMBED_CONNECT_TIMEOUT = 5.0

# One request of a bulk job holds at most this much text, and a longer text gives
# only its beginning. The endpoint runs on CPU and has one slot, so its time grows
# with the text, and a request holds up every other one. With two CPUs, 60,000
# characters took 61 to 375 seconds (projects/inference/ARCHITECTURE.md, "Speed").
EMBED_MAX_CHARS = 12_000
EMBED_MAX_TEXTS = 64

# Someone waits for the answer to a question, and the edge ends a request after 15 s.
EMBED_QUESTION_SECONDS = 4.0

# The endpoint has these answers for an input that it cannot embed. llama.cpp gives
# a 500 to more than 8,192 tokens, for example to a long page of dice tables.
EMBED_REFUSALS = frozenset({400, 413, 422, 500})


def _refused(exc: Exception) -> bool:
    """The endpoint got the input and gave no usable vector, or none in time.

    A fault of the endpoint looks the same (see ``_embed_or_refuse``).
    """
    if isinstance(exc, httpx.HTTPStatusError):
        return exc.response.status_code in EMBED_REFUSALS
    return isinstance(exc, (httpx.ReadTimeout, ValueError))


class EmbeddingClient:
    """Calls an OpenAI-compatible ``/v1/embeddings`` endpoint.

    ``EMBEDDING_URL`` is the base URL and ``EMBEDDING_MODEL`` the model. The
    request carries a bearer header only when ``EMBEDDING_API_KEY`` is set.
    ``EMBED_RETRY_TIMEOUT`` and ``EMBED_BATCH_READ_TIMEOUT`` let a bulk
    backfill allow more time than the defaults.
    """

    def __init__(
        self,
        *,
        base_url: str | None = None,
        model: str | None = None,
        api_key: str = "",
    ):
        self.base_url = base_url or os.environ.get("EMBEDDING_URL", "")
        self.model = model or os.environ.get("EMBEDDING_MODEL", DEFAULT_EMBEDDING_MODEL)
        self.api_key = api_key or os.environ.get("EMBEDDING_API_KEY", "")
        self.retry_timeout = float(os.environ.get("EMBED_RETRY_TIMEOUT", "300"))
        # Twice the time that a request of EMBED_MAX_CHARS needs, because it can wait
        # behind another one.
        self.read_timeout = float(os.environ.get("EMBED_BATCH_READ_TIMEOUT", "180"))

    def _headers(self) -> dict[str, str]:
        return {"Authorization": f"Bearer {self.api_key}"} if self.api_key else {}

    async def _request(self, texts: list[str]) -> list[list[float]]:
        """Embed ``texts`` in one HTTP call. The vectors come in their order."""
        timeout = httpx.Timeout(self.read_timeout, connect=EMBED_CONNECT_TIMEOUT)
        async with httpx.AsyncClient(timeout=timeout) as client:
            resp = await client.post(
                f"{self.base_url}/v1/embeddings",
                json={"input": texts, "model": self.model},
                headers=self._headers(),
            )
            resp.raise_for_status()
        try:
            rows = sorted(resp.json()["data"], key=lambda item: item["index"])
            vectors = [item["embedding"] for item in rows]
            complete = [item["index"] for item in rows] == list(range(len(texts)))
            # llama.cpp writes a number that is not finite as null, and it answers
            # with zeros when it has no vector for a text.
            usable = all(map(any, vectors)) and all(
                math.isfinite(x) for vector in vectors for x in vector
            )
        except (KeyError, IndexError, TypeError) as e:
            raise ValueError(f"unexpected embedding response shape: {e}") from e
        if not complete or not usable:
            raise ValueError("unexpected embedding response: not one vector per text")
        return vectors

    async def embed(self, text: str) -> list[float]:
        """Embed a question. Its reader waits, so this asks once and not for long."""
        async with asyncio.timeout(EMBED_QUESTION_SECONDS):
            (vector,) = await self._request([text])
        return vector

    async def embed_batch(
        self,
        texts: list[str],
        *,
        final: Callable[[Exception], bool] = lambda exc: False,
    ) -> list[list[float]]:
        """Embed ``texts`` in one HTTP call. The vectors come in their order.

        Retries with exponential backoff on transient errors (connection
        failures, timeouts, 5xx) so a job survives an embedding server restart.
        An error that is ``final`` gets no retry.
        """

        def on_retry(attempt: int, delay: float, exc: Exception) -> None:
            logger.warning(
                "Embedding call failed (attempt %d/%d), retrying in %.1fs: %s",
                attempt,
                EMBED_MAX_RETRIES,
                delay,
                exc,
            )

        return await async_retry(
            lambda: self._request(texts),
            is_retryable=lambda exc: is_retryable(exc) and not final(exc),
            max_attempts=EMBED_MAX_RETRIES,
            base_delay=EMBED_RETRY_BASE_DELAY,
            max_delay=EMBED_RETRY_MAX_DELAY,
            sleep_budget=self.retry_timeout,
            on_retry=on_retry,
            sleep=asyncio.sleep,
        )


def _requests(texts: Mapping[K, str]) -> Iterator[dict[K, str]]:
    """Group ``texts`` into requests, with each text cut to the size of one."""
    request: dict[K, str] = {}
    size = 0
    for key, text in texts.items():
        if len(text) > EMBED_MAX_CHARS:
            logger.warning(
                "Embedding %d of %d characters of %s", EMBED_MAX_CHARS, len(text), key
            )
            text = text[:EMBED_MAX_CHARS]
        if request and (
            size + len(text) > EMBED_MAX_CHARS or len(request) == EMBED_MAX_TEXTS
        ):
            yield request
            request, size = {}, 0
        request[key] = text
        size += len(text)
    if request:
        yield request


async def _embed_or_refuse(
    client: EmbeddingClient, texts: list[str]
) -> list[list[float]] | None:
    """The vectors of ``texts``, or None when the endpoint cannot embed them.

    A fault of the endpoint looks like a refusal. So after the first one the client
    embeds one word, with the retries that outlast a restart, and then asks again.
    An endpoint that refuses the word too stops the job.
    """
    try:
        return await client.embed_batch(texts, final=_refused)
    except Exception as exc:
        if not _refused(exc):
            raise
        too_slow = isinstance(exc, httpx.ReadTimeout)
    await client.embed_batch(["Grimoire"])
    if too_slow:
        # A second try would take as long.
        return None
    try:
        return await client.embed_batch(texts, final=_refused)
    except Exception as exc:
        if not _refused(exc):
            raise
    return None


async def embed_texts(
    client: EmbeddingClient, texts: Mapping[K, str]
) -> AsyncIterator[dict[K, list[float] | None]]:
    """Embed ``texts`` and yield the vectors of each request, by the keys of ``texts``.

    A caller that stores each part keeps it when a later request fails. One refused
    text fails its whole request, so a refused request is halved until that text is
    alone. Its vector is then None, and the log names its key.
    """
    for request in _requests(texts):
        parts = [request]
        while parts:
            part = parts.pop()
            vectors = await _embed_or_refuse(client, list(part.values()))
            if vectors is not None:
                yield dict(zip(part, vectors, strict=True))
            elif len(part) > 1:
                items = list(part.items())
                half = len(items) // 2
                parts += [dict(items[half:]), dict(items[:half])]
            else:
                (key,) = part
                logger.warning("The embedder refused %s", key)
                yield {key: None}
