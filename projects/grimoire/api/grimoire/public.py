"""Public, no-grants read paths over the Grimoire corpus (Task 2).

The private read paths (router.py, library.py) all take a campaign + viewer
and route every visibility decision through visibility.visible_entities_query()
/ project_entity(), because a campaign's DM can scope a non-global entity down
to "partial" or "name_only" per player character. The public tier has no
campaign, no viewer, and no grants at all, so these functions skip the grant
join entirely rather than calling visible_entities_query() with a synthetic
"everything is global" viewer.

Skipping grants is NOT the same as exposing everything: the entity table mixes
the shared corpus (is_global = true) with campaign-private entities (is_global
= false, created in a session). The private tier gates those with
``is_global OR a grant exists``; the public tier has no grants, so every entity
query here filters to ``is_global`` and never returns a campaign-private
entity. Chunks, mentions, and relationships are likewise projected only through
is_global entities. This module is the only place that assumption lives, so a
future private-tier visibility change cannot silently leak into (or break) the
public surface.

Every function here is a plain sync helper over a Session (no FastAPI, no
async), mirroring library.py: the GET endpoints that call these run as sync
``def`` handlers so FastAPI's threadpool absorbs the blocking DB work.
"""

from __future__ import annotations

from typing import Any

from sqlalchemy import and_, func, or_, union_all
from sqlmodel import Session, select

from grimoire import library
from grimoire.library import (
    _PREVIEW_LEN,
    _adventure_chunk_join,
    _chunk_neighbours,
    _chunk_payload,
)
from grimoire.models import (
    ENTITY_DETAIL_MODELS,
    Adventure,
    Book,
    ChunkEntityMention,
    Entity,
    EntityCreature,
    EntitySpell,
    KnowledgeChunk,
    Relationship,
)
from grimoire.names import closest_name_first
from grimoire.visibility import _SPINE_FIELDS, _flatten_detail, _generic_detail

# Default and max page size for the paged entity list, matching the private
# entity list's bounds (router.list_entities's Query(..., ge=1, le=500)).
DEFAULT_ENTITY_PAGE = 100
MAX_ENTITY_PAGE = 500

# Public entity spine: the full spine minus created_in_session, a private
# game-session UUID that must never reach a public payload (the corpus is public,
# the session that created a homebrew entity is not).
_PUBLIC_SPINE_FIELDS = tuple(f for f in _SPINE_FIELDS if f != "created_in_session")

# Keyset cursor packs (name, id) so a page boundary landing inside a run of
# duplicate names (common in a D&D corpus) does not skip the remaining
# same-named rows. The unit separator never appears in a name or a uuid.
_CURSOR_SEP = "\x1f"


def _encode_cursor(entity: Entity) -> str:
    return f"{entity.name}{_CURSOR_SEP}{entity.id}"


def _decode_cursor(cursor: str) -> tuple[str, str]:
    name, _, ident = cursor.partition(_CURSOR_SEP)
    return name, ident


def _open_book_ids(session: Session, book_ids: set[str]) -> set[str]:
    """The subset of ``book_ids`` whose text may be served publicly.

    Batch form of ``not library.is_book_copyrighted``: only a book row with
    ``copyrighted_content`` explicitly False is open. A missing row or a NULL
    flag stays closed, so an unclassified upload never leaks text.
    """
    if not book_ids:
        return set()
    return set(
        session.exec(
            select(Book.id).where(
                Book.id.in_(book_ids), Book.copyrighted_content.is_(False)
            )
        ).all()
    )


def _public_preview(chunk: KnowledgeChunk, open_book_ids: set[str]) -> str | None:
    """Preview text for a search or mention result, or None for a chunk of a
    copyrighted book: the result still names the book and section, but
    carries none of the book's text (the same gate as the public Reader)."""
    if chunk.book_id not in open_book_ids:
        return None
    return chunk.content[:_PREVIEW_LEN]


# Typed detail columns that extraction fills with prose from the book, keyed
# by entity_type. Measured on the restored corpus (HOME-1843): a verbatim run
# of 100 characters or more from a copyrighted book's chunk is in 712 of 1,329
# long spell descriptions, 427 of 2,322 location descriptions and 34 of 593
# NPC descriptions. The other gated columns were not measured and are held to
# the same rule for what extraction puts in them: creature actions and traits
# are stat-block prose, spell components carries the book's material-component
# text, and NPC disposition is unconstrained free text. The typed columns that
# stay open are stats and short labels: creature size, creature_type, ac,
# hp_avg, cr, speed and ability_scores; spell level, school, casting_time,
# range, duration and classes; location location_type and region; NPC race and
# occupation.
_BOOK_TEXT_FIELDS: dict[str, tuple[str, ...]] = {
    "creature": ("actions", "traits"),
    "spell": ("description", "components"),
    "location": ("description",),
    "npc": ("description", "disposition"),
}


def _entity_text_is_open(session: Session, entity: Entity) -> bool:
    """Whether ``entity``'s extracted free text may be served publicly.

    The text is open only when the entity has at least one known source book
    and every source book is open (see _open_book_ids: a NULL flag or a
    missing book row is closed). The source books are the books of every chunk
    that mentions the entity, plus ``entity.source_book``. source_book alone
    is not enough: it names only the book whose chunk first created the
    entity, and extraction enriches the same row from later chunks of other
    books. An entity with no known source book stays closed.
    """
    book_ids = set(
        session.exec(
            select(KnowledgeChunk.book_id)
            .join(ChunkEntityMention, ChunkEntityMention.chunk_id == KnowledgeChunk.id)
            .where(ChunkEntityMention.entity_id == entity.id)
            .distinct()
        ).all()
    )
    if entity.source_book:
        book_ids.add(entity.source_book)
    return bool(book_ids) and _open_book_ids(session, book_ids) == book_ids


def _withhold_book_text(entity_type: str, detail: dict[str, Any]) -> bool:
    """Null the book-prose fields of a flattened typed detail, in place.

    The keys stay so the payload shape does not change. Returns True when a
    non-empty value was removed, so the caller can tell the client that text
    exists but the licence withholds it.
    """
    withheld = False
    for field in _BOOK_TEXT_FIELDS.get(entity_type, ()):
        if field in detail:
            withheld = withheld or bool(detail[field])
            detail[field] = None
    return withheld


def adventure_entities_public(
    session: Session, adventure_id: str
) -> dict[str, Any] | None:
    """One adventure with its is_global entity roster. None -> 404.

    library.adventure_entities builds the roster from every mention in the
    adventure's chunk range, with no visibility filter. This keeps only the
    is_global entities, so the public route never names a campaign-private
    entity mentioned in that range.
    """
    adventure = library.adventure_entities(session, adventure_id)
    if adventure is None:
        return None
    global_ids = set(
        session.exec(
            _adventure_chunk_join(
                select(Entity.id)
                .select_from(Adventure)
                .where(Adventure.id == adventure_id)
            )
            .join(ChunkEntityMention, ChunkEntityMention.chunk_id == KnowledgeChunk.id)
            .join(Entity, Entity.id == ChunkEntityMention.entity_id)
            .where(Entity.is_global)
            .distinct()
        ).all()
    )
    adventure["entities"] = [e for e in adventure["entities"] if e["id"] in global_ids]
    return adventure


def list_entity_mentions_public(
    session: Session, entity_id: str, *, licence_gate: bool = True
) -> list[dict[str, Any]]:
    """Chunks that mention ``entity_id``, book then reading order, with the
    preview and the mention_text withheld for copyrighted books (see
    _public_preview). mention_text is prose that extraction wrote from the
    chunk, so it follows the chunk's book, like the preview. ``text_withheld``
    is true on a row whose book is not open.

    Same row shape as library.list_entity_mentions. The caller confirms the
    entity is public (get_entity_public) before calling this.

    ``licence_gate=False`` treats every book as open. Only the signed-in
    friends explorer (grimoire.corpus_friends) passes it.
    """
    rows = session.exec(
        select(KnowledgeChunk, ChunkEntityMention.mention_text)
        .join(ChunkEntityMention, ChunkEntityMention.chunk_id == KnowledgeChunk.id)
        .where(ChunkEntityMention.entity_id == entity_id)
        .order_by(KnowledgeChunk.book_id, KnowledgeChunk.seq)
    ).all()
    book_ids = {chunk.book_id for chunk, _ in rows}
    open_book_ids = _open_book_ids(session, book_ids) if licence_gate else book_ids
    return [
        {
            "chunk_id": chunk.id,
            "book_id": chunk.book_id,
            "section_path": chunk.section_path,
            "mention_text": (mention_text if chunk.book_id in open_book_ids else None),
            "preview": _public_preview(chunk, open_book_ids),
            "text_withheld": chunk.book_id not in open_book_ids,
        }
        for chunk, mention_text in rows
    ]


def focus_entity_image_chunk_id(session: Session, entity_id: str) -> str | None:
    """Earliest chunk (by seq) that mentions ``entity_id`` and carries an
    image, for the entity detail card's illustration. None if the entity has
    no mention on an image chunk.

    One extra query per call, deliberately not batched: this is only ever
    called for a single focused entity (ego_subgraph's focus node, the entity
    detail payload), never for a list of neighbors, so the N+1 concern that
    drives the batched ``entity_cards`` helper does not apply here.
    """
    return session.exec(
        select(KnowledgeChunk.id)
        .join(ChunkEntityMention, ChunkEntityMention.chunk_id == KnowledgeChunk.id)
        .where(
            ChunkEntityMention.entity_id == entity_id,
            KnowledgeChunk.image_ref.is_not(None),
        )
        .order_by(KnowledgeChunk.seq, KnowledgeChunk.chunk_ref)
        .limit(1)
    ).first()


def get_chunk_public(session: Session, chunk_id: str) -> dict[str, Any] | None:
    """One chunk with full content, image URL, seq neighbours, and ALL
    on-page entity mentions, unprojected (no grants). Mirrors
    library.get_chunk, minus the campaign/viewer plumbing and the
    visible_entities_query() projection: the public tier has nothing to
    filter, so every mention on the chunk is returned as-is.

    Returns None if the chunk is missing (the router 404s).
    """
    chunk = session.get(KnowledgeChunk, chunk_id)
    if chunk is None:
        return None

    prev_id, next_id = _chunk_neighbours(session, chunk)

    mention_rows = session.exec(
        select(
            Entity.id, Entity.name, Entity.entity_type, ChunkEntityMention.mention_text
        )
        .join(ChunkEntityMention, ChunkEntityMention.entity_id == Entity.id)
        .where(ChunkEntityMention.chunk_id == chunk_id, Entity.is_global)
        .order_by(Entity.name)
    ).all()
    entities = [
        {
            "id": entity_id,
            "name": name,
            "entity_type": entity_type,
            "mention_text": mention_text,
        }
        for entity_id, name, entity_type, mention_text in mention_rows
    ]

    return _chunk_payload(session, chunk, prev_id, next_id, entities)


def _secondary_fields(entity_type: str, detail_row: Any) -> dict[str, Any]:
    """The entity list's secondary line: creature size/CR, spell level/school,
    location region. NPC has no list-view secondary fields in v1 (spine
    only); other entity types (faction, deity, item) have no detail table at
    all. ``list_entities_public`` only ever passes a location detail_row via
    the EXPLORE node projection (``entity_cards``); its own creature/spell-only
    batching leaves it None for locations, so this is a pure addition.
    """
    if detail_row is None:
        return {}
    if entity_type == "creature":
        return {"size": detail_row.size, "cr": detail_row.cr}
    if entity_type == "spell":
        return {"level": detail_row.level, "school": detail_row.school}
    if entity_type == "location":
        return {"region": detail_row.region}
    return {}


def _entity_card(entity: Entity, detail_row: Any | None) -> dict[str, Any]:
    """One EXPLORE graph node: the spine fields the canvas needs to draw and
    color a node (id, entity_type, name, category, temporality) plus the same
    secondary detail line the public entity list shows. Shared by
    grimoire.explore's subgraph/ego/path endpoints so "what does a node look
    like" lives in exactly one place instead of being re-derived per caller.
    """
    return {
        "id": entity.id,
        "entity_type": entity.entity_type,
        "name": entity.name,
        "category": entity.category,
        "temporality": entity.temporality,
        **_secondary_fields(entity.entity_type, detail_row),
    }


def entity_cards(session: Session, entities: list[Entity]) -> list[dict[str, Any]]:
    """Batch node projection for a set of entities (see _entity_card),
    without an N+1 detail-table query per entity: EXPLORE subgraphs can have
    hundreds of nodes, so detail rows are fetched once per entity_type
    present in the set (mirrors list_entities_public's creature/spell
    batching, generalized over every ENTITY_DETAIL_MODELS type).
    """
    ids_by_type: dict[str, list[str]] = {}
    for entity in entities:
        if entity.entity_type in ENTITY_DETAIL_MODELS:
            ids_by_type.setdefault(entity.entity_type, []).append(entity.id)

    detail_by_id: dict[str, Any] = {}
    for entity_type, ids in ids_by_type.items():
        model = ENTITY_DETAIL_MODELS[entity_type]
        for row in session.exec(select(model).where(model.entity_id.in_(ids))).all():
            detail_by_id[row.entity_id] = row

    return [_entity_card(entity, detail_by_id.get(entity.id)) for entity in entities]


def list_entities_public(
    session: Session,
    *,
    entity_type: str | None = None,
    q: str | None = None,
    limit: int = DEFAULT_ENTITY_PAGE,
    cursor: str | None = None,
) -> dict[str, Any]:
    """All entities, paginated, no grants.

    Default load (no ``q``, no ``entity_type``) orders by relationship DEGREE
    descending so the most-connected entities surface first, since that is the
    most useful entry point into the corpus. Degree is the number of edges
    touching an entity as either endpoint, computed by UNION ALL-ing the
    relationship table's from/to columns and grouping. This mode paginates by
    OFFSET (``cursor`` is a stringified integer offset), because a degree tie
    makes a keyset cursor on (degree, name, id) more trouble than it's worth at
    corpus scale.

    When a search (``q``) or type (``entity_type``) filter is active the order
    reverts to name, keyset-paginated on (name, id) (``cursor`` packs the
    (name, id) of the last row on the previous page): the filtered set is small
    and name order is what a searching user expects.

    Left-joins the typed detail table per entity_type (creature, spell) to add
    the secondary line the private list omits (it stays spine-only);
    location/npc have no secondary fields to add.
    """
    limit = max(1, min(limit, MAX_ENTITY_PAGE))
    # is_global: only the shared corpus is public; campaign-private entities
    # (is_global false) are never listed.
    degree_mode = q is None and entity_type is None

    if degree_mode:
        # An entity's degree = count of relationship rows where it is the
        # from- OR the to-endpoint. UNION ALL (not UNION) so both endpoints of
        # the same edge each count; a self-loop counts twice, matching "number
        # of edge endpoints touching this entity".
        endpoints = union_all(
            select(Relationship.from_entity_id.label("entity_id")),
            select(Relationship.to_entity_id.label("entity_id")),
        ).subquery()
        degrees = (
            select(
                endpoints.c.entity_id.label("entity_id"),
                func.count().label("degree"),
            )
            .group_by(endpoints.c.entity_id)
            .subquery()
        )
        # LEFT JOIN + coalesce so an entity with no edges sorts as degree 0
        # rather than dropping out of the list.
        degree_col = func.coalesce(degrees.c.degree, 0)
        offset = int(cursor) if cursor else 0
        query = (
            select(Entity)
            .outerjoin(degrees, degrees.c.entity_id == Entity.id)
            .where(Entity.is_global)
            .order_by(degree_col.desc(), Entity.name, Entity.id)
            .offset(offset)
            .limit(limit + 1)  # +1 to detect a following page without a 2nd query.
        )
        rows = session.exec(query).all()
        has_more = len(rows) > limit
        rows = rows[:limit]
        next_cursor = str(offset + limit) if has_more else None
    else:
        query = select(Entity).where(Entity.is_global).order_by(Entity.name, Entity.id)
        if entity_type is not None:
            query = query.where(Entity.entity_type == entity_type)
        if q:
            query = query.where(func.lower(Entity.name).contains(q.lower()))
        if cursor is not None:
            cur_name, cur_id = _decode_cursor(cursor)
            query = query.where(
                or_(
                    Entity.name > cur_name,
                    and_(Entity.name == cur_name, Entity.id > cur_id),
                )
            )
        # limit + 1 to detect whether another page follows without a second query.
        query = query.limit(limit + 1)
        rows = session.exec(query).all()
        has_more = len(rows) > limit
        rows = rows[:limit]
        next_cursor = _encode_cursor(rows[-1]) if has_more and rows else None

    creature_ids = [e.id for e in rows if e.entity_type == "creature"]
    spell_ids = [e.id for e in rows if e.entity_type == "spell"]
    creatures_by_id = (
        {
            row.entity_id: row
            for row in session.exec(
                select(EntityCreature).where(EntityCreature.entity_id.in_(creature_ids))
            ).all()
        }
        if creature_ids
        else {}
    )
    spells_by_id = (
        {
            row.entity_id: row
            for row in session.exec(
                select(EntitySpell).where(EntitySpell.entity_id.in_(spell_ids))
            ).all()
        }
        if spell_ids
        else {}
    )

    items = []
    for entity in rows:
        detail_row = creatures_by_id.get(entity.id) or spells_by_id.get(entity.id)
        items.append(
            {
                "id": entity.id,
                "name": entity.name,
                "entity_type": entity.entity_type,
                **_secondary_fields(entity.entity_type, detail_row),
            }
        )

    count_query = select(func.count()).select_from(Entity).where(Entity.is_global)
    if entity_type is not None:
        count_query = count_query.where(Entity.entity_type == entity_type)
    if q:
        count_query = count_query.where(func.lower(Entity.name).contains(q.lower()))
    total = session.exec(count_query).one()

    return {"items": items, "total": total, "next_cursor": next_cursor}


def get_entity_public(
    session: Session, entity_id: str, *, licence_gate: bool = True
) -> dict[str, Any] | None:
    """Full spine + typed detail, no grants. None -> 404 (the router raises).

    Reuses visibility._flatten_detail so the typed-column flattening logic
    (getattr over SQLAlchemy column introspection, not model_dump, to survive
    post-commit attribute expiry) lives in exactly one place.

    ``image_chunk_id`` is the earliest image-bearing chunk that mentions this
    entity (see focus_entity_image_chunk_id), for the detail card's
    illustration; null if the entity has no image mention. This is computed
    only for the single focused entity here, never for a list, so it stays a
    one-extra-query cost per detail fetch.

    The typed fields that hold book prose (_BOOK_TEXT_FIELDS) are null unless
    every source book of the entity is open (_entity_text_is_open).
    ``text_withheld`` is true when that gate removed a value. The generic
    ``entity.detail`` JSON is not in the public spine, so it is never served.
    ``licence_gate=False`` skips the gate. Only the signed-in friends explorer
    (grimoire.corpus_friends) passes it.
    """
    entity = session.get(Entity, entity_id)
    # A campaign-private entity (is_global false) is not public: treat it as
    # missing so a guessed id cannot fetch it.
    if entity is None or not entity.is_global:
        return None
    detail_model = ENTITY_DETAIL_MODELS.get(entity.entity_type)
    detail = session.get(detail_model, entity_id) if detail_model else None
    spine = {field: getattr(entity, field) for field in _PUBLIC_SPINE_FIELDS}
    typed = _flatten_detail(detail)
    if not licence_gate:
        # Signed-in friends explorer surfaces generic detail JSON for the 12
        # gameplay/mechanics types without dedicated detail tables.
        typed = {**typed, **_generic_detail(entity)}
    text_withheld = False
    if licence_gate and not _entity_text_is_open(session, entity):
        text_withheld = _withhold_book_text(entity.entity_type, typed)
    return {
        **spine,
        **typed,
        "text_withheld": text_withheld,
        "image_chunk_id": focus_entity_image_chunk_id(session, entity_id),
    }


def list_relationships_public(session: Session, entity_id: str) -> list[dict[str, Any]]:
    """Both directions of every relationship edge touching entity_id, no
    recognition dimming: every neighbor is a full spine (id, name, entity_type).

    Both the source entity and every neighbor must be is_global: a call for a
    campaign-private id returns nothing (so a guessed private id cannot reveal
    its edges), and any private neighbor is dropped from a public entity's list.
    """
    source = session.get(Entity, entity_id)
    if source is None or not source.is_global:
        return []
    outgoing = session.exec(
        select(Relationship).where(Relationship.from_entity_id == entity_id)
    ).all()
    incoming = session.exec(
        select(Relationship).where(Relationship.to_entity_id == entity_id)
    ).all()
    edges = [(rel, "out", rel.to_entity_id) for rel in outgoing] + [
        (rel, "in", rel.from_entity_id) for rel in incoming
    ]

    neighbor_ids = {neighbor_id for _, _, neighbor_id in edges}
    neighbors_by_id = (
        {
            e.id: e
            for e in session.exec(
                select(Entity).where(Entity.id.in_(neighbor_ids), Entity.is_global)
            ).all()
        }
        if neighbor_ids
        else {}
    )

    items: list[dict[str, Any]] = []
    for rel, direction, neighbor_id in edges:
        neighbor = neighbors_by_id.get(neighbor_id)
        if neighbor is None:
            # Dangling edge (neighbor row missing); skip rather than 500.
            continue
        items.append(
            {
                "direction": direction,
                "rel_type": rel.rel_type,
                "entity": {
                    "id": neighbor.id,
                    "name": neighbor.name,
                    "entity_type": neighbor.entity_type,
                },
            }
        )
    return items


def search_public(
    session: Session, q: str, *, licence_gate: bool = True
) -> dict[str, Any]:
    """Name + lore search over the whole corpus, no grants.

    Public search is name-only, not the private tier's vector/kNN search
    (search.search_knowledge): that path calls out to the embedding inference
    service via knowledge.api.get_embedding_client, and nothing in the public
    tier today (the public knowledge router included) reaches that service
    from the public network path. Rather than wire a new cross-tier
    dependency for this PR, entity hits are a case-insensitive name-contains
    match with the closest names first, and lore hits are a case-insensitive
    chunk-content-contains match, both capped to a small result count. A lore
    hit in a copyrighted book names the book and section but has a null preview
    (see _public_preview). See the plan's open question on this: promoting to
    real semantic search is a follow-up once the public tier's reachability to
    the embedding service is verified.
    """
    _MAX_HITS = 20
    needle = q.lower()

    entity_rows = session.exec(
        select(Entity)
        .where(func.lower(Entity.name).contains(needle), Entity.is_global)
        .order_by(*closest_name_first(q))
        .limit(_MAX_HITS)
    ).all()
    entities = [
        {"id": e.id, "name": e.name, "entity_type": e.entity_type} for e in entity_rows
    ]

    chunk_rows = session.exec(
        select(KnowledgeChunk)
        .where(func.lower(KnowledgeChunk.content).contains(needle))
        .order_by(KnowledgeChunk.book_id, KnowledgeChunk.seq)
        .limit(_MAX_HITS)
    ).all()
    book_ids = {c.book_id for c in chunk_rows}
    books_by_id = (
        {b.id: b for b in session.exec(select(Book).where(Book.id.in_(book_ids))).all()}
        if book_ids
        else {}
    )
    open_book_ids = (
        book_ids
        if not licence_gate
        else {
            book_id
            for book_id, book in books_by_id.items()
            if book.copyrighted_content is False
        }
    )
    lore = [
        {
            "chunk_id": c.id,
            "book_id": c.book_id,
            "display_name": (
                books_by_id[c.book_id].display_name
                if c.book_id in books_by_id
                else c.book_id
            ),
            "section_path": c.section_path,
            "preview": _public_preview(c, open_book_ids),
        }
        for c in chunk_rows
    ]

    return {"entities": entities, "lore": lore}
