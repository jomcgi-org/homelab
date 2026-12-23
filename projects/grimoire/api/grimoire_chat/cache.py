"""Durable response cache for grimoire chat, scoped to one caller.

Ported from the hub's ``grimoire_chat/cache.py``: the key/value table, the
upsert and the fail-closed posture are unchanged. The hub keyed an answer on
the message, the prompt version and a corpus watermark, and replayed it to any
anonymous visitor. Private chat answers from grant-scoped retrieval and from
the caller's own transcript, so a shared entry would carry one member's
grants or conversation to another member. The key here is a hash of:

- ``normalized_message``: the user message with surrounding/collapsed
  whitespace removed and lowercased, so trivial whitespace/case differences
  still hit.
- ``prompt_version``: a stable hash of the active system prompt + model name, so
  a prompt edit or a model swap invalidates every entry.
- ``scope``: ``<campaign_id>:<app_user_id>``, so an answer replays only to the
  caller it was generated for.
- the context fingerprint: a hash of the passages retrieval returned for this
  turn (ids, titles and text). Retrieval runs first, under the caller's live
  grants, so a revoked grant or an edited entity changes the fingerprint and
  misses the old entry. It is stored in the hub's ``notes_watermark`` column.

Only opening turns are cached. A cache hit still skips inference and the in-flight slot. Any database error
fails closed: the turn generates normally and stores nothing.
"""

from __future__ import annotations

import hashlib
import logging
from collections.abc import Iterable
from dataclasses import dataclass, field

from sqlalchemy import update
from sqlalchemy.dialects.postgresql import insert as pg_insert
from sqlalchemy.dialects.sqlite import insert as sqlite_insert
from sqlmodel import Session

from grimoire.clock import utc_now
from grimoire_chat.models import ChatResponseCache

logger = logging.getLogger(__name__)


@dataclass
class CachedResponse:
    """A stored assistant turn: the full reply text plus the touched list.

    ``touched`` mirrors the ``node_touched`` SSE payloads (``id`` + ``title`` +
    ``kind``, plus the clickable ``entity_type`` / ``book_id`` / ``chunk_ref``
    fields when present) so a cache hit can repaint the same grounded nodes before
    replaying the text. Entries written before those fields existed carry only the
    ``id`` + ``title`` they were stored with and replay unchanged.
    """

    text: str
    touched: list[dict] = field(default_factory=list)


@dataclass
class CacheKey:
    """A resolved cache key: the hashed ``cache_key`` plus its component parts
    (stored alongside the row for debuggability)."""

    cache_key: str
    scope: str
    normalized_message: str
    prompt_version: str
    notes_watermark: str


def normalize_message(message: str) -> str:
    """Collapse surrounding/internal whitespace and lowercase a user message."""
    return " ".join((message or "").split()).lower()


def prompt_version(system_prompt: str, model: str) -> str:
    """Stable short hash of the active system prompt + model name.

    A change to either the server-fixed prompt or the model alias produces a new
    version string, which changes every cache key and thus invalidates the cache.
    """
    digest = hashlib.sha256()
    digest.update((system_prompt or "").encode("utf-8"))
    digest.update(b"\x00")
    digest.update((model or "").encode("utf-8"))
    return digest.hexdigest()[:16]


def scope_for(campaign_id: str, app_user_id: str) -> str:
    """The one caller a cached answer may replay to."""
    return f"{campaign_id}:{app_user_id}"


def context_fingerprint(passages: Iterable) -> str:
    """Stable hash of the retrieved context a turn was grounded on."""
    digest = hashlib.sha256()
    # Version 1 entries can hold an answer that the endpoint cut, and older entries
    # can hold a follow-up answer.
    digest.update(b"opening-turn-v2\x00")
    for passage in passages:
        for part in (passage.kind, passage.ref_id, passage.title, passage.text):
            digest.update((part or "").encode("utf-8"))
            digest.update(b"\x00")
        digest.update(b"\x01")
    return digest.hexdigest()


def _hash_key(
    normalized_message: str, prompt_version_: str, scope: str, fingerprint: str
) -> str:
    """Hash the key components into the single ``cache_key`` primary key."""
    digest = hashlib.sha256()
    for part in (normalized_message, prompt_version_, scope, fingerprint):
        digest.update(part.encode("utf-8"))
        digest.update(b"\x00")
    return digest.hexdigest()


def lookup(
    db: Session,
    scope: str,
    message: str,
    system_prompt: str,
    model: str,
    fingerprint: str,
) -> tuple[CacheKey, CachedResponse | None]:
    """Resolve the cache key and return ``(key, cached_or_None)``.

    A None value is a cache miss the caller can store under after generating.
    On a hit the row's hit_count is bumped (atomically) for observability.
    """
    normalized = normalize_message(message)
    pv = prompt_version(system_prompt, model)
    key = CacheKey(
        cache_key=_hash_key(normalized, pv, scope, fingerprint),
        scope=scope,
        normalized_message=normalized,
        prompt_version=pv,
        notes_watermark=fingerprint,
    )

    try:
        row = db.get(ChatResponseCache, key.cache_key)
    except Exception:  # noqa: BLE001 - a cache read must never fail a turn
        logger.warning(
            "grimoire_chat.cache.lookup_failed; treating as miss", exc_info=True
        )
        db.rollback()
        return key, None
    if row is None or row.scope != scope:
        return key, None

    cached = CachedResponse(text=row.response_text, touched=list(row.touched or []))
    try:
        db.execute(
            update(ChatResponseCache)
            .where(ChatResponseCache.cache_key == key.cache_key)
            .values(hit_count=ChatResponseCache.hit_count + 1)
        )
        db.commit()
    except Exception:  # noqa: BLE001 - the hit still serves even if the bump fails
        logger.warning("grimoire_chat.cache.hit_count_bump_failed", exc_info=True)
        db.rollback()
    return key, cached


def store(db: Session, key: CacheKey, response_text: str, touched: list[dict]) -> None:
    """Store a generated turn under a previously-resolved key.

    INSERT ... ON CONFLICT (cache_key) DO UPDATE so a concurrent miss on another
    pod (or a regenerated answer) refreshes the row atomically and bumps
    hit_count. A store failure must never fail the turn (the answer already
    streamed), so it is logged and swallowed.
    """
    table = ChatResponseCache.__table__
    insert_fn = sqlite_insert if db.get_bind().dialect.name == "sqlite" else pg_insert
    stmt = insert_fn(table).values(
        cache_key=key.cache_key,
        scope=key.scope,
        normalized_message=key.normalized_message,
        prompt_version=key.prompt_version,
        notes_watermark=key.notes_watermark,
        response_text=response_text,
        touched=list(touched),
        created_at=utc_now(),
        hit_count=0,
    )
    stmt = stmt.on_conflict_do_update(
        index_elements=["cache_key"],
        set_={
            "response_text": stmt.excluded.response_text,
            "touched": stmt.excluded.touched,
            "notes_watermark": stmt.excluded.notes_watermark,
            "created_at": stmt.excluded.created_at,
            "hit_count": table.c.hit_count + 1,
        },
    )
    try:
        db.execute(stmt)
        db.commit()
    except Exception:  # noqa: BLE001 - a cache write must never fail a turn
        logger.warning("grimoire_chat.cache.store_failed", exc_info=True)
        db.rollback()
