"""Inference settings and clients for the Grimoire workers.

Holds the parts of the hub's shared inference, embedding and retry modules
that the workers call. Every endpoint, model and credential comes from the
environment.
"""

from __future__ import annotations

import asyncio
import logging
import os
from collections.abc import Awaitable, Callable
from typing import Any, TypeVar

import httpx

logger = logging.getLogger(__name__)

T = TypeVar("T")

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
        self.read_timeout = float(os.environ.get("EMBED_BATCH_READ_TIMEOUT", "60"))

    def _headers(self) -> dict[str, str]:
        return {"Authorization": f"Bearer {self.api_key}"} if self.api_key else {}

    async def embed(self, text: str) -> list[float]:
        """Embed a single text string."""
        return (await self.embed_batch([text]))[0]

    async def embed_batch(self, texts: list[str]) -> list[list[float]]:
        """Embed ``texts`` in one HTTP call, returning vectors sorted by index.

        Retries with exponential backoff on transient errors (connection
        failures, timeouts, 5xx) so a job survives an embedding server restart.
        """
        timeout = httpx.Timeout(self.read_timeout, connect=EMBED_CONNECT_TIMEOUT)

        async def operation() -> list[list[float]]:
            async with httpx.AsyncClient(timeout=timeout) as client:
                resp = await client.post(
                    f"{self.base_url}/v1/embeddings",
                    json={"input": texts, "model": self.model},
                    headers=self._headers(),
                )
                resp.raise_for_status()
                try:
                    data = resp.json()["data"]
                    sorted_data = sorted(data, key=lambda item: item["index"])
                    return [item["embedding"] for item in sorted_data]
                except (KeyError, IndexError, TypeError) as e:
                    raise ValueError(f"unexpected embedding response shape: {e}") from e

        def on_retry(attempt: int, delay: float, exc: Exception) -> None:
            logger.warning(
                "Embedding call failed (attempt %d/%d), retrying in %.1fs: %s",
                attempt,
                EMBED_MAX_RETRIES,
                delay,
                exc,
            )

        return await async_retry(
            operation,
            is_retryable=is_retryable,
            max_attempts=EMBED_MAX_RETRIES,
            base_delay=EMBED_RETRY_BASE_DELAY,
            max_delay=EMBED_RETRY_MAX_DELAY,
            sleep_budget=self.retry_timeout,
            on_retry=on_retry,
            sleep=asyncio.sleep,
        )
