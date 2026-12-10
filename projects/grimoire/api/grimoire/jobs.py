"""Batch job handlers for the Grimoire ingest and verification pipeline.

The handlers wrap the async orchestrators in ``ingest.py``, ``extract.py``, and
``verifier.py``:

  - ``grimoire_load_chunks``: build an S3 client + embedding client, then run
    ``ingest.load_chunks`` over the ``grimoire`` bucket.
  - ``grimoire_extract_entities``: build an OpenRouter client (skipping the run
    with a warning when OPENROUTER_API_KEY is unset, never crashing the
    scheduler) + embedding client, then run ``extract.extract_chunks``.
  - ``grimoire_verify_entities``: verify supported entity details against
    marker-bearing mention chunks and report proposed outcomes without writes.

``app/jobs_main.py`` exposes all three through the shared ``_run_job`` helper.
The loader and extractor run off-pod as Argo CronWorkflows; verification is an
explicit CLI pass so an operator chooses the verifier version and bounded run.
Each handler is an ``async def`` receiving a Session; ``_run_job`` opens that
Session and awaits the handler directly. This module
is excluded from the public binary (Grimoire is private-tier only).
"""

from __future__ import annotations

import asyncio
import gzip
import json
import logging
import os
import time
from datetime import datetime, timedelta, timezone

from sqlalchemy import delete
from sqlalchemy.exc import DBAPIError
from sqlmodel import Session, select

from grimoire.models import Campaign, Embedding, KnowledgeChunk, SessionEvent
from grimoire import inference
from grimoire.db import retryable_conflict
from grimoire.s3 import s3_uri

logger = logging.getLogger("monolith.grimoire.jobs")

DEFAULT_BUCKET = "grimoire"
# Books live under ``books/<book_id>/`` in the grimoire bucket; the verbatim
# Marker extraction is archived under ``raw/`` (see grimoire/tools/upload-book.sh)
# as a gzipped ``output.json``. Mirrors ingest.DEFAULT_PREFIX.
_BOOKS_PREFIX = "books/"
DEFAULT_EXTRACT_LIMIT = 25
DEFAULT_VERIFY_LIMIT = 25
DEFAULT_VERIFY_EVIDENCE_LIMIT = 6
TRANSCRIPT_REDACTION_BATCH_SIZE = 500
# The play embedder (grimoire-embed-play, every 5 minutes) holds FOR UPDATE
# locks on utterance source rows in embedding-scan order while retention holds
# them in created_at order. Retry a conflicted batch and revisit skip-locked
# rows instead of failing the run.
TRANSCRIPT_REDACTION_RETRY_DELAY_SECONDS = 0.2
TRANSCRIPT_REDACTION_MAX_RETRIES = 50


def _expired_utterances(campaign_id: str, cutoff: datetime):
    return (
        SessionEvent.campaign_id == campaign_id,
        SessionEvent.kind == "utterance",
        SessionEvent.created_at < cutoff,
        SessionEvent.body["redacted"].as_boolean().is_not(True),
    )


# Concurrent extract calls. Extraction is asynchronous bulk work, so it gets the
# async slot budget of one decode slot and never makes an interactive caller
# queue. See inference.ASYNC_SLOT_BUDGET and
# grimoire.extract.DEFAULT_CONCURRENCY.
DEFAULT_EXTRACT_CONCURRENCY = inference.ASYNC_SLOT_BUDGET


def redact_transcripts(session: Session, *, now: datetime | None = None) -> int:
    """Redact expired utterances and their vectors, committing each bounded batch.

    Skips rows locked by the concurrent play embedder (SKIP LOCKED) and
    revisits them until they are free, retrying serialization and deadlock
    conflicts (SQLSTATE 40001/40P01) with a bounded backoff, so one overlap
    with grimoire-embed-play cannot fail the daily run.
    """
    now = now or datetime.now(timezone.utc)
    campaigns = session.exec(
        select(Campaign.id, Campaign.transcript_retention_days).order_by(Campaign.id)
    ).all()
    redacted = 0
    for campaign_id, retention_days in campaigns:
        cutoff = now - timedelta(days=retention_days)
        skipped_retries = 0
        conflict_retries = 0
        while True:
            try:
                rows = session.exec(
                    select(SessionEvent)
                    .where(*_expired_utterances(campaign_id, cutoff))
                    .order_by(SessionEvent.created_at, SessionEvent.id)
                    .limit(TRANSCRIPT_REDACTION_BATCH_SIZE)
                    .with_for_update(skip_locked=True)
                    .execution_options(populate_existing=True)
                ).all()
            except DBAPIError as exc:
                session.rollback()
                if (
                    retryable_conflict(exc)
                    and conflict_retries < TRANSCRIPT_REDACTION_MAX_RETRIES
                ):
                    conflict_retries += 1
                    logger.warning(
                        "grimoire_redact_transcripts: retrying conflicted batch "
                        "(attempt %d)",
                        conflict_retries,
                    )
                    time.sleep(TRANSCRIPT_REDACTION_RETRY_DELAY_SECONDS)
                    continue
                raise
            if not rows:
                remaining = session.exec(
                    select(SessionEvent.id)
                    .where(*_expired_utterances(campaign_id, cutoff))
                    .limit(1)
                ).first()
                if remaining is None:
                    break
                session.rollback()
                if skipped_retries >= TRANSCRIPT_REDACTION_MAX_RETRIES:
                    logger.warning(
                        "grimoire_redact_transcripts: rows still locked after %d "
                        "revisits, leaving them for the next run",
                        skipped_retries,
                    )
                    break
                skipped_retries += 1
                time.sleep(TRANSCRIPT_REDACTION_RETRY_DELAY_SECONDS)
                continue
            skipped_retries = 0
            for row in rows:
                row.body = {
                    "redacted": True,
                    **{
                        key: row.body[key]
                        for key in ("started_at", "ended_at", "source", "speaker_label")
                        if key in row.body
                    },
                }
            # The play embedder locks the same source rows before persisting.
            # Remove both current transcript and legacy event-keyed vectors.
            try:
                session.execute(
                    delete(Embedding).where(
                        Embedding.embeddable_kind.in_(("transcript", "event")),
                        Embedding.embeddable_id.in_([row.id for row in rows]),
                    )
                )
                session.commit()
            except DBAPIError as exc:
                session.rollback()
                if (
                    retryable_conflict(exc)
                    and conflict_retries < TRANSCRIPT_REDACTION_MAX_RETRIES
                ):
                    conflict_retries += 1
                    logger.warning(
                        "grimoire_redact_transcripts: retrying conflicted batch "
                        "(attempt %d)",
                        conflict_retries,
                    )
                    time.sleep(TRANSCRIPT_REDACTION_RETRY_DELAY_SECONDS)
                    continue
                raise
            conflict_retries = 0
            redacted += len(rows)
    return redacted


def _redact_transcripts() -> int:
    from grimoire.db import engine as get_engine

    with Session(get_engine()) as session:
        return redact_transcripts(session)


async def grimoire_redact_transcripts(session: Session) -> None:
    """Enforce retention even when transcript capture or play is disabled."""
    count = await asyncio.to_thread(_redact_transcripts)
    logger.info("grimoire_redact_transcripts: redacted %d utterances", count)


def _embedding_client():
    """Build the embedding client (DI seam for tests)."""
    return inference.EmbeddingClient()


def _extract_limit() -> int:
    """Read GRIMOIRE_EXTRACT_LIMIT, falling back to the default on a bad value."""
    raw = os.environ.get("GRIMOIRE_EXTRACT_LIMIT", str(DEFAULT_EXTRACT_LIMIT))
    try:
        return int(raw)
    except ValueError:
        logger.warning(
            "grimoire_extract_entities: invalid GRIMOIRE_EXTRACT_LIMIT %r, using %d",
            raw,
            DEFAULT_EXTRACT_LIMIT,
        )
        return DEFAULT_EXTRACT_LIMIT


def _extract_concurrency() -> int:
    """Read GRIMOIRE_EXTRACT_CONCURRENCY (concurrent vLLM extract calls).

    Falls back to the default on a bad or non-positive value; keep it <= the
    vLLM server's --max-num-seqs so requests batch rather than queue.
    """
    raw = os.environ.get(
        "GRIMOIRE_EXTRACT_CONCURRENCY", str(DEFAULT_EXTRACT_CONCURRENCY)
    )
    try:
        value = int(raw)
    except ValueError:
        value = 0
    if value < 1:
        logger.warning(
            "grimoire_extract_entities: invalid GRIMOIRE_EXTRACT_CONCURRENCY %r, "
            "using %d",
            raw,
            DEFAULT_EXTRACT_CONCURRENCY,
        )
        return DEFAULT_EXTRACT_CONCURRENCY
    return value


def _positive_int_env(name: str, default: int, log_name: str) -> int:
    raw = os.environ.get(name, str(default))
    try:
        value = int(raw)
    except ValueError:
        value = 0
    if value < 1:
        logger.warning("%s: invalid %s %r, using %d", log_name, name, raw, default)
        return default
    return value


def _collect_play_inputs(model: str, limit: int):
    from grimoire.db import engine as get_engine
    from grimoire.play_embeddings import collect_play_inputs

    with Session(get_engine()) as session:
        inputs = collect_play_inputs(session, model, limit)
        session.commit()
        return inputs


def _persist_play_vectors(model: str, inputs, vectors) -> int:
    from grimoire.db import engine as get_engine
    from grimoire.play_embeddings import persist_play_vectors

    with Session(get_engine()) as session:
        written = persist_play_vectors(session, model, inputs, vectors)
        session.commit()
        return written


async def grimoire_embed_play(session: Session) -> None:
    """Offload live notes and player-safe event projections to the embedder."""
    from grimoire.ingest import (
        EMBED_CHAR_BUDGET,
        EMBED_MAX_BATCH,
        EMBED_INPUT_MAX_CHARS,
    )

    client = _embedding_client()
    # Off until an endpoint is chosen: a different model breaks vector search
    # over the restored vectors (HOME-1837).
    if getattr(client, "base_url", None) == "":
        logger.warning("grimoire_embed_play: EMBEDDING_URL unset, skipping run")
        return None
    limit = _positive_int_env("GRIMOIRE_EMBED_PLAY_LIMIT", 500, "grimoire_embed_play")
    inputs = await asyncio.to_thread(_collect_play_inputs, client.model, limit)
    written = 0
    # Reuse the loader's character budget and per-input server bound.
    batch = []
    chars = 0
    for item in inputs:
        size = min(len(item.text), EMBED_INPUT_MAX_CHARS)
        if batch and (
            chars + size > EMBED_CHAR_BUDGET or len(batch) == EMBED_MAX_BATCH
        ):
            vectors = await client.embed_batch(
                [row.text[:EMBED_INPUT_MAX_CHARS] for row in batch]
            )
            written += await asyncio.to_thread(
                _persist_play_vectors, client.model, batch, vectors
            )
            batch = []
            chars = 0
        batch.append(item)
        chars += size
    if batch:
        vectors = await client.embed_batch(
            [row.text[:EMBED_INPUT_MAX_CHARS] for row in batch]
        )
        written += await asyncio.to_thread(
            _persist_play_vectors, client.model, batch, vectors
        )
    logger.info("grimoire_embed_play: selected=%d written=%d", len(inputs), written)


# --- campaign fact extraction (default off) ----------------------------------
#
# The hub ran this lens through its agent drainer and the shared routine-jobs
# table. Here one job run claims rows of the Grimoire-owned queue
# (grimoire.fact_extraction_job) and sends each prompt as one tool-free chat
# completion. GRIMOIRE_FACT_LIMIT is the run cap and defaults to 0, so session
# end keeps queueing while nothing claims.

DEFAULT_FACT_TIMEOUT_SECONDS = 300.0
# Cap on the response body of the fact endpoint (untrusted). The hub had none.
MAX_FACT_RESPONSE_BYTES = 1_048_576


class FactResponseTooLarge(ValueError):
    """The endpoint sent more than MAX_FACT_RESPONSE_BYTES."""


def _fact_settings() -> tuple[int, str, str, float] | None:
    """Read every setting before any claim. A malformed value stops the run.

    Returns None while the job is off: the limit is 0, or no endpoint or model
    is set.
    """
    raw_limit = os.environ.get("GRIMOIRE_FACT_LIMIT", "0")
    raw_timeout = os.environ.get(
        "GRIMOIRE_FACT_TIMEOUT", str(DEFAULT_FACT_TIMEOUT_SECONDS)
    )
    base_url = os.environ.get("GRIMOIRE_FACT_BASE_URL", "")
    model = os.environ.get("GRIMOIRE_FACT_MODEL", "")
    try:
        limit = int(raw_limit)
    except ValueError:
        raise ValueError("GRIMOIRE_FACT_LIMIT must be an integer") from None
    try:
        timeout = float(raw_timeout)
    except ValueError:
        timeout = 0.0
    if limit < 0:
        raise ValueError("GRIMOIRE_FACT_LIMIT must not be negative")
    if not 0 < timeout < float("inf"):
        raise ValueError("GRIMOIRE_FACT_TIMEOUT must be a positive number of seconds")
    if base_url and not base_url.startswith(("http://", "https://")):
        raise ValueError("GRIMOIRE_FACT_BASE_URL must be an http or https URL")
    if limit == 0:
        logger.info("grimoire_extract_facts: GRIMOIRE_FACT_LIMIT is 0, claims are off")
        return None
    if not base_url or not model:
        logger.warning(
            "grimoire_extract_facts: GRIMOIRE_FACT_BASE_URL or GRIMOIRE_FACT_MODEL "
            "unset, skipping run"
        )
        return None
    return limit, base_url, model, timeout


def _provider_fault(exc: Exception) -> bool:
    """A fault of the endpoint or its credential, not of one job."""
    import httpx

    if isinstance(exc, httpx.HTTPStatusError):
        code = exc.response.status_code
        return code >= 500 or code in (401, 403, 429)
    return isinstance(exc, httpx.TransportError)


def _claim_fact_job(holder: str) -> tuple[str, str, str, str] | None:
    from grimoire import fact_extraction
    from grimoire.db import engine as get_engine

    with Session(get_engine()) as session:
        job = fact_extraction.claim_job(session, holder)
        claimed = job and (job.name, job.campaign_id, job.session_id, job.viewer_key)
        # Commit without a claim too: the claim can mark abandoned jobs failed.
        session.commit()
        return claimed or None


def _fact_prompt(campaign_id: str, session_id: str, viewer_key: str) -> str:
    """Render the prompt from current visibility, not from the queue row."""
    from grimoire import fact_extraction
    from grimoire.db import engine as get_engine

    with Session(get_engine()) as session:
        return fact_extraction.build_fact_prompt(
            session, campaign_id, session_id, viewer_key
        )


def _apply_fact_result(name: str, holder: str, result_text: str) -> str:
    from grimoire import fact_extraction
    from grimoire.db import engine as get_engine

    with Session(get_engine()) as session:
        summary = fact_extraction.apply_job(session, name, holder, result_text)
        session.commit()
        return summary


def _fail_fact_job(name: str, holder: str, reason: str) -> str:
    from grimoire import fact_extraction
    from grimoire.db import engine as get_engine

    with Session(get_engine()) as session:
        status = fact_extraction.fail_job(session, name, holder, reason)
        session.commit()
        return status


def _release_fact_job(name: str, holder: str, reason: str) -> None:
    from grimoire import fact_extraction
    from grimoire.db import engine as get_engine

    with Session(get_engine()) as session:
        fact_extraction.release_job(session, name, holder, reason)
        session.commit()


async def _fact_completion(
    base_url: str, model: str, prompt: str, timeout: float, *, transport=None
) -> str:
    """One tool-free chat completion. The request carries no tool definitions.

    The body is read as a stream and refused past MAX_FACT_RESPONSE_BYTES.
    """
    import httpx

    credential = os.environ.get("GRIMOIRE_FACT_API_KEY", "")
    headers = {"Authorization": f"Bearer {credential}"} if credential else {}
    async with httpx.AsyncClient(timeout=timeout, transport=transport) as client:
        async with client.stream(  # base_url is a config value, not user input
            "POST",
            base_url,
            json={
                "model": model,
                "messages": [{"role": "user", "content": prompt}],
                "temperature": 0,
            },
            headers=headers,
        ) as resp:
            resp.raise_for_status()
            body = bytearray()
            async for chunk in resp.aiter_bytes():
                body.extend(chunk)
                if len(body) > MAX_FACT_RESPONSE_BYTES:
                    raise FactResponseTooLarge("fact response is over the size cap")
    content = json.loads(body)["choices"][0]["message"]["content"]
    if not isinstance(content, str):
        raise TypeError("fact response content is not text")
    return content


async def grimoire_extract_facts(session: Session) -> None:
    """Drain queued session-end fact extractions. Off by default.

    The run stops without a claim unless GRIMOIRE_FACT_LIMIT is positive and
    GRIMOIRE_FACT_BASE_URL (a chat completions URL) and GRIMOIRE_FACT_MODEL are
    set. GRIMOIRE_FACT_API_KEY is optional. A malformed setting raises before
    any claim. A failed attempt records only the exception type, because the
    queue row must stay free of campaign text.

    When the endpoint fails before any call of this run succeeded (no
    connection, 5xx, 429, 401 or 403), the fault is not the job's: the claim
    goes back uncounted and the run stops.
    """
    import uuid

    from grimoire.fact_extraction import ClaimLost

    settings = _fact_settings()
    if settings is None:
        return None
    limit, base_url, model, timeout = settings

    holder = uuid.uuid4().hex
    done = failed = 0
    endpoint_answered = False
    for _ in range(limit):
        claimed = await asyncio.to_thread(_claim_fact_job, holder)
        if claimed is None:
            break
        name = claimed[0]
        try:
            prompt = await asyncio.to_thread(_fact_prompt, *claimed[1:])
            result_text = await _fact_completion(base_url, model, prompt, timeout)
            endpoint_answered = True
            summary = await asyncio.to_thread(
                _apply_fact_result, name, holder, result_text
            )
        except Exception as exc:
            reason = type(exc).__name__
            stop = _provider_fault(exc) and not endpoint_answered
            try:
                if isinstance(exc, ClaimLost):
                    status = "lost"
                elif stop:
                    await asyncio.to_thread(_release_fact_job, name, holder, reason)
                    status = "released"
                else:
                    failed += 1
                    status = await asyncio.to_thread(
                        _fail_fact_job, name, holder, reason
                    )
            except ClaimLost:
                # Another run holds the job now. Its row is not ours to change.
                status = "lost"
            logger.warning(
                "grimoire_extract_facts: %s failed (%s), job %s", name, reason, status
            )
            if stop:
                logger.warning(
                    "grimoire_extract_facts: the endpoint is at fault, stopping the run"
                )
                break
            continue
        done += 1
        logger.info("grimoire_extract_facts: %s %s", name, summary)
    logger.info("grimoire_extract_facts: done=%d failed=%d", done, failed)
    return None


def _create_fact_queue() -> None:
    from grimoire import fact_extraction
    from grimoire.db import engine as get_engine

    with Session(get_engine()) as session:
        fact_extraction.create_queue_table(session)
        session.commit()


async def grimoire_create_fact_queue(session: Session) -> None:
    """Create grimoire.fact_extraction_job when it is absent (run once)."""
    await asyncio.to_thread(_create_fact_queue)
    logger.info("grimoire_create_fact_queue: table present")


async def grimoire_load_chunks(session: Session) -> None:
    """Load S3 chunk manifests into knowledge_chunk + embedding (spec #4.2.1).

    Idempotent: ``load_chunks`` upserts by ``(book_id, chunk_ref)`` and only
    re-embeds new/changed content, so a re-run over unchanged manifests is
    cheap. Returns None so the scheduler advances by the configured interval.
    """
    from grimoire.ingest import build_s3_client, load_chunks

    embed_client = _embedding_client()
    if getattr(embed_client, "base_url", None) == "":
        logger.warning("grimoire_load_chunks: EMBEDDING_URL unset, skipping run")
        return None
    bucket = os.environ.get("GRIMOIRE_S3_BUCKET", DEFAULT_BUCKET)
    s3_client = build_s3_client()
    summary = await load_chunks(session, s3_client, embed_client, bucket)
    logger.info("grimoire_load_chunks done: %s", summary)
    return None


async def grimoire_extract_entities(session: Session) -> None:
    """Extract entities/mentions/relationships from pending chunks (spec #4.2.2).

    Gates on the configured endpoint, not key presence: a hosted endpoint (the
    default / an openrouter.ai URL, or the direct DeepSeek API) needs a key, so
    the run skips (logs a warning, does not raise) when the key is unset, so a
    missing secret degrades this one job rather than crashing the scheduler tick.
    The key is read provider-agnostically from GRIMOIRE_EXTRACT_API_KEY, falling
    back to OPENROUTER_API_KEY. Any other base_url (e.g. the in-cluster Qwen vLLM
    endpoint) runs keyless. Bounded per run by GRIMOIRE_EXTRACT_LIMIT (default
    25) so a run fits the job deadline. Returns None so the scheduler advances by
    the configured interval.
    """
    from grimoire.extract import OpenRouterClient, extract_chunks

    base_url = os.environ.get("GRIMOIRE_EXTRACT_BASE_URL", "")
    api_key = os.environ.get("GRIMOIRE_EXTRACT_API_KEY") or os.environ.get(
        "OPENROUTER_API_KEY", ""
    )
    # Hosted (keyed) endpoints: OpenRouter (default / openrouter.ai) or direct
    # DeepSeek. Anything else (in-cluster vLLM) runs keyless.
    needs_key = (
        (not base_url)
        or "openrouter.ai" in base_url
        or ("api.deepseek.com" in base_url)
    )
    if needs_key and not api_key:
        logger.warning(
            "grimoire_extract_entities: hosted endpoint but no key "
            "(GRIMOIRE_EXTRACT_API_KEY / OPENROUTER_API_KEY unset), skipping run"
        )
        return None

    embed_client = _embedding_client()
    if getattr(embed_client, "base_url", None) == "":
        logger.warning("grimoire_extract_entities: EMBEDDING_URL unset, skipping run")
        return None

    limit = _extract_limit()
    concurrency = _extract_concurrency()
    or_client = OpenRouterClient(api_key=api_key)  # base_url/model read from env
    summary = await extract_chunks(
        session, or_client, embed_client, limit=limit, concurrency=concurrency
    )
    logger.info("grimoire_extract_entities done: %s", summary)
    return None


async def grimoire_verify_entities(session: Session) -> None:
    """Verify extracted numeric and structured details against mention evidence.

    The pass uses the extraction provider settings by default, with optional
    GRIMOIRE_VERIFY_* overrides. A missing hosted-provider key skips only this
    run. This handler always reports without writing corrections, nulls or
    version markers. There is no apply switch: #7190 must resolve evidence-value
    validation and missing-evidence data loss before mutation is exposed.
    """
    from grimoire.verifier import VerifierClient, verify_entities

    base_url = os.environ.get("GRIMOIRE_VERIFY_BASE_URL") or os.environ.get(
        "GRIMOIRE_EXTRACT_BASE_URL", ""
    )
    api_key = (
        os.environ.get("GRIMOIRE_VERIFY_API_KEY")
        or os.environ.get("GRIMOIRE_EXTRACT_API_KEY")
        or os.environ.get("OPENROUTER_API_KEY", "")
    )
    needs_key = (
        (not base_url) or "openrouter.ai" in base_url or "api.deepseek.com" in base_url
    )
    if needs_key and not api_key:
        logger.warning(
            "grimoire_verify_entities: hosted endpoint but no key "
            "(GRIMOIRE_VERIFY_API_KEY / GRIMOIRE_EXTRACT_API_KEY / "
            "OPENROUTER_API_KEY unset), skipping run"
        )
        return None

    limit = _positive_int_env(
        "GRIMOIRE_VERIFY_LIMIT", DEFAULT_VERIFY_LIMIT, "grimoire_verify_entities"
    )
    evidence_limit = _positive_int_env(
        "GRIMOIRE_VERIFY_EVIDENCE_LIMIT",
        DEFAULT_VERIFY_EVIDENCE_LIMIT,
        "grimoire_verify_entities",
    )
    client = VerifierClient(api_key=api_key)
    summary = await verify_entities(
        session, client, limit=limit, evidence_limit=evidence_limit, dry_run=True
    )
    logger.info("grimoire_verify_entities report-only: %s", summary)
    return None


# --- section_hierarchy backfill (spec: metadata-only, chunk_ref-keyed) --------
#
# ``section_hierarchy`` is extraction-context metadata that marker.py only
# started emitting into the chunks NDJSON after the 33 existing books were
# uploaded, so their loaded rows have it NULL. This backfill recomputes the
# ``{chunk_ref: section_hierarchy}`` map by re-running marker's EXISTING chunking
# (grimoire.marker.to_chunks) over each book's archived raw ``output.json`` and
# writes ONLY the section_hierarchy column onto the already-loaded chunks, keyed
# on (book_id, chunk_ref). It NEVER inserts a chunk, never touches
# content/embedding/mentions/relationships/extraction markers, and never
# re-embeds: a chunk whose chunk_ref no longer matches (a since-fixed section
# boundary shifted it) is simply left untouched. Re-running marker+reload would
# be unsafe precisely because a shifted chunk_ref would CREATE a new chunk and
# re-embed; keying the UPDATE on chunk_ref makes the backfill a cheap metadata
# write instead.


def _find_raw_output_key(s3_client, bucket: str, book_id: str) -> str | None:
    """Locate a book's archived Marker ``output.json`` under ``books/<id>/raw/``.

    The uploader gzips it to ``output.json.gz`` (grimoire/tools/upload-book.sh),
    but tolerate an uncompressed ``output.json`` too; prefer the gzipped one when
    both exist. Lists with the same paginated ``list_objects_v2`` pattern
    ingest.py uses. Returns the S3 key or ``None`` if no raw extraction is found.
    """
    prefix = f"{_BOOKS_PREFIX}{book_id}/raw/"
    gz_key: str | None = None
    plain_key: str | None = None
    continuation_token: str | None = None
    while True:
        kwargs: dict[str, str] = {"Bucket": bucket, "Prefix": prefix}
        if continuation_token:
            kwargs["ContinuationToken"] = continuation_token
        resp = s3_client.list_objects_v2(**kwargs)
        for obj in resp.get("Contents", []):
            key = obj["Key"]
            base = key.rsplit("/", 1)[-1]
            if base == "output.json.gz":
                gz_key = key
            elif base == "output.json":
                plain_key = key
        if resp.get("IsTruncated"):
            continuation_token = resp.get("NextContinuationToken")
        else:
            break
    return gz_key or plain_key


def _read_raw_doc(s3_client, bucket: str, book_id: str) -> dict | None:
    """Read + parse a book's raw Marker ``output.json`` (gunzipping if needed).

    Returns the JSONOutput dict, or ``None`` when the book has no archived raw
    extraction (older/manually-loaded books) so the caller can skip it.
    """
    key = _find_raw_output_key(s3_client, bucket, book_id)
    if not key:
        return None
    body = s3_client.get_object(Bucket=bucket, Key=key)["Body"].read()
    if key.endswith(".gz"):
        body = gzip.decompress(body)
    if isinstance(body, bytes):
        body = body.decode("utf-8")
    return json.loads(body)


def _hierarchy_map_from_doc(
    doc: dict, bucket: str, book_id: str
) -> dict[str, str | None]:
    """Build ``{chunk_ref: section_hierarchy}`` by re-running marker's chunking.

    Uses the SAME entrypoint the loader's manifests were produced with
    (grimoire.marker.to_chunks with the identical image_key_prefix), so chunk_ref
    is computed identically and matches the already-loaded rows. Chunking output
    is otherwise discarded: only chunk_ref + section_hierarchy are read.
    """
    from grimoire import marker

    image_key_prefix = s3_uri(bucket, f"{_BOOKS_PREFIX}{book_id}/raw/img/")
    chunks = marker.to_chunks(doc, image_key_prefix=image_key_prefix)
    mapping: dict[str, str | None] = {}
    for chunk in chunks:
        chunk_ref = chunk.get("chunk_ref")
        if chunk_ref:
            mapping[chunk_ref] = chunk.get("section_hierarchy")
    return mapping


def _apply_hierarchy_updates(
    session: Session, book_id: str, hierarchy_by_ref: dict[str, str | None]
) -> tuple[int, int]:
    """Sync core: write ONLY section_hierarchy onto existing (book_id, chunk_ref)
    rows. Returns ``(chunk_ref_matched, updated)``; does not commit (the caller
    owns the per-book commit so tests can drive it directly).

    Selects the already-loaded chunks whose chunk_ref is in the map and mutates
    section_hierarchy in place only when it actually differs (``IS DISTINCT
    FROM`` semantics, NULL-safe in Python). Rows are already session-tracked from
    the SELECT, so the mutation flushes on commit with no ``session.add`` and no
    per-row ``session.execute`` (semgrep session-add-in-loop). No row is ever
    inserted: a chunk_ref present in the map but absent from the table (a shifted
    boundary) simply does not appear in ``rows`` and is skipped. No other column,
    embedding, or extraction marker is touched.
    """
    if not hierarchy_by_ref:
        return 0, 0
    rows = list(
        session.execute(
            select(KnowledgeChunk).where(
                KnowledgeChunk.book_id == book_id,
                KnowledgeChunk.chunk_ref.in_(list(hierarchy_by_ref)),
            )
        )
        .scalars()
        .all()
    )
    updated = 0
    for row in rows:
        new_hierarchy = hierarchy_by_ref[row.chunk_ref]
        if row.section_hierarchy != new_hierarchy:
            row.section_hierarchy = new_hierarchy
            updated += 1
    return len(rows), updated


def _persist_book_hierarchy(
    book_id: str, hierarchy_by_ref: dict[str, str | None]
) -> tuple[int, int]:
    """Open a fresh session, apply one book's hierarchy updates, and commit.

    Runs off the event loop via ``asyncio.to_thread`` (so it owns its own
    session, never the scheduler's), committing per book for incremental
    durability. Delegates the testable write to ``_apply_hierarchy_updates``.
    """
    from grimoire.db import engine as get_engine

    with Session(get_engine()) as session:
        matched, updated = _apply_hierarchy_updates(session, book_id, hierarchy_by_ref)
        session.commit()
    return matched, updated


def _distinct_book_ids(only_book: str | None) -> list[str]:
    """Book ids to backfill: the single scoped book, or every book with chunks.

    ``GRIMOIRE_BACKFILL_BOOK`` (via ``only_book``) scopes to one book for a safe
    single-book verify run. Otherwise reads the distinct book_ids straight off
    knowledge_chunk in a fresh session so only books that actually have loaded
    chunks are processed.
    """
    if only_book:
        return [only_book]
    from grimoire.db import engine as get_engine

    with Session(get_engine()) as session:
        book_ids = (
            session.execute(select(KnowledgeChunk.book_id).distinct()).scalars().all()
        )
    return sorted(book_ids)


async def grimoire_backfill_hierarchy(session: Session) -> None:
    """Backfill section_hierarchy onto already-loaded chunks (metadata-only).

    For each book (all books with chunks, or the single ``GRIMOIRE_BACKFILL_BOOK``
    for a scoped verify): read its archived raw Marker ``output.json`` from S3,
    re-run marker's chunking to recompute ``{chunk_ref: section_hierarchy}``, and
    UPDATE only the section_hierarchy column of matching (book_id, chunk_ref)
    rows. Never inserts a chunk, never re-embeds, never touches any other column
    or the extraction markers. S3 reads happen here in the async handler; every
    Session write is delegated to ``asyncio.to_thread`` with a fresh session
    (monolith async-handler rule), committing per book. Returns None so the
    scheduler advances by the configured interval.
    """
    from grimoire.ingest import build_s3_client

    bucket = os.environ.get("GRIMOIRE_S3_BUCKET", DEFAULT_BUCKET)
    only_book = os.environ.get("GRIMOIRE_BACKFILL_BOOK") or None
    s3_client = build_s3_client()

    book_ids = await asyncio.to_thread(_distinct_book_ids, only_book)
    logger.info(
        "grimoire_backfill_hierarchy: %d book(s) to process%s",
        len(book_ids),
        f" (scoped to {only_book!r})" if only_book else "",
    )

    total_chunks_in_raw = 0
    total_matched = 0
    total_updated = 0
    books_processed = 0
    books_skipped = 0

    for book_id in book_ids:
        doc = _read_raw_doc(s3_client, bucket, book_id)
        if doc is None:
            logger.warning(
                "grimoire_backfill_hierarchy: no raw output.json for %s, skipping",
                book_id,
            )
            books_skipped += 1
            continue

        hierarchy_by_ref = _hierarchy_map_from_doc(doc, bucket, book_id)
        chunks_in_raw = len(hierarchy_by_ref)
        matched, updated = await asyncio.to_thread(
            _persist_book_hierarchy, book_id, hierarchy_by_ref
        )
        logger.info(
            "grimoire_backfill_hierarchy: %s chunks_in_raw=%d chunk_ref_matched=%d "
            "updated=%d",
            book_id,
            chunks_in_raw,
            matched,
            updated,
        )
        total_chunks_in_raw += chunks_in_raw
        total_matched += matched
        total_updated += updated
        books_processed += 1

    summary = {
        "books_processed": books_processed,
        "books_skipped": books_skipped,
        "chunks_in_raw": total_chunks_in_raw,
        "chunk_ref_matched": total_matched,
        "updated": total_updated,
    }
    logger.info("grimoire_backfill_hierarchy done: %s", summary)
    return None
