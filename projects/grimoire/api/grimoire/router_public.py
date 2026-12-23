"""Corpus-global read routes. Reader and chunk handlers enforce book licensing."""

from __future__ import annotations

import logging
from typing import Any, Literal

from fastapi import APIRouter, Depends, HTTPException, Query, Response
from sqlmodel import Session

from grimoire import explore, images, library, public
from grimoire.admission import require_admission
from grimoire.db import get_session
from grimoire.models import EntityType, KnowledgeChunk

logger = logging.getLogger(__name__)

router = APIRouter(
    prefix="/api/grimoire",
    tags=["grimoire-public"],
    dependencies=[Depends(require_admission)],
)


# --- Library / corpus (book + section reads, corpus-global) --------------


@router.get("/books")
def list_books(session: Session = Depends(get_session)) -> list[dict[str, Any]]:
    """Per-book coverage rows for the public Library. See library.list_books."""
    return library.list_books(session)


@router.get("/books/{book_id}/sections")
def list_book_sections(
    book_id: str, session: Session = Depends(get_session)
) -> list[dict[str, Any]]:
    """Ordered section tree for one book (reading order, chunk counts)."""
    return library.list_sections(session, book_id)


@router.get("/books/{book_id}/read")
def read_book(
    book_id: str,
    cursor: str | None = Query(default=None),
    limit: int = Query(
        default=library.DEFAULT_READ_PAGE, ge=1, le=library.MAX_READ_PAGE
    ),
    session: Session = Depends(get_session),
) -> dict[str, Any]:
    """Seq-ordered page of full chunks for the continuous public reader
    (corpus-global; same shape as the private endpoint).

    Copyrighted books are Reader-locked: their verbatim text is never served
    on the public tier (only the transformative Entities/Chat/Explore
    surfaces are corpus-wide). See library.is_book_copyrighted."""
    if library.is_book_copyrighted(session, book_id):
        raise HTTPException(status_code=403, detail="book text is not public")
    return library.read_page(session, book_id, cursor=cursor, limit=limit)


@router.get("/adventures")
def list_adventures_all(
    session: Session = Depends(get_session),
) -> list[dict[str, Any]]:
    """All adventures across the corpus, for the EXPLORE gallery. See
    library.list_all_adventures."""
    return library.list_all_adventures(session)


@router.get("/books/{book_id}/adventures")
def list_adventures(
    book_id: str, session: Session = Depends(get_session)
) -> list[dict[str, Any]]:
    """Adventures in a book, seq-ordered, each with entity_count. Empty list
    for the vast majority of books, which have no adventure rows. See
    library.list_adventures."""
    return library.list_adventures(session, book_id)


@router.get("/adventures/{adventure_id}")
def get_adventure(
    adventure_id: str, session: Session = Depends(get_session)
) -> dict[str, Any]:
    """One adventure with its is_global entity roster, no grants. See
    public.adventure_entities_public."""
    adventure = public.adventure_entities_public(session, adventure_id)
    if adventure is None:
        raise HTTPException(status_code=404, detail="adventure not found")
    return adventure


# --- Chunk reader ----------------------------------------------------


@router.get("/chunks/{chunk_id}")
def get_chunk(chunk_id: str, session: Session = Depends(get_session)) -> dict[str, Any]:
    """One chunk with full content, image URL, seq neighbours, and every
    on-page entity mention, unfiltered (no campaign, no grants).

    Reader-locked for copyrighted books (see read_book): the book lookup here
    is an identity-map hit that get_chunk_public reuses, so it costs one PK
    fetch, not a second content query."""
    row = session.get(KnowledgeChunk, chunk_id)
    if row is None:
        raise HTTPException(status_code=404, detail="chunk not found")
    if library.is_book_copyrighted(session, row.book_id):
        raise HTTPException(status_code=403, detail="book text is not public")
    chunk = public.get_chunk_public(session, chunk_id)
    if chunk is None:
        raise HTTPException(status_code=404, detail="chunk not found")
    return chunk


@router.get("/entities")
def list_entities(
    entity_type: EntityType | None = Query(default=None, alias="type"),
    q: str | None = Query(default=None),
    limit: int = Query(
        default=public.DEFAULT_ENTITY_PAGE, ge=1, le=public.MAX_ENTITY_PAGE
    ),
    cursor: str | None = Query(default=None),
    session: Session = Depends(get_session),
) -> dict[str, Any]:
    """Paginated entity list, name-ordered, no grants. See
    public.list_entities_public for the pagination/secondary-field contract."""
    return public.list_entities_public(
        session, entity_type=entity_type, q=q, limit=limit, cursor=cursor
    )


@router.get("/entities/{entity_id}")
def get_entity(
    entity_id: str, session: Session = Depends(get_session)
) -> dict[str, Any]:
    """Full spine + typed detail for one entity, no grants.

    The prose fields (description, spell components, NPC disposition,
    creature actions and traits) are null with
    ``text_withheld`` true unless every source book of the entity is open;
    see public.get_entity_public."""
    entity = public.get_entity_public(session, entity_id)
    if entity is None:
        raise HTTPException(status_code=404, detail="entity not found")
    return entity


@router.get("/entities/{entity_id}/mentions")
def list_entity_mentions(
    entity_id: str, session: Session = Depends(get_session)
) -> list[dict[str, Any]]:
    """Chunks that mention this entity (the "Sources" list on entity detail).

    404s if the entity itself does not exist, matching get_entity's
    not-found semantics. The preview and mention_text are null for a
    chunk of a copyrighted book; see public.list_entity_mentions_public.
    """
    if public.get_entity_public(session, entity_id) is None:
        raise HTTPException(status_code=404, detail="entity not found")
    return public.list_entity_mentions_public(session, entity_id)


@router.get("/entities/{entity_id}/relationships")
def list_entity_relationships(
    entity_id: str, session: Session = Depends(get_session)
) -> list[dict[str, Any]]:
    """1-hop relationship edges from/to entity_id, no recognition dimming."""
    if public.get_entity_public(session, entity_id) is None:
        raise HTTPException(status_code=404, detail="entity not found")
    return public.list_relationships_public(session, entity_id)


# --- Search ---------------------------------------------------------


@router.get("/search")
def search(
    q: str = Query(min_length=1), session: Session = Depends(get_session)
) -> dict[str, Any]:
    """Name + lore search over the whole corpus, no grants.

    Name-only in this PR (not the private tier's vector search): see
    public.search_public's docstring for why (the embedding inference
    service is not reachable from the public tier's network path today).
    """
    return public.search_public(session, q)


# --- EXPLORE (corpus-graph canvas: subgraph, ego expansion, pathfinding) --


@router.get("/explore/ego")
def explore_ego(
    id: str = Query(...),
    scope: str = Query(default="everything"),
    lens: str = Query(default="world"),
    session: Session = Depends(get_session),
) -> dict[str, Any]:
    """Focus entity and its 1-hop public neighbors as nodes, edges and lens counts.

    Scope and lens filter the neighbors; the focus node is always kept.
    See explore.ego_subgraph.
    """
    return explore.ego_subgraph(session, id, scope, lens)


NO_STORE = {"Cache-Control": "private, no-store"}


@router.get("/chunks/{chunk_id}/image")
def chunk_image(
    chunk_id: str,
    preset: Literal["display", "full"] = "display",
    session: Session = Depends(get_session),
) -> Response:
    """Return a chunk's image as WebP from the private bucket.

    The checks run in this order: admission (router dependency), 404 for a
    missing chunk, 403 for a copyrighted or unclassified book, 404 for a text
    chunk or a refused ``image_ref``, then storage. A missing, oversized or
    unreadable object returns 404. Storage with no settings, or one that does
    not answer, returns 503. Every response says ``private, no-store``.
    """
    row = session.get(KnowledgeChunk, chunk_id)
    if row is None:
        raise HTTPException(404, "chunk not found", headers=NO_STORE)
    if library.is_book_copyrighted(session, row.book_id):
        raise HTTPException(403, "book image is not public", headers=NO_STORE)
    key = images.corpus_key(row.image_ref)
    # A render can take seconds: give the database connection back first.
    session.rollback()
    try:
        data = images.derivative(key, preset) if key else None
    except images.StorageUnavailable as exc:
        logger.warning("no image for %s", key, exc_info=True)
        raise HTTPException(503, "image storage unavailable", headers=NO_STORE) from exc
    if data is None:
        raise HTTPException(404, "image not found", headers=NO_STORE)
    return Response(data, media_type="image/webp", headers=NO_STORE)
