"""The book corpus explorer of the signed-in friends app.

Every route here needs a verified Grimoire identity (the friends sign-in
admits only known people). Joe decided on 2026-12-06 that the friends app
needs no book-licence checks: it is a private page for friends only
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1860#comment-29058)). So
entity prose, mention text, chunk text and scans come back in full here,
whatever ``book.copyrighted_content`` says. The corpus app
(``grimoire.router_public``) keeps its Turnstile and licence gates for
anonymous readers.

The routes read the shared corpus only: every entity is ``is_global``, as on
the corpus app, so no campaign's private entities show. They read through
``grimoire.db.get_corpus_session``, a read-only session.
"""

from __future__ import annotations

import logging
from typing import Any, Literal
from uuid import UUID

from fastapi import APIRouter, Depends, HTTPException, Query, Response
from pydantic import BaseModel, ConfigDict, Field
from sqlmodel import Session

from grimoire import explore, images, library, public
from grimoire.access import get_authenticated_email
from grimoire.db import get_corpus_session, get_session
from grimoire.models import EntityType, KnowledgeChunk

logger = logging.getLogger(__name__)

PREFIX = "/api/grimoire/corpus"
NO_STORE = {"Cache-Control": "private, no-store"}


def _no_store(response: Response) -> None:
    response.headers["Cache-Control"] = NO_STORE["Cache-Control"]


router = APIRouter(
    prefix=PREFIX,
    tags=["grimoire-corpus-friends"],
    dependencies=[Depends(get_authenticated_email), Depends(_no_store)],
)


def image_url(chunk_id: str) -> str:
    return f"{PREFIX}/chunks/{chunk_id}/image"


# --- Response models -------------------------------------------------------


class _Model(BaseModel):
    model_config = ConfigDict(extra="ignore")


class CorpusBook(_Model):
    book_id: str
    display_name: str
    chunk_count: int
    image_count: int
    entity_count: int
    cover_chunk_id: str | None = None


class CorpusSection(_Model):
    section_path: str
    title: str
    depth: int
    parent_path: str | None = None
    chunk_count: int
    first_chunk_id: str


class CorpusAdventure(_Model):
    id: str
    book_id: str
    book_display_name: str | None = None
    name: str
    seq: int
    summary: str | None = None
    level_range: str | None = None
    entity_count: int = 0


class EntityRef(_Model):
    id: str
    name: str
    entity_type: str


class AdventureEntity(EntityRef):
    category: str | None = None


class CorpusAdventureDetail(CorpusAdventure):
    entities: list[AdventureEntity]


class CorpusBookDetail(_Model):
    book: CorpusBook
    sections: list[CorpusSection]
    adventures: list[CorpusAdventure]


class CorpusEntityRow(EntityRef):
    size: str | None = None
    cr: float | None = None
    level: int | None = None
    school: str | None = None


class CorpusEntityPage(_Model):
    items: list[CorpusEntityRow]
    total: int
    next_cursor: str | None = None


class CorpusEntity(EntityRef):
    source_type: str | None = None
    source_book: str | None = None
    image_chunk_id: str | None = None
    # The typed detail columns of the entity's type: stats, labels and prose.
    details: dict[str, Any] = Field(default_factory=dict)


class CorpusMention(_Model):
    chunk_id: str
    book_id: str
    section_path: str | None = None
    mention_text: str | None = None
    preview: str | None = None


class CorpusRelationship(_Model):
    direction: Literal["in", "out"]
    rel_type: str
    entity: EntityRef


class GraphNode(EntityRef):
    category: str | None = None
    temporality: str | None = None


class GraphEdge(_Model):
    model_config = ConfigDict(populate_by_name=True)

    source: str = Field(alias="from")
    target: str = Field(alias="to")
    rel_type: str


class CorpusGraph(_Model):
    nodes: list[GraphNode]
    edges: list[GraphEdge]
    # Entities in the slice; the graph shows at most the best-connected few.
    total: int


class ChunkEntity(EntityRef):
    mention_text: str | None = None


class CorpusChunk(_Model):
    id: str
    book_id: str
    content: str
    section_path: str | None = None
    seq: int | None = None
    chunk_count: int
    image_url: str | None = None
    prev_id: str | None = None
    next_id: str | None = None
    entities: list[ChunkEntity]


class CorpusLoreHit(_Model):
    chunk_id: str
    book_id: str
    display_name: str
    section_path: str | None = None
    preview: str | None = None


class CorpusSearch(_Model):
    entities: list[EntityRef]
    lore: list[CorpusLoreHit]


# --- Routes ----------------------------------------------------------------


def _book_names(session: Session) -> dict[str, CorpusBook]:
    return {row["book_id"]: CorpusBook(**row) for row in library.list_books(session)}


@router.get("/books")
def list_books(session: Session = Depends(get_corpus_session)) -> list[CorpusBook]:
    """Every book of the corpus, by display name."""
    return [CorpusBook(**row) for row in library.list_books(session)]


@router.get("/books/{book_id}")
def get_book(
    book_id: str, session: Session = Depends(get_corpus_session)
) -> CorpusBookDetail:
    """One book: its sections in reading order and its adventures."""
    book = _book_names(session).get(book_id)
    if book is None:
        raise HTTPException(404, "book not found")
    return CorpusBookDetail(
        book=book,
        sections=[
            CorpusSection(**row) for row in library.list_sections(session, book_id)
        ],
        adventures=[
            CorpusAdventure(**row, book_id=book_id, book_display_name=book.display_name)
            for row in library.list_adventures(session, book_id)
        ],
    )


@router.get("/adventures")
def list_adventures(
    session: Session = Depends(get_corpus_session),
) -> list[CorpusAdventure]:
    """Every adventure, by book then reading order."""
    return [CorpusAdventure(**row) for row in library.list_all_adventures(session)]


def _require_pg_uuid(session: Session, value: str, detail: str) -> None:
    """Reject non-UUID identifiers before PostgreSQL raises 22P02 DataError."""
    if session.get_bind().dialect.name != "postgresql":
        return
    try:
        UUID(value)
    except ValueError as exc:
        raise HTTPException(404, detail) from exc


@router.get("/adventures/{adventure_id}")
def get_adventure(
    adventure_id: str, session: Session = Depends(get_corpus_session)
) -> CorpusAdventureDetail:
    """One adventure and the shared entities its chunks mention."""
    _require_pg_uuid(session, adventure_id, "adventure not found")
    adventure = public.adventure_entities_public(session, adventure_id)
    if adventure is None:
        raise HTTPException(404, "adventure not found")
    return CorpusAdventureDetail(**adventure, entity_count=len(adventure["entities"]))


@router.get("/entities")
def list_entities(
    entity_type: EntityType | None = Query(default=None, alias="type"),
    q: str | None = Query(default=None, max_length=200),
    limit: int = Query(
        default=public.DEFAULT_ENTITY_PAGE, ge=1, le=public.MAX_ENTITY_PAGE
    ),
    cursor: str | None = Query(default=None, max_length=400),
    session: Session = Depends(get_corpus_session),
) -> CorpusEntityPage:
    """Shared entities: best connected first, or by name with a filter."""
    # Without a filter the list pages by offset, so the cursor is a number.
    offset_mode = q is None and entity_type is None
    if offset_mode and cursor is not None and not cursor.isdigit():
        raise HTTPException(422, "cursor is not valid")
    page = public.list_entities_public(
        session, entity_type=entity_type, q=q, limit=limit, cursor=cursor
    )
    return CorpusEntityPage(**page)


def _entity_or_404(session: Session, entity_id: str) -> dict[str, Any]:
    _require_pg_uuid(session, entity_id, "entity not found")
    entity = public.get_entity_public(session, entity_id, licence_gate=False)
    if entity is None:
        raise HTTPException(404, "entity not found")
    return entity


_ENTITY_KEYS = (frozenset(CorpusEntity.model_fields) - {"details"}) | {
    "is_global",
    "created_at",
    "text_withheld",
}


@router.get("/entities/{entity_id}")
def get_entity(
    entity_id: str, session: Session = Depends(get_corpus_session)
) -> CorpusEntity:
    """One shared entity with every typed detail, prose included."""
    entity = _entity_or_404(session, entity_id)
    details = {k: v for k, v in entity.items() if k not in _ENTITY_KEYS}
    base = {k: v for k, v in entity.items() if k != "details"}
    return CorpusEntity(**base, details=details)


@router.get("/entities/{entity_id}/mentions")
def list_entity_mentions(
    entity_id: str, session: Session = Depends(get_corpus_session)
) -> list[CorpusMention]:
    """The chunks that mention the entity, by book then reading order."""
    _entity_or_404(session, entity_id)
    return [
        CorpusMention(**row)
        for row in public.list_entity_mentions_public(
            session, entity_id, licence_gate=False
        )
    ]


@router.get("/entities/{entity_id}/relationships")
def list_entity_relationships(
    entity_id: str, session: Session = Depends(get_corpus_session)
) -> list[CorpusRelationship]:
    """Both directions of each edge to another shared entity."""
    _entity_or_404(session, entity_id)
    return [
        CorpusRelationship(**row)
        for row in public.list_relationships_public(session, entity_id)
    ]


_SCOPE = Query(default="everything", max_length=200)
_LENS = Query(default="world", max_length=40)


@router.get("/graph")
def scope_graph(
    scope: str = _SCOPE,
    lens: str = _LENS,
    limit: int = Query(
        default=explore.DEFAULT_SCOPE_NODES, ge=1, le=explore.MAX_SCOPE_NODES
    ),
    session: Session = Depends(get_corpus_session),
) -> CorpusGraph:
    """The best-connected entities of a scope and lens, with their edges."""
    return CorpusGraph(**explore.scope_subgraph(session, scope, lens, limit))


@router.get("/graph/ego")
def ego_graph(
    id: str = Query(max_length=64),
    scope: str = _SCOPE,
    lens: str = _LENS,
    session: Session = Depends(get_corpus_session),
) -> CorpusGraph:
    """An entity and its neighbours in the scope and lens."""
    _require_pg_uuid(session, id, "entity not found")
    graph = explore.ego_subgraph(session, id, scope, lens)
    return CorpusGraph(
        nodes=graph["nodes"], edges=graph["edges"], total=len(graph["nodes"])
    )


@router.get("/search")
def search(
    q: str = Query(min_length=1, max_length=200),
    session: Session = Depends(get_corpus_session),
) -> CorpusSearch:
    """Entity names and chunk text that contain ``q``."""
    return CorpusSearch(**public.search_public(session, q, licence_gate=False))


@router.get("/chunks/{chunk_id}")
def get_chunk(
    chunk_id: str, session: Session = Depends(get_corpus_session)
) -> CorpusChunk:
    """One chunk of a book with its neighbours and the entities on it."""
    _require_pg_uuid(session, chunk_id, "chunk not found")
    chunk = public.get_chunk_public(session, chunk_id)
    if chunk is None:
        raise HTTPException(404, "chunk not found")
    if chunk["image_url"]:
        chunk["image_url"] = image_url(chunk_id)
    return CorpusChunk(**chunk)


@router.get("/chunks/{chunk_id}/image")
def chunk_image(
    chunk_id: str,
    preset: Literal["display", "full"] = "display",
    session: Session = Depends(get_corpus_session),
    sign_in: Session = Depends(get_session),
) -> Response:
    """A chunk's scan as WebP from the private bucket.

    The same storage path as the corpus app's handler, without its licence
    check. A text chunk or a refused key is 404, storage that does not answer
    is 503.
    """
    _require_pg_uuid(session, chunk_id, "image not found")
    row = session.get(KnowledgeChunk, chunk_id)
    key = images.corpus_key(row.image_ref) if row is not None else None
    if key is None:
        raise HTTPException(404, "image not found", headers=NO_STORE)
    # A render can take seconds: give both database connections back first. The
    # sign-in check read the user on the other one.
    session.rollback()
    sign_in.rollback()
    try:
        data = images.derivative(key, preset)
    except images.StorageUnavailable as exc:
        logger.warning("no image for %s", key, exc_info=True)
        raise HTTPException(503, "image storage unavailable", headers=NO_STORE) from exc
    if data is None:
        raise HTTPException(404, "image not found", headers=NO_STORE)
    return Response(data, media_type="image/webp", headers=NO_STORE)
