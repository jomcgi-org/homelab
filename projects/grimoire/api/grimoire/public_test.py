"""Unit tests for grimoire/public.py: the no-campaign, no-grants read paths
backing the public Grimoire tier.

In-memory SQLite + SQLModel.metadata.create_all fixtures, mirroring the
schema-stripping pattern in library_test.py / entities_test.py. No FastAPI app
here (router_public_test.py covers the HTTP layer); these tests call the pure
functions directly.
"""

from __future__ import annotations

from types import SimpleNamespace

import pytest
from sqlalchemy import insert

from grimoire import public
from grimoire.models import (
    Book,
    ChunkEntityMention,
    Entity,
    EntityCreature,
    EntityLocation,
    EntityNpc,
    EntitySpell,
    KnowledgeChunk,
    Relationship,
)
from grimoire.sqlite_fixture import sqlite_session


@pytest.fixture(name="session")
def session_fixture():
    with sqlite_session() as session:
        yield session


def _chunk(
    session, *, book_id, chunk_ref, content, seq, section_path=None, image_ref=None
):
    row = KnowledgeChunk(
        book_id=book_id,
        chunk_ref=chunk_ref,
        content=content,
        section_path=section_path,
        image_ref=image_ref,
        seq=seq,
    )
    session.add(row)
    session.commit()
    session.refresh(row)
    return row


def seed_corpus(session):
    """One book, three chunks, a creature + spell + npc, one relationship."""
    session.add(Book(id="mm", display_name="Monster Manual"))
    c0 = _chunk(
        session,
        book_id="mm",
        chunk_ref="r0",
        content="Aboleths are ancient aberrations lurking in flooded caverns.",
        seq=0,
        section_path="Monsters/Aboleth",
    )
    c1 = _chunk(
        session,
        book_id="mm",
        chunk_ref="r1",
        content="Illustration caption: an aboleth lurking.",
        seq=1,
        section_path="Monsters/Aboleth",
        image_ref="sample-image.png",
    )
    c2 = _chunk(
        session,
        book_id="mm",
        chunk_ref="r2",
        content="Fireball is a classic evocation spell.",
        seq=2,
        section_path="Spells/Fireball",
    )

    aboleth = Entity(id="e-aboleth", entity_type="creature", name="Aboleth")
    fireball = Entity(id="e-fireball", entity_type="spell", name="Fireball")
    # A global npc with no relationships, for the npc-secondary and
    # no-relationships cases.
    volo = Entity(id="e-volo", entity_type="npc", name="Volo")
    # A campaign-private entity: is_global=False. The public tier must never
    # expose it (list, detail, search, chunk mentions, relationships).
    strahd = Entity(id="e-strahd", entity_type="npc", name="Strahd", is_global=False)
    session.add_all([aboleth, fireball, volo, strahd])
    session.commit()

    session.add(EntityCreature(entity_id="e-aboleth", size="Large", cr=7.0))
    session.add(EntitySpell(entity_id="e-fireball", level=3, school="evocation"))
    session.add(EntityNpc(entity_id="e-strahd", race="human", occupation="vampire"))
    session.add_all(
        [
            ChunkEntityMention(
                chunk_id=c0.id, entity_id="e-aboleth", mention_text="Aboleth"
            ),
            ChunkEntityMention(
                chunk_id=c1.id, entity_id="e-aboleth", mention_text="aboleth"
            ),
            ChunkEntityMention(
                chunk_id=c2.id, entity_id="e-fireball", mention_text="Fireball"
            ),
        ]
    )
    session.add_all(
        [
            # global -> global: the visible edge the direction test asserts.
            Relationship(
                from_entity_id="e-aboleth",
                to_entity_id="e-fireball",
                rel_type="summons",
            ),
            # non-global source -> global: must be filtered out of the public view.
            Relationship(
                from_entity_id="e-strahd",
                to_entity_id="e-aboleth",
                rel_type="allied_with",
            ),
        ]
    )
    session.commit()
    return SimpleNamespace(
        c0=c0,
        c1=c1,
        c2=c2,
        aboleth=aboleth,
        fireball=fireball,
        volo=volo,
        strahd=strahd,
    )


def seed_degree_corpus(session):
    """Three global npcs with distinct relationship degrees (Zeta=3, Mu=1,
    Alpha=0). Names are chosen so degree order (Zeta, Mu, Alpha) is the REVERSE
    of alphabetical order (Alpha, Mu, Zeta), so a degree-ordered list is
    distinguishable from a name-ordered one. Zeta's degree is padded with edges
    to two non-global neighbours, which never appear in the (is_global) list."""
    session.add_all(
        [
            Entity(id="e-zeta", entity_type="npc", name="Zeta"),
            Entity(id="e-mu", entity_type="npc", name="Mu"),
            Entity(id="e-alpha", entity_type="npc", name="Alpha"),
            Entity(id="e-nx", entity_type="npc", name="Nx", is_global=False),
            Entity(id="e-ny", entity_type="npc", name="Ny", is_global=False),
        ]
    )
    session.commit()
    session.add_all(
        [
            Relationship(
                from_entity_id="e-zeta", to_entity_id="e-mu", rel_type="knows"
            ),
            Relationship(
                from_entity_id="e-zeta", to_entity_id="e-nx", rel_type="knows"
            ),
            Relationship(
                from_entity_id="e-zeta", to_entity_id="e-ny", rel_type="knows"
            ),
        ]
    )
    session.commit()


class TestGetChunkPublic:
    def test_full_shape_no_grants(self, session):
        seed = seed_corpus(session)
        chunk = public.get_chunk_public(session, seed.c0.id)
        assert chunk["id"] == seed.c0.id
        assert chunk["book_id"] == "mm"
        assert chunk["seq"] == 0
        assert chunk["chunk_count"] == 3
        assert chunk["prev_id"] is None
        assert chunk["next_id"] == seed.c1.id
        assert chunk["image_url"] is None
        assert {e["name"] for e in chunk["entities"]} == {"Aboleth"}
        assert chunk["entities"][0]["mention_text"] == "Aboleth"

    def test_image_url_set(self, session):
        seed = seed_corpus(session)
        chunk = public.get_chunk_public(session, seed.c1.id)
        assert chunk["image_url"] == f"/api/grimoire/chunks/{seed.c1.id}/image"

    def test_missing_chunk_returns_none(self, session):
        seed_corpus(session)
        assert public.get_chunk_public(session, "nope") is None

    def test_non_global_mention_excluded(self, session):
        """A campaign-private entity (strahd, is_global=False) mentioned on a
        chunk must NOT appear in the public on-page chips."""
        seed = seed_corpus(session)
        session.add(
            ChunkEntityMention(
                chunk_id=seed.c0.id, entity_id="e-strahd", mention_text="Strahd"
            )
        )
        session.commit()
        chunk = public.get_chunk_public(session, seed.c0.id)
        assert {e["name"] for e in chunk["entities"]} == {"Aboleth"}


class TestListEntitiesPublic:
    def test_all_entities_no_type_filter(self, session):
        seed_corpus(session)
        body = public.list_entities_public(session)
        # Three global entities; strahd (is_global=False) is excluded.
        assert body["total"] == 3
        assert {item["name"] for item in body["items"]} == {
            "Aboleth",
            "Fireball",
            "Volo",
        }
        assert body["next_cursor"] is None

    def test_secondary_fields_by_type(self, session):
        seed_corpus(session)
        body = public.list_entities_public(session, entity_type="creature")
        assert body["total"] == 1
        aboleth = body["items"][0]
        assert aboleth["size"] == "Large"
        assert aboleth["cr"] == 7.0

        body = public.list_entities_public(session, entity_type="spell")
        fireball = body["items"][0]
        assert fireball["level"] == 3
        assert fireball["school"] == "evocation"

    def test_npc_has_no_secondary_fields(self, session):
        seed_corpus(session)
        body = public.list_entities_public(session, entity_type="npc")
        # Only the global npc (Volo); the non-global Strahd is excluded.
        assert {item["name"] for item in body["items"]} == {"Volo"}
        assert set(body["items"][0].keys()) == {"id", "name", "entity_type"}

    def test_excludes_non_global_entities(self, session):
        """A campaign-private entity (strahd, is_global=False) is never listed."""
        seed_corpus(session)
        body = public.list_entities_public(session, q="strahd")
        assert body["total"] == 0
        assert body["items"] == []

    def test_default_orders_by_degree_desc(self, session):
        """No q, no type filter -> most-connected first. Zeta (degree 3) leads,
        then Mu (1), then Alpha (0), the reverse of alphabetical order."""
        seed_degree_corpus(session)
        body = public.list_entities_public(session)
        assert body["total"] == 3
        assert [item["name"] for item in body["items"]] == ["Zeta", "Mu", "Alpha"]
        assert body["next_cursor"] is None

    def test_type_filter_reverts_to_name_order(self, session):
        """A type filter switches ordering back to alphabetical by name."""
        seed_degree_corpus(session)
        body = public.list_entities_public(session, entity_type="npc")
        assert [item["name"] for item in body["items"]] == ["Alpha", "Mu", "Zeta"]

    def test_search_reverts_to_name_order(self, session):
        """A search filter switches ordering back to alphabetical by name.
        'a' matches Alpha and Zeta (not Mu); degree order would be [Zeta, Alpha]
        but name order is [Alpha, Zeta]."""
        seed_degree_corpus(session)
        body = public.list_entities_public(session, q="a")
        assert [item["name"] for item in body["items"]] == ["Alpha", "Zeta"]

    def test_degree_mode_offset_pagination(self, session):
        """Degree mode paginates by a stringified integer offset cursor."""
        seed_degree_corpus(session)
        first = public.list_entities_public(session, limit=2)
        assert [item["name"] for item in first["items"]] == ["Zeta", "Mu"]
        assert first["next_cursor"] == "2"
        second = public.list_entities_public(
            session, limit=2, cursor=first["next_cursor"]
        )
        assert [item["name"] for item in second["items"]] == ["Alpha"]
        assert second["next_cursor"] is None

    def test_pagination(self, session):
        seed_corpus(session)
        first = public.list_entities_public(session, limit=1)
        assert len(first["items"]) == 1
        assert first["next_cursor"] is not None

        second = public.list_entities_public(
            session, limit=1, cursor=first["next_cursor"]
        )
        assert len(second["items"]) == 1
        assert second["items"][0]["name"] != first["items"][0]["name"]


class TestGetEntityPublic:
    def test_full_detail_no_grant(self, session):
        seed_corpus(session)
        entity = public.get_entity_public(session, "e-aboleth")
        assert entity["name"] == "Aboleth"
        assert entity["size"] == "Large"
        assert entity["cr"] == 7.0

    def test_created_in_session_not_in_payload(self, session):
        """The private game-session id must never ship in a public payload."""
        seed_corpus(session)
        entity = public.get_entity_public(session, "e-aboleth")
        assert "created_in_session" not in entity

    def test_non_global_entity_hidden(self, session):
        """A campaign-private entity (is_global=False) 404s: a guessed id cannot
        fetch it."""
        seed_corpus(session)
        assert public.get_entity_public(session, "e-strahd") is None

    def test_missing_entity_returns_none(self, session):
        seed_corpus(session)
        assert public.get_entity_public(session, "nope") is None

    def test_image_chunk_id_from_mentioned_image_chunk(self, session):
        """Aboleth is mentioned on c1, which carries an image_ref."""
        seed = seed_corpus(session)
        entity = public.get_entity_public(session, "e-aboleth")
        assert entity["image_chunk_id"] == seed.c1.id

    def test_image_chunk_id_none_without_image_mention(self, session):
        """Fireball is only mentioned on c2, a text chunk."""
        seed_corpus(session)
        entity = public.get_entity_public(session, "e-fireball")
        assert entity["image_chunk_id"] is None


class TestListRelationshipsPublic:
    def test_both_directions_no_dimming(self, session):
        seed_corpus(session)
        # Aboleth: outgoing summons -> Fireball is visible; the incoming edge from
        # the non-global Strahd is filtered out.
        rels = public.list_relationships_public(session, "e-aboleth")
        assert len(rels) == 1
        assert rels[0]["direction"] == "out"
        assert rels[0]["rel_type"] == "summons"
        assert rels[0]["entity"]["name"] == "Fireball"

        # Fireball sees the same edge from the other side.
        rels = public.list_relationships_public(session, "e-fireball")
        assert len(rels) == 1
        assert rels[0]["direction"] == "in"
        assert rels[0]["entity"]["name"] == "Aboleth"

    def test_non_global_neighbor_filtered(self, session):
        """A public entity does not surface an edge to a campaign-private
        neighbor (Aboleth's incoming edge from the non-global Strahd)."""
        seed_corpus(session)
        rels = public.list_relationships_public(session, "e-aboleth")
        assert all(r["entity"]["name"] != "Strahd" for r in rels)

    def test_non_global_source_returns_empty(self, session):
        """Relationships for a campaign-private id return nothing, so a guessed
        id cannot reveal its edges."""
        seed_corpus(session)
        assert public.list_relationships_public(session, "e-strahd") == []

    def test_no_relationships_returns_empty(self, session):
        seed_corpus(session)
        # Volo is a global entity with no edges.
        assert public.list_relationships_public(session, "e-volo") == []


class TestSearchPublic:
    def test_entity_name_hit(self, session):
        seed_corpus(session)
        body = public.search_public(session, "abol")
        assert {e["name"] for e in body["entities"]} == {"Aboleth"}

    def test_search_excludes_non_global(self, session):
        """Name search never returns a campaign-private entity."""
        seed_corpus(session)
        body = public.search_public(session, "strahd")
        assert body["entities"] == []

    def test_closest_names_lead_a_full_page_of_matches(self, session):
        """Twenty earlier names used to push the exact one off the page."""
        for i in range(20):
            session.add(Entity(entity_type="creature", name=f"Arctic Wolf {i:02d}"))
        for ident, name, is_global in (
            ("e-2", "Wolf", True),
            ("e-1", "wolf", True),
            ("e-3", "Wolf Spider", True),
            ("e-4", "Wolf", False),
        ):
            session.add(
                Entity(id=ident, entity_type="creature", name=name, is_global=is_global)
            )
        session.commit()

        entities = public.search_public(session, "WOLF")["entities"]

        assert len(entities) == 20
        assert {e["id"] for e in entities[:2]} == {"e-1", "e-2"}
        assert entities[2]["id"] == "e-3"
        assert [e["name"] for e in entities[3:]] == [
            f"Arctic Wolf {i:02d}" for i in range(17)
        ]

    def test_lore_content_hit(self, session):
        seed_corpus(session)
        body = public.search_public(session, "aberrations")
        assert len(body["lore"]) == 1
        assert body["lore"][0]["display_name"] == "Monster Manual"
        assert body["lore"][0]["book_id"] == "mm"
        # seed_corpus leaves the book at the copyrighted default: no text.
        assert body["lore"][0]["preview"] is None

    def test_lore_preview_only_for_open_book(self, session):
        session.add(
            Book(id="srd", display_name="Open Rules", copyrighted_content=False)
        )
        chunk = _chunk(
            session, book_id="srd", chunk_ref="r0", content="Open rules text.", seq=0
        )
        body = public.search_public(session, "rules text")
        assert body["lore"] == [
            {
                "chunk_id": chunk.id,
                "book_id": "srd",
                "display_name": "Open Rules",
                "section_path": None,
                "preview": "Open rules text.",
            }
        ]

    def test_no_hits_returns_empty_lists(self, session):
        seed_corpus(session)
        body = public.search_public(session, "xyzzy-no-match")
        assert body == {"entities": [], "lore": []}


class TestListEntityMentionsPublic:
    def test_copyrighted_book_has_no_preview(self, session):
        seed = seed_corpus(session)
        rows = public.list_entity_mentions_public(session, "e-aboleth")
        assert [m["chunk_id"] for m in rows] == [seed.c0.id, seed.c1.id]
        assert [m["mention_text"] for m in rows] == [None, None]
        assert [m["preview"] for m in rows] == [None, None]
        assert [m["text_withheld"] for m in rows] == [True, True]

    def test_open_book_keeps_preview(self, session):
        seed = seed_corpus(session)
        book = session.get(Book, "mm")
        book.copyrighted_content = False
        session.add(book)
        session.commit()
        rows = public.list_entity_mentions_public(session, "e-fireball")
        assert [m["preview"] for m in rows] == [seed.c2.content]
        assert [m["mention_text"] for m in rows] == ["Fireball"]
        assert [m["text_withheld"] for m in rows] == [False]


# Synthetic stand-ins for extracted prose. No book text.
_PROSE = "Synthetic prose that stands in for extracted book text."
_BLOCKS = {"Synthetic Strike": "Synthetic block text for one action."}
_COMPONENTS = "V, S, M (a synthetic pinch of invented dust)"
_DISPOSITION = "Synthetic free text about how this person treats strangers."


def _add_null_flag_book(session, book_id):
    """Insert a book row whose copyrighted_content is NULL.

    The model column is NOT NULL, but the gate must also hold on a restored
    dump that predates the constraint. Rebuild the empty SQLite table with a
    nullable column, then restore the model. Call before any other book row.
    """
    table = Book.__table__
    column = table.c.copyrighted_content
    connection = session.connection()
    table.drop(connection)
    column.nullable = True
    try:
        table.create(connection)
    finally:
        column.nullable = False
    session.execute(
        insert(table).values(id=book_id, display_name=book_id, copyrighted_content=None)
    )
    session.commit()


def _text_entity(session, entity_id, entity_type, *, books=(), source_book=None):
    """A global entity with typed prose, mentioned in one chunk per book."""
    session.add(
        Entity(
            id=entity_id,
            entity_type=entity_type,
            name=entity_id,
            source_book=source_book,
        )
    )
    session.commit()
    if entity_type == "spell":
        session.add(
            EntitySpell(
                entity_id=entity_id,
                level=3,
                school="evocation",
                components=_COMPONENTS,
                description=_PROSE,
            )
        )
    elif entity_type == "location":
        session.add(
            EntityLocation(entity_id=entity_id, region="Northlands", description=_PROSE)
        )
    elif entity_type == "npc":
        session.add(
            EntityNpc(
                entity_id=entity_id,
                occupation="smith",
                disposition=_DISPOSITION,
                description=_PROSE,
            )
        )
    elif entity_type == "creature":
        session.add(
            EntityCreature(
                entity_id=entity_id,
                size="Large",
                cr=7.0,
                ability_scores={"str": 21},
                actions=_BLOCKS,
                traits=_BLOCKS,
            )
        )
    session.commit()
    for book_id in books:
        chunk = _chunk(
            session,
            book_id=book_id,
            chunk_ref=f"{entity_id}-{book_id}",
            content="Synthetic chunk.",
            seq=0,
        )
        session.add(
            ChunkEntityMention(
                chunk_id=chunk.id, entity_id=entity_id, mention_text=entity_id
            )
        )
    session.commit()


def _seed_licence_books(session):
    """Two open books and one copyrighted book. "ghost" has no book row."""
    session.add_all(
        [
            Book(id="open-a", display_name="Open A", copyrighted_content=False),
            Book(id="open-b", display_name="Open B", copyrighted_content=False),
            Book(id="closed", display_name="Closed"),
        ]
    )
    session.commit()


class TestEntityTextGate:
    """Typed prose fields are served only when every source book is open."""

    @pytest.mark.parametrize(
        ("entity_type", "fields"),
        [
            ("spell", ("description", "components")),
            ("location", ("description",)),
            ("npc", ("description", "disposition")),
            ("creature", ("actions", "traits")),
        ],
    )
    def test_copyrighted_book_entity_has_no_prose(self, session, entity_type, fields):
        _seed_licence_books(session)
        _text_entity(session, "e-gated", entity_type, books=["closed"])
        entity = public.get_entity_public(session, "e-gated")
        for field in fields:
            assert field in entity
            assert entity[field] is None
        assert entity["text_withheld"] is True
        assert entity["name"] == "e-gated"

    def test_gated_entity_keeps_structured_fields(self, session):
        _seed_licence_books(session)
        _text_entity(session, "e-spell", "spell", books=["closed"])
        _text_entity(session, "e-creature", "creature", books=["closed"])
        _text_entity(session, "e-loc", "location", books=["closed"])
        _text_entity(session, "e-npc", "npc", books=["closed"])
        spell = public.get_entity_public(session, "e-spell")
        assert (spell["level"], spell["school"]) == (3, "evocation")
        creature = public.get_entity_public(session, "e-creature")
        assert (creature["size"], creature["cr"]) == ("Large", 7.0)
        assert creature["ability_scores"] == {"str": 21}
        assert public.get_entity_public(session, "e-loc")["region"] == "Northlands"
        assert public.get_entity_public(session, "e-npc")["occupation"] == "smith"

    def test_open_book_entity_is_unchanged(self, session):
        _seed_licence_books(session)
        _text_entity(session, "e-spell", "spell", books=["open-a", "open-b"])
        _text_entity(session, "e-creature", "creature", books=["open-a"])
        _text_entity(session, "e-npc", "npc", books=["open-b"])
        spell = public.get_entity_public(session, "e-spell")
        assert spell["description"] == _PROSE
        assert spell["components"] == _COMPONENTS
        assert spell["text_withheld"] is False
        npc = public.get_entity_public(session, "e-npc")
        assert npc["description"] == _PROSE
        assert npc["disposition"] == _DISPOSITION
        assert npc["text_withheld"] is False
        creature = public.get_entity_public(session, "e-creature")
        assert creature["actions"] == _BLOCKS
        assert creature["traits"] == _BLOCKS
        assert creature["text_withheld"] is False

    def test_null_flag_book_is_gated(self, session):
        _add_null_flag_book(session, "unflagged")
        _text_entity(session, "e-spell", "spell", books=["unflagged"])
        entity = public.get_entity_public(session, "e-spell")
        assert entity["description"] is None
        assert entity["text_withheld"] is True

    def test_missing_book_row_is_gated(self, session):
        _seed_licence_books(session)
        _text_entity(session, "e-npc", "npc", books=["ghost"])
        entity = public.get_entity_public(session, "e-npc")
        assert entity["description"] is None
        assert entity["text_withheld"] is True

    def test_open_and_copyrighted_books_together_are_gated(self, session):
        _seed_licence_books(session)
        _text_entity(session, "e-loc", "location", books=["open-a", "closed"])
        entity = public.get_entity_public(session, "e-loc")
        assert entity["description"] is None
        assert entity["text_withheld"] is True

    def test_copyrighted_source_book_gates_open_mentions(self, session):
        """source_book counts as a source even when no mention names it."""
        _seed_licence_books(session)
        _text_entity(
            session, "e-spell", "spell", books=["open-a"], source_book="closed"
        )
        assert public.get_entity_public(session, "e-spell")["description"] is None

    def test_open_source_book_without_mentions_is_open(self, session):
        _seed_licence_books(session)
        _text_entity(session, "e-spell", "spell", source_book="open-a")
        assert public.get_entity_public(session, "e-spell")["description"] == _PROSE

    def test_entity_without_a_source_book_is_gated(self, session):
        _seed_licence_books(session)
        _text_entity(session, "e-spell", "spell")
        entity = public.get_entity_public(session, "e-spell")
        assert entity["description"] is None
        assert entity["text_withheld"] is True

    def test_text_withheld_false_when_nothing_was_removed(self, session):
        """A gated entity with no prose and a type with no detail table."""
        _seed_licence_books(session)
        session.add_all(
            [
                Entity(id="e-bare", entity_type="spell", name="Bare"),
                Entity(
                    id="e-faction",
                    entity_type="faction",
                    name="Faction",
                    source_book="closed",
                    detail={"description": _PROSE},
                ),
            ]
        )
        session.commit()
        session.add(EntitySpell(entity_id="e-bare", level=1))
        session.commit()
        bare = public.get_entity_public(session, "e-bare")
        assert bare["description"] is None
        assert bare["text_withheld"] is False
        faction = public.get_entity_public(session, "e-faction")
        assert faction["text_withheld"] is False
        # The generic entity.detail JSON is not part of the public payload.
        assert "detail" not in faction
        assert _PROSE not in str(faction)
