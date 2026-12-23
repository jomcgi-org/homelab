"""Grant-filtered search over entities, chunks and what the members wrote.

Knowledge search first looks for the query as it is written. Unless names and the
members' own texts fill the page, it embeds the query, over-fetches nearest
neighbors from the generic ``embedding`` table, and applies live visibility
predicates before shaping and trimming to ``k`` results.

``knn_embeddings`` is the only pgvector-specific code in this module, kept
deliberately tiny so tests can stub it directly (SQLite test fixtures have no
cosine_distance operator). Each function here is sync, because it uses a Session.
The search route runs in a thread: a search can read the whole history of a
campaign, and the one API pod has one event loop.
"""

from __future__ import annotations

import asyncio
import logging
from typing import Any, Protocol

import httpx
from sqlalchemy import func, or_
from sqlalchemy.sql.elements import ColumnElement
from sqlmodel import Session, select

from grimoire.audience import (
    Member,
    audience_predicate,
    can_see,
    can_see_note,
    note_predicate,
)
from grimoire.models import (
    Book,
    CharacterFact,
    Embedding,
    Entity,
    KnowledgeChunk,
    Note,
    SessionEvent,
)
from grimoire.names import closest_name_first
from grimoire.play_embeddings import (
    EVENT_KINDS,
    event_embedding_kind,
    event_text,
    play_embedding_predicate,
)
from grimoire.visibility import Viewer, project_entity, visible_entities_query
from grimoire.voices import speaker_ref

logger = logging.getLogger(__name__)

# How many extra candidates to pull past ``k`` before visibility filtering and
# trimming, so grant-invisible hits do not starve the final result set.
OVERFETCH_FACTOR = 4

# Of ``k`` hits, the places that names leave to the texts of the members.
_OWN_PLACES = 3

# Characters of chunk content shown in a search hit preview.
_CHUNK_PREVIEW_LEN = 200

# Events the lexical search holds in memory at a time.
_EVENT_PAGE = 500


class _Embedder(Protocol):
    async def embed(self, text: str) -> list[float]: ...


def knn_embeddings(
    session: Session,
    query_vector: list[float],
    kinds: tuple[str, ...],
    limit: int,
    model: str | None = None,
    where: ColumnElement[bool] | None = None,
) -> list[tuple[Embedding, float]]:
    """Nearest ``embedding`` rows to ``query_vector`` among ``kinds``.

    Ordered by ascending cosine distance (closest first), capped at
    ``limit``. Deliberately does no visibility filtering or result shaping,
    so it stays a thin, easily stubbed seam over the one pgvector-specific
    operator this module needs.

    ``model``, when supplied, additionally restricts the search to rows stored
    under that embedding model. Cosine distance is only meaningful WITHIN one
    model's vector space, so a caller whose query vector came from a specific
    embedding model can pass that model here to guarantee it never scores its
    query against a vector from a different (incompatible) model. Defaults to
    None (no filter), preserving the single-model behaviour existing callers
    rely on.

    ``where`` is an optional candidate clause composed before ranking and the
    limit. Callers still resolve and authorize every candidate from live rows.
    """
    distance = Embedding.vector.cosine_distance(query_vector)
    stmt = select(Embedding, distance.label("distance")).where(
        Embedding.embeddable_kind.in_(kinds)
    )
    if model is not None:
        stmt = stmt.where(Embedding.model == model)
    if where is not None:
        stmt = stmt.where(where)
    stmt = stmt.order_by(distance.asc()).limit(limit)
    rows = session.execute(stmt).all()
    return [(row[0], float(row[1])) for row in rows]


def _resolve_chunk_hit(
    session: Session, chunk_id: str, distance: float
) -> dict[str, Any] | None:
    """Sync: shape a chunk hit. Chunks are always visible in v1 (global corpus)."""
    chunk = session.get(KnowledgeChunk, chunk_id)
    if chunk is None:
        return None
    # Resolve the book's display name so the omnibox can title chunk hits with a
    # human name (and link into the reader) instead of showing the raw book_id.
    book = session.get(Book, chunk.book_id)
    return {
        "kind": "chunk",
        "id": chunk.id,
        "book_id": chunk.book_id,
        "display_name": book.display_name if book else chunk.book_id,
        "section_path": chunk.section_path,
        "preview": chunk.content[:_CHUNK_PREVIEW_LEN],
        "score": 1.0 - distance,
    }


def _resolve_entity_hit(
    session: Session,
    campaign_id: str,
    viewer: Viewer,
    entity_id: str,
    distance: float,
) -> dict[str, Any] | None:
    """Sync: apply the visibility predicate/projection to one entity hit.

    Builds on visible_entities_query()/project_entity() scoped to a single
    entity_id, keeping the grant predicate in the shared visibility helpers.
    Returns None when the entity does not exist, is not visible to the viewer at all
    (ungranted, non-global), or is a name_only grant (dropped in lookup
    context per spec #3.3).

    The DM view can return multiple (entity, grant) row tuples for the same
    entity (one per grant, per visible_entities_query()'s docstring); these
    are folded into a single result with a "grants" list, mirroring
    router._aggregate_dm_rows without importing it (router.py imports this
    module to wire the endpoint, so importing back would be circular).
    """
    rows = session.exec(
        visible_entities_query(campaign_id, viewer).where(Entity.id == entity_id)
    ).all()
    if not rows:
        return None

    if viewer == "dm":
        entity = rows[0][0]
        projected = project_entity(entity, None, rows[0][1], viewer, context="lookup")
        projected.pop("grant", None)
        projected["grants"] = [
            {
                "player_character_id": grant.player_character_id,
                "grant_scope": grant.grant_scope,
                "revealed_details": grant.revealed_details,
            }
            for _, grant in rows
            if grant is not None
        ]
    else:
        entity, grant = rows[0]
        projected = project_entity(entity, None, grant, viewer, context="lookup")
        if projected is None:
            return None

    projected["kind"] = "entity"
    projected["score"] = 1.0 - distance
    return projected


def _resolve_knowledge_hits(
    session: Session,
    campaign_id: str,
    viewer: Viewer,
    member: Member,
    hits: list[tuple[Embedding, float]],
    *,
    for_context: bool = False,
) -> list[dict[str, Any]]:
    """Resolve every candidate from live sources, ignoring cached audience copies."""
    results = []
    seen = set()
    for embedding, distance in hits:
        kind, source_id = embedding.embeddable_kind, embedding.embeddable_id
        identity = ("event" if kind == "transcript" else kind, source_id)
        if identity in seen:
            continue
        resolved = None
        if kind == "entity":
            resolved = _resolve_entity_hit(
                session, campaign_id, viewer, source_id, distance
            )
            if resolved is not None:
                resolved["type"] = "entity"
                resolved["source"] = {"entity_id": source_id}
        elif kind == "chunk":
            resolved = _resolve_chunk_hit(session, source_id, distance)
            if resolved is not None:
                resolved["type"] = "chunk"
                resolved["source"] = {
                    "book_id": resolved["book_id"],
                    "chunk_id": source_id,
                }
        elif kind == "note":
            note = session.get(Note, source_id)
            if (
                note is not None
                and note.campaign_id == campaign_id
                and can_see_note(viewer, member, note)
            ):
                resolved = {
                    "type": "note",
                    "id": note.id,
                    "title": note.title,
                    "preview": note.markdown[:_CHUNK_PREVIEW_LEN],
                    "score": 1.0 - distance,
                    "source": {"note_id": note.id},
                }
        elif kind == "fact":
            from grimoire.character_facts import project_fact

            fact = session.get(CharacterFact, source_id, populate_existing=True)
            if (
                fact is not None
                and fact.campaign_id == campaign_id
                and fact.status
                in (("active",) if for_context else ("active", "disputed"))
                and viewer is not None
                and (
                    (fact.viewer_key == "party" and fact.player_character_id is None)
                    or viewer == "dm"
                    or (
                        viewer is not None
                        and fact.player_character_id == viewer
                        and fact.viewer_key == viewer
                    )
                )
            ):
                resolved = {
                    **project_fact(fact, viewer, member),
                    "type": "fact",
                    "id": fact.id,
                    "status": fact.status,
                    "preview": fact.statement[:_CHUNK_PREVIEW_LEN],
                    "score": 1.0 - distance,
                    "source": {"fact_id": fact.id},
                }
        elif kind in ("event", "transcript"):
            event = session.get(SessionEvent, source_id)
            if (
                event is not None
                and event.campaign_id == campaign_id
                and can_see(viewer, member, event)
                and event_embedding_kind(event) == kind
            ):
                # This uses the feed's live reveal_items projection, drops
                # recognition-only items and renders partial snapshots safely.
                # Non-DM viewers get the opaque voice ref, mirroring the feed
                # and journal projections, so a raw speaker UUID never reaches
                # a preview.
                body = event.body
                if viewer != "dm" and body and isinstance(body.get("speaker_key"), str):
                    body = {
                        **body,
                        "speaker_key": speaker_ref(
                            event.campaign_id, body["speaker_key"]
                        ),
                    }
                    event = event.model_copy(update={"body": body})
                preview = event_text(event)
                if preview:
                    resolved = {
                        "type": "event",
                        "id": event.id,
                        "session_id": event.session_id,
                        "seq": event.seq,
                        "kind": event.kind,
                        "preview": preview[:_CHUNK_PREVIEW_LEN],
                        "score": 1.0 - distance,
                        "source": {"session_id": event.session_id, "seq": event.seq},
                    }
        if resolved is not None:
            seen.add(identity)
            results.append(resolved)
    return results


def _like_pattern(q: str) -> str:
    escaped = q.replace("\\", "\\\\").replace("%", "\\%").replace("_", "\\_")
    return f"%{escaped.lower()}%"


def _lexical_search_knowledge(
    session: Session,
    campaign_id: str,
    viewer: Viewer,
    member: Member,
    q: str,
    k: int,
    *,
    for_context: bool = False,
) -> list[dict[str, Any]]:
    """What the caller may see and holds ``q`` as it is written, names first."""
    from grimoire.character_facts import project_fact, visible_facts_predicate

    needle = q.casefold()
    pattern = _like_pattern(q)
    results: list[dict[str, Any]] = []
    per_kind_limit = max(k * 2, 20)

    # 1. Visible entities (matching name). The DM gets one row for each grant, so
    # the limit counts entities.
    named = visible_entities_query(campaign_id, viewer).where(
        func.lower(Entity.name).like(pattern, escape="\\")
    )
    closest_first = closest_name_first(q)
    closest = (
        named.with_only_columns(Entity.id)
        .group_by(Entity.id)
        .order_by(*closest_first)
        .limit(per_kind_limit)
        .correlate(None)
    )
    entity_rows = session.exec(
        named.where(Entity.id.in_(closest)).order_by(*closest_first)
    ).all()
    if viewer == "dm":
        grouped: dict[str, list[tuple[Entity, Any]]] = {}
        order: list[str] = []
        for entity, grant in entity_rows:
            if entity.id not in grouped:
                order.append(entity.id)
                grouped[entity.id] = []
            grouped[entity.id].append((entity, grant))
        for entity_id in order:
            rows = grouped[entity_id]
            entity = rows[0][0]
            projected = project_entity(
                entity, None, rows[0][1], viewer, context="lookup"
            )
            if projected is None:
                continue
            projected.pop("grant", None)
            projected["grants"] = [
                {
                    "player_character_id": grant.player_character_id,
                    "grant_scope": grant.grant_scope,
                    "revealed_details": grant.revealed_details,
                }
                for _, grant in rows
                if grant is not None
            ]
            score = 1.0 if entity.name.casefold() == needle else 0.92
            projected["kind"] = "entity"
            projected["type"] = "entity"
            projected["score"] = score
            projected["source"] = {"entity_id": entity.id}
            results.append(projected)
    else:
        for entity, grant in entity_rows:
            projected = project_entity(entity, None, grant, viewer, context="lookup")
            if projected is None:
                continue
            score = 1.0 if entity.name.casefold() == needle else 0.92
            projected["kind"] = "entity"
            projected["type"] = "entity"
            projected["score"] = score
            projected["source"] = {"entity_id": entity.id}
            results.append(projected)

    # 2. Visible notes
    note_rows = session.exec(
        select(Note)
        .where(
            Note.campaign_id == campaign_id,
            note_predicate(Note, viewer, member),
            or_(
                func.lower(Note.title).like(pattern, escape="\\"),
                func.lower(Note.markdown).like(pattern, escape="\\"),
            ),
        )
        .order_by(Note.updated_at.desc(), Note.id)
        .limit(per_kind_limit)
    ).all()
    for note in note_rows:
        score = 0.88 if needle in note.title.casefold() else 0.84
        results.append(
            {
                "type": "note",
                "id": note.id,
                "title": note.title,
                "preview": note.markdown[:_CHUNK_PREVIEW_LEN],
                "score": score,
                "source": {"note_id": note.id},
            }
        )

    # 3. Visible facts
    fact_statuses = ("active",) if for_context else ("active", "disputed")
    if viewer is not None:
        fact_rows = session.exec(
            select(CharacterFact)
            .where(
                visible_facts_predicate(campaign_id, viewer),
                CharacterFact.status.in_(fact_statuses),
                func.lower(CharacterFact.statement).like(pattern, escape="\\"),
            )
            .order_by(CharacterFact.created_at.desc(), CharacterFact.id)
            .limit(per_kind_limit)
        ).all()
        for fact in fact_rows:
            results.append(
                {
                    **project_fact(fact, viewer, member),
                    "type": "fact",
                    "id": fact.id,
                    "status": fact.status,
                    "preview": fact.statement[:_CHUNK_PREVIEW_LEN],
                    "score": 0.82,
                    "source": {"fact_id": fact.id},
                }
            )

    # 4. Visible session events (filtered through live event_text projection).
    # The text to match exists only after the projection, so SQL cannot select
    # the matches: read pages until the hits are full or no event is left.
    event_rows = session.exec(
        select(SessionEvent)
        .where(
            SessionEvent.campaign_id == campaign_id,
            SessionEvent.retracted_at.is_(None),
            SessionEvent.kind.in_(EVENT_KINDS),
            audience_predicate(SessionEvent, viewer, member),
        )
        .order_by(SessionEvent.created_at.desc(), SessionEvent.seq.desc())
        .execution_options(yield_per=_EVENT_PAGE)
    )
    event_hits = 0
    for event in event_rows:
        if event_hits >= per_kind_limit:
            break
        if not can_see(viewer, member, event):
            continue
        body = event.body
        projected_event = event
        if viewer != "dm" and body and isinstance(body.get("speaker_key"), str):
            body = {
                **body,
                "speaker_key": speaker_ref(event.campaign_id, body["speaker_key"]),
            }
            projected_event = event.model_copy(update={"body": body})
        preview = event_text(projected_event)
        if not preview or needle not in preview.casefold():
            continue
        event_hits += 1
        results.append(
            {
                "type": "event",
                "id": event.id,
                "session_id": event.session_id,
                "seq": event.seq,
                "kind": event.kind,
                "preview": preview[:_CHUNK_PREVIEW_LEN],
                "score": 0.78,
                "source": {"session_id": event.session_id, "seq": event.seq},
            }
        )
    event_rows.close()

    # 5. Global corpus chunks
    chunk_rows = session.exec(
        select(KnowledgeChunk)
        .where(
            or_(
                func.lower(KnowledgeChunk.content).like(pattern, escape="\\"),
                func.lower(KnowledgeChunk.section_path).like(pattern, escape="\\"),
            )
        )
        .order_by(KnowledgeChunk.book_id, KnowledgeChunk.seq)
        .limit(per_kind_limit)
    ).all()
    book_ids = {chunk.book_id for chunk in chunk_rows}
    books_by_id = (
        {
            book.id: book.display_name
            for book in session.exec(select(Book).where(Book.id.in_(book_ids))).all()
        }
        if book_ids
        else {}
    )
    for chunk in chunk_rows:
        results.append(
            {
                "kind": "chunk",
                "type": "chunk",
                "id": chunk.id,
                "book_id": chunk.book_id,
                "display_name": books_by_id.get(chunk.book_id, chunk.book_id),
                "section_path": chunk.section_path,
                "preview": chunk.content[:_CHUNK_PREVIEW_LEN],
                "score": 0.70,
                "source": {"book_id": chunk.book_id, "chunk_id": chunk.id},
            }
        )

    results.sort(key=lambda item: item["score"], reverse=True)
    names = [hit for hit in results if hit["type"] == "entity"]
    own = [hit for hit in results if hit["type"] not in ("entity", "chunk")]
    pages = [hit for hit in results if hit["type"] == "chunk"]
    # A common word can be in more names than the page holds.
    names = names[: max(k - min(len(own), _OWN_PLACES), (k + 1) // 2)]
    return [*names, *own, *pages][:k]


def _embed(embed_client: _Embedder, q: str) -> list[float]:
    """The vector of ``q``, or an error within the time limit of the client.

    A DNS lookup runs in a thread, and nothing can stop it. ``asyncio.run`` waits
    for that thread too, so a lookup that hangs would hold the search.
    """
    loop = asyncio.new_event_loop()
    try:
        return loop.run_until_complete(embed_client.embed(q))
    finally:
        loop.close()


def search_knowledge(
    session: Session,
    embed_client: _Embedder,
    campaign_id: str,
    viewer: Viewer,
    member: Member,
    q: str,
    k: int = 10,
    *,
    for_context: bool = False,
) -> list[dict[str, Any]]:
    """Search visible corpus and play knowledge, with a live-source re-check.

    A name comes first, then what the members wrote, if it holds ``q`` as it is
    written. The rows near ``q`` in meaning follow, and then the other pages of the
    books that hold it: a page can hold a common word and not be about it.

    The near rows need the embedder. When EMBEDDING_URL is unset (empty
    ``base_url``), or the embedder gives no vector, the written ones are the answer.
    """
    q = q.strip()
    if not q:
        return []
    written = _lexical_search_knowledge(
        session, campaign_id, viewer, member, q, k, for_context=for_context
    )
    first = [hit for hit in written if hit["type"] != "chunk"]
    base_url = getattr(embed_client, "base_url", None)
    if len(first) >= k or (isinstance(base_url, str) and not base_url.strip()):
        return written
    # The embedder can take seconds. Another request can use the connection then.
    session.rollback()
    try:
        query_vector = _embed(embed_client, q)
    except (httpx.HTTPError, TimeoutError, ValueError) as exc:
        # The query is private, and an error can quote it.
        logger.warning("Search without the embedder: %s", type(exc).__name__)
        return written
    candidates = knn_embeddings(
        session,
        query_vector,
        ("entity", "chunk", "note", "event", "transcript", "fact"),
        k * OVERFETCH_FACTOR,
        model=getattr(embed_client, "model", None),
        where=play_embedding_predicate(campaign_id, viewer, member),
    )
    near = _resolve_knowledge_hits(
        session, campaign_id, viewer, member, candidates, for_context=for_context
    )
    near.sort(key=lambda item: item["score"], reverse=True)
    hits: dict[str, dict[str, Any]] = {}
    for hit in (*first, *near, *written):
        hits.setdefault(hit["id"], hit)
    return list(hits.values())[:k]
