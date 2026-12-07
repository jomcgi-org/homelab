"""Grant-scoped Grimoire retrieval for private chat.

Ported from the hub's ``grimoire_chat/retrieval.py``, which grounded an
anonymous turn on the global corpus only (``is_global`` entities and every
chunk). Private chat grounds a member's turn on what that member may read in
one campaign, with the same predicates as ``grimoire.search``:

- ``play_embedding_predicate`` narrows the kNN candidates before ranking.
- Every entity hit is re-read through ``visible_entities_query`` for the
  caller's viewer (``"dm"``, a player character id, or None) and shaped by
  ``project_entity``. A player sees global entities and entities granted to
  their character; a partial grant shows identity plus revealed details only;
  a name-only grant is dropped. A player without a character sees global
  entities only.
- Chunk hits are the global sourcebook corpus, as in ``grimoire.search``.

``RetrievalScope`` carries the campaign, viewer and member. Only the router
builds one, after it verified the caller's identity and live membership, so no
retrieval runs before that check.

Embedding-model-space match. Cosine distance is only meaningful WITHIN a single
embedding model's vector space. We embed the live query with the same client
the campaign search uses (``grimoire.embedding.get_embedding_client``), and pass
its model to ``grimoire.search.knn_embeddings``, which restricts the cosine
search to rows stored under it.

The router injects the returned passages/entities as clearly-delimited
reference DATA (not instructions), and the model has no tools, so retrieved
content cannot act.
"""

from __future__ import annotations

import logging
import os
import re
from dataclasses import dataclass
from typing import Any

from sqlalchemy import func, or_
from sqlmodel import Session

from grimoire.audience import Member
from grimoire.embedding import get_embedding_client
from grimoire.models import (
    ENTITY_DETAIL_MODELS,
    Book,
    Embedding,
    Entity,
    KnowledgeChunk,
)
from grimoire.play_embeddings import play_embedding_predicate
from grimoire.search import OVERFETCH_FACTOR, knn_embeddings
from grimoire.visibility import Viewer, project_entity, visible_entities_query

logger = logging.getLogger(__name__)

# How many distinct corpus passages/entities a turn grounds on. Configurable via
# env; starting point ~6.
RETRIEVAL_K = int(os.environ.get("GRIMOIRE_CHAT_RETRIEVAL_K", "6"))

# Per-passage character cap so k retrieved passages cannot blow the model context
# (a Grimoire chunk can be a whole page). The DATA block stays bounded; the model
# still gets the most relevant span of each hit. Configurable, generous default.
_MAX_PASSAGE_CHARS = int(os.environ.get("GRIMOIRE_CHAT_MAX_PASSAGE_CHARS", "1200"))

# Hybrid retrieval: how many visible entities a single lexical name-match may
# anchor per query (kept small so name matches never crowd out the semantic
# passages), and how many extra slots past k the merged set is allowed so the
# lexical anchors sit ALONGSIDE the vector hits rather than evicting them.
_LEXICAL_ENTITY_LIMIT = int(os.environ.get("GRIMOIRE_CHAT_LEXICAL_ENTITY_LIMIT", "3"))
_MERGE_HEADROOM = int(os.environ.get("GRIMOIRE_CHAT_MERGE_HEADROOM", "3"))

# A lexical name match is a strong, exact signal that the corpus contains the
# named thing, so it is scored above any cosine hit (whose 1 - distance tops out
# near 1.0) to mark it as the anchor. Merge order is still explicit (lexical
# first), so this only affects any downstream score display, not ordering.
_LEXICAL_HIT_SCORE = 2.0

# Query tokens that carry no entity-name signal, dropped before the lexical
# name match so "who is Gundren?" searches on "gundren" (not "who"/"is"). A short,
# deliberately conservative list: proper-noun-ish tokens like "gundren" or
# "beholder" are never in here, so they always survive as name candidates.
_NAME_STOPWORDS = frozenset(
    {
        "who",
        "what",
        "whom",
        "whose",
        "which",
        "when",
        "where",
        "why",
        "how",
        "the",
        "and",
        "for",
        "are",
        "was",
        "were",
        "does",
        "did",
        "can",
        "could",
        "would",
        "should",
        "you",
        "your",
        "this",
        "that",
        "these",
        "those",
        "with",
        "from",
        "about",
        "tell",
        "there",
        "here",
        "have",
        "has",
        "had",
        "into",
        "lair",
        "info",
        "please",
        "explain",
        "describe",
    }
)


@dataclass(frozen=True)
class RetrievalScope:
    """What one authorized caller may read: a campaign and their viewer in it.

    ``viewer`` is ``"dm"``, the member's player character id, or None for a
    player without a character. ``member`` is the live ``CampaignMember`` row.
    """

    campaign_id: str
    viewer: Viewer
    member: Member


@dataclass
class RetrievedPassage:
    """One grounded corpus hit: a chunk of sourcebook prose or a corpus entity.

    ``ref_id`` is the chunk id or entity id (the node_touched id); ``title`` is a
    human label (book + section, or entity name + type); ``text`` is the injected
    reference content (chunk prose, or a compact entity statblock/summary);
    ``kind`` is ``"chunk"`` or ``"entity"``. The touched-node set is exactly the
    returned passages.

    ``entity_type`` is the corpus entity_type (npc/creature/spell/...) for an
    entity hit and ``None`` for a chunk; ``book_id``/``chunk_ref`` are the chunk's
    book and in-book ref for a chunk hit and ``None`` for an entity. They let the
    frontend make the GROUNDED IN chip clickable (deep-link a chunk into the
    reader, open an entity by type) without a second lookup.
    """

    ref_id: str
    title: str
    text: str
    kind: str
    score: float
    entity_type: str | None = None
    book_id: str | None = None
    chunk_ref: str | None = None


def _truncate(text: str) -> str:
    text = text or ""
    if len(text) <= _MAX_PASSAGE_CHARS:
        return text
    return text[:_MAX_PASSAGE_CHARS].rstrip() + " ..."


def _resolve_chunk(
    session: Session, chunk_id: str, distance: float
) -> RetrievedPassage | None:
    """Shape a chunk hit: sourcebook prose titled by its book + section."""
    chunk = session.get(KnowledgeChunk, chunk_id)
    if chunk is None:
        return None
    book = session.get(Book, chunk.book_id)
    display = book.display_name if book else chunk.book_id
    title = f"{display}: {chunk.section_path}" if chunk.section_path else display
    return RetrievedPassage(
        ref_id=chunk.id,
        title=title,
        text=_truncate(chunk.content),
        kind="chunk",
        score=1.0 - distance,
        book_id=chunk.book_id,
        chunk_ref=chunk.chunk_ref,
    )


# Projection keys that are bookkeeping, not reference material for the model.
_STATBLOCK_SKIP = frozenset(
    {
        "id",
        "entity_type",
        "name",
        "source_type",
        "is_global",
        "created_in_session",
        "created_at",
        "grant",
    }
)


def _entity_statblock(entity: Entity, projected: dict[str, Any]) -> str:
    """A compact one-block summary of an entity from its visible projection.

    Folds the fields ``project_entity`` returned for this viewer into
    ``key: value`` lines under a ``Name (entity_type)`` header. A partial grant
    contributes only its revealed details. A full view also folds the generic
    ``detail`` JSONB (gameplay/mechanics types with no typed table), which the
    campaign routes show under the same full scope. Empty/None values are
    dropped so the block stays tight.
    """
    header = f"{entity.name} ({entity.entity_type})"
    fields: dict[str, Any] = {}
    if "revealed_details" in projected:
        revealed = projected["revealed_details"]
        if isinstance(revealed, dict):
            fields.update(revealed)
        elif revealed:
            fields["revealed"] = revealed
    else:
        fields.update(
            (key, value)
            for key, value in projected.items()
            if key not in _STATBLOCK_SKIP
        )
        if isinstance(entity.detail, dict):
            fields.update(entity.detail)
    parts = []
    for key, value in fields.items():
        if value in (None, "", {}, []):
            continue
        parts.append(f"{key}: {value}")
    body = "; ".join(parts)
    return f"{header}\n{body}" if body else header


def _visible_entities(scope: RetrievalScope):
    """The caller's entity read predicate, as ``grimoire.search`` applies it."""
    query = visible_entities_query(scope.campaign_id, scope.viewer)
    if scope.viewer is None:
        # A player without a character holds no grants: global entities only.
        query = query.where(Entity.is_global)
    return query


def _resolve_entity(
    session: Session, scope: RetrievalScope, entity_id: str, distance: float
) -> RetrievedPassage | None:
    """Shape an entity hit the caller may see, or None.

    Re-reads the live entity through the caller's visibility predicate and
    projects it for their viewer, so an ungranted private entity, another
    campaign's entity and a name-only grant all resolve to None.
    """
    rows = session.exec(_visible_entities(scope).where(Entity.id == entity_id)).all()
    if not rows:
        return None
    entity, grant = rows[0]
    if scope.viewer == "dm":
        # The DM view annotates grants; the statblock never shows them.
        grant = None
    detail_model = ENTITY_DETAIL_MODELS.get(entity.entity_type)
    detail = session.get(detail_model, entity_id) if detail_model else None
    projected = project_entity(entity, detail, grant, scope.viewer, context="lookup")
    if projected is None:
        return None
    return RetrievedPassage(
        ref_id=entity.id,
        title=f"{entity.name} ({entity.entity_type})",
        text=_truncate(_entity_statblock(entity, projected)),
        kind="entity",
        score=1.0 - distance,
        entity_type=entity.entity_type,
    )


def _resolve_hits(
    session: Session,
    scope: RetrievalScope,
    hits: list[tuple[Embedding, float]],
    limit: int,
) -> list[RetrievedPassage]:
    """Resolve raw kNN hits into scored passages, deduped by ref_id, up to limit.

    Entity hits the caller may not see and dangling ids resolve to None and are
    dropped, so over-fetching keeps the final set from being starved by them.
    """
    out: list[RetrievedPassage] = []
    seen: set[str] = set()
    for embedding, distance in hits:
        if embedding.embeddable_kind == "chunk":
            resolved = _resolve_chunk(session, embedding.embeddable_id, distance)
        elif embedding.embeddable_kind == "entity":
            resolved = _resolve_entity(
                session, scope, embedding.embeddable_id, distance
            )
        else:
            resolved = None
        if resolved is None or resolved.ref_id in seen:
            continue
        seen.add(resolved.ref_id)
        out.append(resolved)
        if len(out) >= limit:
            break
    return out


def _candidate_name_tokens(query: str) -> list[str]:
    """Entity-name candidate tokens from a query: alphanumeric runs of length
    >= 3 that are not question/filler stopwords, de-duplicated in order.

    Splitting on non-alphanumerics and dropping the small ``_NAME_STOPWORDS`` set
    leaves the proper-noun-ish tokens ("gundren", "beholder") that a lexical name
    match should anchor on, so "who is Gundren?" reduces to ["gundren"].
    """
    seen: set[str] = set()
    tokens: list[str] = []
    for raw in re.split(r"[^0-9a-zA-Z]+", query.lower()):
        if len(raw) < 3 or raw in _NAME_STOPWORDS or raw in seen:
            continue
        seen.add(raw)
        tokens.append(raw)
    return tokens


def _lexical_entity_hits(
    session: Session, scope: RetrievalScope, query: str, limit: int
) -> list[RetrievedPassage]:
    """Visible entities whose name contains a candidate query token.

    A pure-vector search can rank a named entity below its more-typical siblings
    (the real "who is Gundren?" miss), so this case-insensitive name-substring
    match reliably surfaces a named entity. It runs on the caller's visibility
    predicate, and each hit is shaped through the same ``_resolve_entity`` the
    vector path uses, so an entity the caller cannot see is never anchored.
    Shortest names first so the tightest match wins the small cap.
    """
    tokens = _candidate_name_tokens(query)
    if not tokens:
        return []
    rows = session.exec(
        _visible_entities(scope)
        .where(or_(*(func.lower(Entity.name).contains(tok) for tok in tokens)))
        .order_by(func.length(Entity.name), Entity.name, Entity.id)
        # The DM view yields one row per grant; over-fetch, then dedupe.
        .limit(limit * OVERFETCH_FACTOR)
    ).all()
    hits: list[RetrievedPassage] = []
    seen: set[str] = set()
    for entity, _grant in rows:
        if entity.id in seen:
            continue
        seen.add(entity.id)
        resolved = _resolve_entity(session, scope, entity.id, 0.0)
        if resolved is None:
            continue
        # Mark as the exact-match anchor; merge order is still explicit below.
        resolved.score = _LEXICAL_HIT_SCORE
        hits.append(resolved)
        if len(hits) >= limit:
            break
    return hits


def _merge_hits(
    lexical: list[RetrievedPassage],
    vector: list[RetrievedPassage],
    cap: int,
) -> list[RetrievedPassage]:
    """Merge lexical anchors FIRST, then vector hits, dedup by ref_id, up to cap.

    Lexical name matches lead so a named entity reliably surfaces; the vector hits
    follow so semantic passages are still present. ``cap`` is k + a small headroom
    so a couple of anchors do not fully evict the semantic set.
    """
    merged: list[RetrievedPassage] = []
    seen: set[str] = set()
    for passage in (*lexical, *vector):
        if passage.ref_id in seen:
            continue
        seen.add(passage.ref_id)
        merged.append(passage)
        if len(merged) >= cap:
            break
    return merged


async def retrieve(
    session: Session,
    query: str,
    *,
    scope: RetrievalScope,
    k: int | None = None,
    embed_client: Any | None = None,
) -> list[RetrievedPassage]:
    """Embed ``query`` and return up to ``k`` distinct passages ``scope`` may read.

    Best-effort: an empty/blank query, no matches, or a transient embedder failure
    all yield an empty list so the turn proceeds ungrounded rather than erroring.
    Failing open is safe because confinement is the visibility predicate, not
    retrieval: the worst case is a less-grounded answer, never a leaked entity.
    """
    if not query or not query.strip():
        return []
    limit = k if k is not None else RETRIEVAL_K
    client = embed_client or get_embedding_client()
    # No embeddings endpoint configured: ground nothing rather than attempt a
    # network call (keeps unconfigured/dev/test turns fast and ungrounded).
    if embed_client is None and not getattr(client, "base_url", None):
        return []
    # The stored corpus embeddings live in this model's vector space; pass it to
    # knn_embeddings so the cosine search never mixes model spaces (see docstring).
    model = getattr(client, "model", None)
    try:
        vector = await client.embed(query)
        hits = knn_embeddings(
            session,
            vector,
            ("chunk", "entity"),
            max(1, limit) * OVERFETCH_FACTOR,
            model=model,
            where=play_embedding_predicate(
                scope.campaign_id, scope.viewer, scope.member
            ),
        )
        vector_passages = _resolve_hits(session, scope, hits, limit)
        # Hybrid: a lexical entity-name match reliably surfaces a named entity the
        # pure-vector search ranked below its siblings. Anchors lead, vector hits
        # follow, deduped and capped at k + a small headroom.
        lexical_passages = _lexical_entity_hits(
            session, scope, query, _LEXICAL_ENTITY_LIMIT
        )
        passages = _merge_hits(
            lexical_passages, vector_passages, limit + _MERGE_HEADROOM
        )
    except Exception:  # noqa: BLE001 - retrieval is best-effort; never fail a turn
        logger.exception("grimoire_chat.retrieval.failed; answering ungrounded")
        return []
    return passages
