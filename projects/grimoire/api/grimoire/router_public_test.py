"""HTTP-level tests for grimoire/router_public.py: the public, no-campaign,
no-grants Grimoire API.

In-memory SQLite + a minimal FastAPI app mounting only the public router,
mirroring the pattern in library_test.py / entities_test.py, but there is no
``campaign``/``as`` query param anywhere here: every request is a bare path
(plus optional q/type/limit/cursor), matching the public contract.
"""

from __future__ import annotations

from datetime import datetime
from types import SimpleNamespace

import pytest
from fastapi import FastAPI
from fastapi.testclient import TestClient

from grimoire.admission import COOKIE, signed_expiry
from grimoire.db import get_session
from grimoire.explore import scope_entity_ids
from grimoire.models import (
    Adventure,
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
from grimoire.router_public import router
from grimoire.sqlite_fixture import sqlite_session


@pytest.fixture(name="session")
def session_fixture():
    with sqlite_session() as session:
        yield session


@pytest.fixture(name="client")
def client_fixture(session, monkeypatch):
    app = FastAPI()
    app.include_router(router)
    app.dependency_overrides[get_session] = lambda: session
    monkeypatch.setenv("GRIMOIRE_ADMISSION_KEY", "test-key")
    client = TestClient(app, base_url="https://testserver")
    client.cookies.set(COOKIE, signed_expiry(9999999999, "test-key"))
    yield client
    app.dependency_overrides.clear()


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
    # The reader-path tests (read/chunk/image) need an open-licensed book: the
    # public Reader endpoints 403 copyrighted books. Mark this fixture open so
    # those tests exercise the happy path; the gate itself is covered by
    # TestCopyrightGate below with a separate copyrighted book.
    session.add(Book(id="mm", display_name="Monster Manual", copyrighted_content=False))
    c0 = _chunk(
        session,
        book_id="mm",
        chunk_ref="r0",
        content="Aboleths are ancient aberrations.",
        seq=0,
        section_path="Monsters/Aboleth",
    )
    c1 = _chunk(
        session,
        book_id="mm",
        chunk_ref="r1",
        content="Illustration caption: an aboleth.",
        seq=1,
        section_path="Monsters/Aboleth",
        image_ref="sample-image.png",
    )

    aboleth = Entity(id="e-aboleth", entity_type="creature", name="Aboleth")
    fireball = Entity(id="e-fireball", entity_type="spell", name="Fireball")
    session.add_all([aboleth, fireball])
    session.commit()
    session.add(EntityCreature(entity_id="e-aboleth", size="Large", cr=7.0))
    session.add(EntitySpell(entity_id="e-fireball", level=3, school="evocation"))
    session.add(
        ChunkEntityMention(
            chunk_id=c0.id, entity_id="e-aboleth", mention_text="Aboleth"
        )
    )
    session.add(
        Relationship(
            from_entity_id="e-aboleth", to_entity_id="e-fireball", rel_type="knows"
        )
    )
    session.commit()
    return SimpleNamespace(c0=c0, c1=c1, aboleth=aboleth, fireball=fireball)


def seed_adventures(session):
    """One book, six chunks (seq 0..5), two adventures: adv1 spans seq 0-2,
    adv2 spans seq 3 to end of book (end_seq NULL). An entity mentioned in two
    chunks of adv1 (dedup check); another entity only in adv2."""
    session.add(Book(id="cm", display_name="Candlekeep Mysteries"))
    chunks = [
        _chunk(
            session,
            book_id="cm",
            chunk_ref=f"r{i}",
            content=f"chunk {i}",
            seq=i,
        )
        for i in range(6)
    ]

    fistandia = Entity(id="e-fistandia", entity_type="npc", name="Fistandia")
    raven = Entity(id="e-raven", entity_type="npc", name="Book of the Raven")
    session.add_all([fistandia, raven])
    session.commit()
    session.add_all(
        [
            ChunkEntityMention(chunk_id=chunks[0].id, entity_id="e-fistandia"),
            # Same entity mentioned again in a second chunk of the same
            # adventure: the roster must dedup to one row.
            ChunkEntityMention(chunk_id=chunks[1].id, entity_id="e-fistandia"),
            ChunkEntityMention(chunk_id=chunks[4].id, entity_id="e-raven"),
        ]
    )
    session.commit()

    adv1 = Adventure(
        book_id="cm",
        name="The Joy of Extradimensional Spaces",
        seq=1,
        summary="A wizard's tower folds in on itself.",
        level_range="1",
        start_seq=0,
        end_seq=2,
    )
    adv2 = Adventure(
        book_id="cm",
        name="Book of the Raven",
        seq=2,
        start_seq=3,
        end_seq=None,
    )
    session.add_all([adv1, adv2])
    session.commit()
    session.refresh(adv1)
    session.refresh(adv2)
    return SimpleNamespace(chunks=chunks, adv1=adv1, adv2=adv2)


def _seed_adventure(
    session,
    *,
    book_id: str,
    name: str,
    seq: int,
    start_seq: int,
    end_seq: int | None,
    entity_name: str,
    level_range: str | None = None,
):
    """One book with a single adventure spanning [start_seq, end_seq], a chunk
    inside that range, and one is_global entity mentioned in it (so
    entity_count == 1). Returns the new adventure's id. Used by the
    cross-book EXPLORE-gallery tests (list_all_adventures)."""
    session.add(Book(id=book_id, display_name=f"{book_id.upper()} Sourcebook"))
    chunk = _chunk(
        session,
        book_id=book_id,
        chunk_ref="r0",
        content=f"{entity_name} appears here.",
        seq=start_seq,
    )
    entity = Entity(entity_type="npc", name=entity_name, is_global=True)
    session.add(entity)
    session.commit()
    session.refresh(entity)
    session.add(
        ChunkEntityMention(
            chunk_id=chunk.id, entity_id=entity.id, mention_text=entity_name
        )
    )
    adventure = Adventure(
        book_id=book_id,
        name=name,
        seq=seq,
        level_range=level_range,
        start_seq=start_seq,
        end_seq=end_seq,
    )
    session.add(adventure)
    session.commit()
    session.refresh(adventure)
    return adventure.id


def test_list_all_adventures_across_books(client, session):
    # seed two books, each with one adventure and one in-range chunk+entity
    _seed_adventure(
        session,
        book_id="cos",
        name="Curse of Strahd",
        seq=0,
        start_seq=0,
        end_seq=100,
        entity_name="Strahd",
        level_range="1-10",
    )
    _seed_adventure(
        session,
        book_id="lmop",
        name="Lost Mine of Phandelver",
        seq=0,
        start_seq=0,
        end_seq=50,
        entity_name="Gundren",
        level_range="1-5",
    )
    body = client.get("/api/grimoire/adventures").json()
    names = {a["name"] for a in body}
    assert names == {"Curse of Strahd", "Lost Mine of Phandelver"}
    cos = next(a for a in body if a["name"] == "Curse of Strahd")
    assert cos["book_id"] == "cos"
    assert cos["book_display_name"]  # joined from book table
    assert cos["level_range"] == "1-10"
    assert cos["entity_count"] == 1


class TestAdventures:
    def test_list_ordered_with_entity_counts(self, session, client):
        seed_adventures(session)
        body = client.get("/api/grimoire/books/cm/adventures").json()
        assert [a["name"] for a in body] == [
            "The Joy of Extradimensional Spaces",
            "Book of the Raven",
        ]
        # Fistandia mentioned twice in adv1's chunks, but counted once.
        assert body[0]["entity_count"] == 1
        assert body[0]["start_seq"] == 0
        assert body[0]["end_seq"] == 2
        # adv2 has end_seq NULL and one entity mention within its range.
        assert body[1]["entity_count"] == 1
        assert body[1]["end_seq"] is None

    def test_list_empty_for_book_without_adventures(self, session, client):
        seed_corpus(session)
        body = client.get("/api/grimoire/books/mm/adventures").json()
        assert body == []

    def test_detail_roster_respects_seq_boundary_and_dedup(self, session, client):
        seed = seed_adventures(session)
        r = client.get(f"/api/grimoire/adventures/{seed.adv1.id}")
        assert r.status_code == 200
        body = r.json()
        assert body["name"] == "The Joy of Extradimensional Spaces"
        assert body["book_id"] == "cm"
        assert body["book_display_name"] == "Candlekeep Mysteries"
        # Fistandia appears once despite two mentions within the range.
        assert [e["name"] for e in body["entities"]] == ["Fistandia"]

    def test_detail_end_seq_null_extends_to_end_of_book(self, session, client):
        seed = seed_adventures(session)
        r = client.get(f"/api/grimoire/adventures/{seed.adv2.id}")
        assert r.status_code == 200
        body = r.json()
        # seq=4's mention (Book of the Raven) is captured even though end_seq
        # is NULL, i.e. no upper bound.
        assert [e["name"] for e in body["entities"]] == ["Book of the Raven"]

    def test_detail_404_missing_adventure(self, session, client):
        seed_adventures(session)
        r = client.get("/api/grimoire/adventures/nope")
        assert r.status_code == 404

    def test_detail_roster_excludes_non_global_entity(self, session, client):
        """A campaign-private entity (is_global=False) mentioned inside the
        adventure's chunk range must not appear in the public roster."""
        seed = seed_adventures(session)
        session.add(
            Entity(id="e-secret", entity_type="npc", name="Secret NPC", is_global=False)
        )
        session.commit()
        session.add(
            ChunkEntityMention(chunk_id=seed.chunks[0].id, entity_id="e-secret")
        )
        session.commit()
        r = client.get(f"/api/grimoire/adventures/{seed.adv1.id}")
        assert r.status_code == 200
        body = r.json()
        assert [e["name"] for e in body["entities"]] == ["Fistandia"]
        assert "Secret NPC" not in r.text


class TestBooksAndSections:
    def test_no_campaign_param_needed(self, session, client):
        seed_corpus(session)
        r = client.get("/api/grimoire/books")
        assert r.status_code == 200
        body = r.json()
        assert body[0]["book_id"] == "mm"
        assert body[0]["chunk_count"] == 2

    def test_sections(self, session, client):
        seed_corpus(session)
        r = client.get("/api/grimoire/books/mm/sections")
        assert r.status_code == 200
        sections = r.json()
        # section_hierarchy is unset on this fixture, so list_sections falls
        # back to splitting the raw section_path ("Monsters/Aboleth") into a
        # two-level breadcrumb: a "Monsters" chapter node, then its "Aboleth"
        # child, joined with " > " (the section_hierarchy separator).
        assert [s["section_path"] for s in sections] == [
            "Monsters",
            "Monsters > Aboleth",
        ]
        assert sections[1]["title"] == "Aboleth"
        assert sections[1]["depth"] == 1
        assert sections[1]["parent_path"] == "Monsters"
        assert sections[1]["raw_section_paths"] == ["Monsters/Aboleth"]

    def test_read_page_full_content(self, session, client):
        seed = seed_corpus(session)
        r = client.get("/api/grimoire/books/mm/read")
        assert r.status_code == 200
        page = r.json()
        assert page["items"][0]["id"] == seed.c0.id
        # Full content (the reader reconstructs the book), not a preview.
        assert page["items"][0]["content"] == seed.c0.content
        assert page["next_cursor"] is None

    def test_read_page_includes_global_entity_mentions(self, session, client):
        """Each item carries its is_global entity mentions (name, entity_type,
        mention_text), batched across the page rather than per chunk."""
        seed = seed_corpus(session)
        r = client.get("/api/grimoire/books/mm/read")
        assert r.status_code == 200
        page = r.json()
        c0_item = next(item for item in page["items"] if item["id"] == seed.c0.id)
        assert {e["name"] for e in c0_item["entities"]} == {"Aboleth"}
        assert c0_item["entities"][0]["entity_type"] == "creature"
        assert c0_item["entities"][0]["mention_text"] == "Aboleth"
        # A chunk with no mentions still gets an (empty) entities list.
        c1_item = next(item for item in page["items"] if item["id"] == seed.c1.id)
        assert c1_item["entities"] == []

    def test_read_page_excludes_non_global_entity_mentions(self, session, client):
        """A campaign-private entity (is_global=False) mentioned on a chunk
        must NOT appear in the public reader's per-chunk entities."""
        seed = seed_corpus(session)
        session.add(
            Entity(id="e-strahd", entity_type="npc", name="Strahd", is_global=False)
        )
        session.commit()
        session.add(
            ChunkEntityMention(
                chunk_id=seed.c0.id, entity_id="e-strahd", mention_text="Strahd"
            )
        )
        session.commit()
        r = client.get("/api/grimoire/books/mm/read")
        assert r.status_code == 200
        page = r.json()
        c0_item = next(item for item in page["items"] if item["id"] == seed.c0.id)
        assert {e["name"] for e in c0_item["entities"]} == {"Aboleth"}


class TestGetChunk:
    def test_no_campaign_or_as_required(self, session, client):
        seed = seed_corpus(session)
        r = client.get(f"/api/grimoire/chunks/{seed.c0.id}")
        assert r.status_code == 200
        body = r.json()
        assert body["book_id"] == "mm"
        assert body["seq"] == 0
        assert body["next_id"] == seed.c1.id
        assert {e["name"] for e in body["entities"]} == {"Aboleth"}
        # SQLite round-trips datetimes as naive; assert type, not tzinfo.
        assert isinstance(datetime.fromisoformat(body["created_at"]), datetime)

    def test_missing_chunk_404(self, session, client):
        seed_corpus(session)
        r = client.get("/api/grimoire/chunks/nope")
        assert r.status_code == 404


class TestCopyrightGate:
    """The public Reader (text + images) must refuse copyrighted books; only
    open-licensed books are readable in full. Entities/Chat/Explore stay
    corpus-wide and are unaffected (covered by the other classes)."""

    def _seed_copyrighted(self, session):
        # Default copyrighted_content=True: an unclassified book is copyrighted.
        session.add(Book(id="cos", display_name="Curse of Strahd"))
        text = _chunk(
            session, book_id="cos", chunk_ref="r0", content="Strahd broods.", seq=0
        )
        image = _chunk(
            session,
            book_id="cos",
            chunk_ref="r1",
            content="Castle Ravenloft, a map.",
            seq=1,
            image_ref="sample-image.png",
        )
        return SimpleNamespace(text=text, image=image)

    def test_read_page_403(self, session, client):
        self._seed_copyrighted(session)
        r = client.get("/api/grimoire/books/cos/read")
        assert r.status_code == 403

    def test_get_chunk_403(self, session, client):
        seed = self._seed_copyrighted(session)
        r = client.get(f"/api/grimoire/chunks/{seed.text.id}")
        assert (
            client.get(f"/api/grimoire/chunks/{seed.image.id}/image").status_code == 403
        )
        assert r.status_code == 403

    def test_missing_book_row_fails_closed(self, session, client):
        # A chunk whose book has no grimoire.book row (unclassified upload) must
        # be treated as copyrighted, never leaked.
        orphan = _chunk(
            session, book_id="ghost", chunk_ref="r0", content="unclassified", seq=0
        )
        assert client.get("/api/grimoire/books/ghost/read").status_code == 403
        assert client.get(f"/api/grimoire/chunks/{orphan.id}").status_code == 403

    def test_list_books_exposes_flag(self, session, client):
        # Open fixture (mm, copyrighted_content=False) + copyrighted (cos).
        seed_corpus(session)
        self._seed_copyrighted(session)
        rows = {b["book_id"]: b for b in client.get("/api/grimoire/books").json()}
        assert rows["mm"]["copyrighted_content"] is False
        assert rows["cos"]["copyrighted_content"] is True

    def _seed_mixed_mentions(self, session):
        """One global entity mentioned in an open book (mm), a copyrighted
        book (cos) and a chunk with no book row (ghost). Every chunk content
        holds the search needle "zorblax"."""
        session.add(
            Book(id="mm", display_name="Monster Manual", copyrighted_content=False)
        )
        session.add(Book(id="cos", display_name="Curse of Strahd"))
        open_chunk = _chunk(
            session,
            book_id="mm",
            chunk_ref="r0",
            content="Open text about zorblax.",
            seq=0,
            section_path="Monsters/Zorblax",
        )
        closed_chunk = _chunk(
            session,
            book_id="cos",
            chunk_ref="r0",
            content="Closed text about zorblax.",
            seq=0,
            section_path="Chapter 1",
        )
        orphan_chunk = _chunk(
            session,
            book_id="ghost",
            chunk_ref="r0",
            content="Unclassified text about zorblax.",
            seq=0,
        )
        session.add(Entity(id="e-zorblax", entity_type="creature", name="Zorblax"))
        session.commit()
        session.add_all(
            [
                ChunkEntityMention(
                    chunk_id=c.id, entity_id="e-zorblax", mention_text="zorblax"
                )
                for c in (open_chunk, closed_chunk, orphan_chunk)
            ]
        )
        session.commit()
        return SimpleNamespace(
            open=open_chunk, closed=closed_chunk, orphan=orphan_chunk
        )

    def test_mentions_withhold_copyrighted_preview(self, session, client):
        seed = self._seed_mixed_mentions(session)
        r = client.get("/api/grimoire/entities/e-zorblax/mentions")
        assert r.status_code == 200
        by_chunk = {m["chunk_id"]: m for m in r.json()}
        assert set(by_chunk) == {seed.open.id, seed.closed.id, seed.orphan.id}
        assert by_chunk[seed.open.id]["preview"] == "Open text about zorblax."
        # Copyrighted and unclassified books keep the source row (book,
        # section) but carry no text.
        assert by_chunk[seed.closed.id]["preview"] is None
        assert by_chunk[seed.closed.id]["section_path"] == "Chapter 1"
        assert by_chunk[seed.orphan.id]["preview"] is None
        assert by_chunk[seed.open.id]["mention_text"] == "zorblax"
        assert by_chunk[seed.closed.id]["mention_text"] is None
        assert by_chunk[seed.orphan.id]["mention_text"] is None
        assert "Closed text" not in r.text
        assert "Unclassified text" not in r.text

    def test_search_lore_withholds_copyrighted_preview(self, session, client):
        seed = self._seed_mixed_mentions(session)
        r = client.get("/api/grimoire/search?q=zorblax")
        assert r.status_code == 200
        by_chunk = {hit["chunk_id"]: hit for hit in r.json()["lore"]}
        assert set(by_chunk) == {seed.open.id, seed.closed.id, seed.orphan.id}
        assert by_chunk[seed.open.id]["preview"] == "Open text about zorblax."
        assert by_chunk[seed.closed.id]["preview"] is None
        assert by_chunk[seed.closed.id]["display_name"] == "Curse of Strahd"
        assert by_chunk[seed.orphan.id]["preview"] is None
        assert "Closed text" not in r.text
        assert "Unclassified text" not in r.text


class TestEntityTextGate:
    """No public route serves the typed prose of an entity whose source books
    are not all open. Fixture prose is synthetic."""

    MARKER = "WITHHELD-SYNTHETIC-PROSE"
    OPEN_PROSE = "Open synthetic prose."
    OPEN_MENTION = "An open synthetic sentence about this entity."

    def _seed(self, session):
        session.add(Book(id="cos", display_name="Curse of Strahd"))
        session.add(
            Book(id="srd", display_name="Open Rules", copyrighted_content=False)
        )
        closed_chunk = _chunk(
            session, book_id="cos", chunk_ref="r0", content="Closed chunk.", seq=0
        )
        open_chunk = _chunk(
            session, book_id="srd", chunk_ref="r0", content="Open chunk.", seq=0
        )
        gated = {
            "e-gated-creature": "creature",
            "e-gated-spell": "spell",
            "e-gated-location": "location",
            "e-gated-npc": "npc",
        }
        session.add_all(
            [
                Entity(id=entity_id, entity_type=entity_type, name=entity_id)
                for entity_id, entity_type in gated.items()
            ]
        )
        session.add(Entity(id="e-open-spell", entity_type="spell", name="e-open-spell"))
        session.commit()
        blocks = {"Synthetic Strike": self.MARKER}
        session.add_all(
            [
                EntityCreature(
                    entity_id="e-gated-creature",
                    size="Large",
                    cr=7.0,
                    actions=blocks,
                    traits=blocks,
                ),
                EntitySpell(
                    entity_id="e-gated-spell",
                    level=3,
                    school="evocation",
                    components=f"V, S, M ({self.MARKER})",
                    description=self.MARKER,
                ),
                EntityLocation(
                    entity_id="e-gated-location",
                    region="Northlands",
                    description=self.MARKER,
                ),
                EntityNpc(
                    entity_id="e-gated-npc",
                    occupation="smith",
                    disposition=self.MARKER,
                    description=self.MARKER,
                ),
                EntitySpell(
                    entity_id="e-open-spell",
                    level=1,
                    school="abjuration",
                    components="V, S",
                    description=self.OPEN_PROSE,
                ),
            ]
        )
        session.add_all(
            [
                ChunkEntityMention(
                    chunk_id=closed_chunk.id,
                    entity_id=entity_id,
                    mention_text=f"A synthetic sentence about it. {self.MARKER}",
                )
                for entity_id in gated
            ]
        )
        session.add(
            ChunkEntityMention(
                chunk_id=open_chunk.id,
                entity_id="e-open-spell",
                mention_text=self.OPEN_MENTION,
            )
        )
        session.add_all(
            [
                Relationship(
                    from_entity_id="e-gated-creature",
                    to_entity_id=other,
                    rel_type="knows",
                )
                for other in (
                    "e-gated-spell",
                    "e-gated-location",
                    "e-gated-npc",
                    "e-open-spell",
                )
            ]
        )
        adventure = Adventure(
            book_id="cos", name="Synthetic Adventure", seq=1, start_seq=0, end_seq=0
        )
        session.add(adventure)
        session.commit()
        session.refresh(adventure)
        return SimpleNamespace(gated=gated, adventure_id=adventure.id)

    def test_no_route_serves_gated_prose(self, session, client):
        seed = self._seed(session)
        paths = [
            "/books",
            "/books/cos/sections",
            "/books/cos/adventures",
            "/adventures",
            f"/adventures/{seed.adventure_id}",
            "/entities",
            "/entities?q=gated",
            "/search?q=gated",
        ]
        for entity_id, entity_type in seed.gated.items():
            paths += [
                f"/entities?type={entity_type}",
                f"/entities/{entity_id}",
                f"/entities/{entity_id}/mentions",
                f"/entities/{entity_id}/relationships",
                f"/explore/ego?id={entity_id}&lens=everything",
            ]
        for path in paths:
            r = client.get(f"/api/grimoire{path}")
            assert r.status_code == 200, path
            assert self.MARKER not in r.text, path

    def test_gated_detail_keeps_keys_and_structured_fields(self, session, client):
        self._seed(session)
        creature = client.get("/api/grimoire/entities/e-gated-creature").json()
        assert creature["actions"] is None
        assert creature["traits"] is None
        assert creature["text_withheld"] is True
        assert (creature["size"], creature["cr"]) == ("Large", 7.0)
        spell = client.get("/api/grimoire/entities/e-gated-spell").json()
        assert spell["description"] is None
        assert spell["components"] is None
        assert spell["text_withheld"] is True
        assert (spell["level"], spell["school"]) == (3, "evocation")
        location = client.get("/api/grimoire/entities/e-gated-location").json()
        assert location["description"] is None
        assert location["region"] == "Northlands"
        npc = client.get("/api/grimoire/entities/e-gated-npc").json()
        assert npc["description"] is None
        assert npc["disposition"] is None
        assert npc["occupation"] == "smith"

    def test_gated_mention_rows_keep_source_and_drop_text(self, session, client):
        self._seed(session)
        rows = client.get("/api/grimoire/entities/e-gated-npc/mentions").json()
        assert len(rows) == 1
        assert rows[0]["book_id"] == "cos"
        assert rows[0]["mention_text"] is None
        assert rows[0]["preview"] is None
        assert rows[0]["text_withheld"] is True

    def test_gated_entities_stay_listed_and_linked(self, session, client):
        """The gate removes prose only: names, rosters and edges stay."""
        seed = self._seed(session)
        listed = client.get("/api/grimoire/entities").json()["items"]
        assert set(seed.gated) <= {item["id"] for item in listed}
        roster = client.get(f"/api/grimoire/adventures/{seed.adventure_id}").json()
        assert {e["id"] for e in roster["entities"]} == set(seed.gated)
        edges = client.get(
            "/api/grimoire/entities/e-gated-creature/relationships"
        ).json()
        assert len(edges) == 4
        ego = client.get(
            "/api/grimoire/explore/ego?id=e-gated-creature&lens=everything"
        ).json()
        assert len(ego["nodes"]) == 5

    def test_open_book_entity_is_unchanged(self, session, client):
        self._seed(session)
        spell = client.get("/api/grimoire/entities/e-open-spell").json()
        assert spell["description"] == self.OPEN_PROSE
        assert spell["text_withheld"] is False
        assert spell["components"] == "V, S"
        assert (spell["level"], spell["school"]) == (1, "abjuration")
        rows = client.get("/api/grimoire/entities/e-open-spell/mentions").json()
        assert [row["mention_text"] for row in rows] == [self.OPEN_MENTION]
        assert [row["preview"] for row in rows] == ["Open chunk."]
        assert [row["text_withheld"] for row in rows] == [False]


class TestEntities:
    def test_list_no_as_param_required(self, session, client):
        seed_corpus(session)
        r = client.get("/api/grimoire/entities")
        assert r.status_code == 200
        body = r.json()
        assert body["total"] == 2

    def test_list_secondary_fields(self, session, client):
        seed_corpus(session)
        body = client.get("/api/grimoire/entities?type=creature").json()
        assert body["items"][0]["size"] == "Large"
        assert body["items"][0]["cr"] == 7.0

        body = client.get("/api/grimoire/entities?type=spell").json()
        assert body["items"][0]["level"] == 3
        assert body["items"][0]["school"] == "evocation"

    def test_get_entity_detail(self, session, client):
        seed_corpus(session)
        r = client.get("/api/grimoire/entities/e-aboleth")
        assert r.status_code == 200
        assert r.json().get("size") == "Large"

    def test_get_entity_404(self, session, client):
        seed_corpus(session)
        r = client.get("/api/grimoire/entities/nope")
        assert r.status_code == 404

    def test_mentions(self, session, client):
        seed = seed_corpus(session)
        r = client.get("/api/grimoire/entities/e-aboleth/mentions")
        assert r.status_code == 200
        mentions = r.json()
        assert mentions[0]["chunk_id"] == seed.c0.id

    def test_mentions_404_missing_entity(self, session, client):
        seed_corpus(session)
        r = client.get("/api/grimoire/entities/nope/mentions")
        assert r.status_code == 404

    def test_relationships(self, session, client):
        seed_corpus(session)
        r = client.get("/api/grimoire/entities/e-aboleth/relationships")
        assert r.status_code == 200
        body = r.json()
        assert body[0]["direction"] == "out"
        assert body[0]["entity"]["name"] == "Fireball"

    def test_relationships_404_missing_entity(self, session, client):
        seed_corpus(session)
        r = client.get("/api/grimoire/entities/nope/relationships")
        assert r.status_code == 404


class TestExploreScopes:
    def test_adventure_scope_world_lens_excludes_mechanics_and_private(
        self, session, client
    ):
        session.add(Book(id="cos", display_name="Curse of Strahd"))
        chunks = [
            _chunk(
                session, book_id="cos", chunk_ref=f"r{i}", content=f"chunk {i}", seq=i
            )
            for i in range(3)
        ]
        strahd = Entity(entity_type="npc", name="Strahd", is_global=True)
        barovia = Entity(entity_type="location", name="Barovia", is_global=True)
        wizard = Entity(entity_type="class", name="Wizard", is_global=True)
        secret_npc = Entity(entity_type="npc", name="Secret NPC", is_global=False)
        session.add_all([strahd, barovia, wizard, secret_npc])
        session.commit()
        for e in (strahd, barovia, wizard, secret_npc):
            session.refresh(e)
        session.add(EntityLocation(entity_id=barovia.id, region="Barovia Valley"))
        session.add_all(
            [
                ChunkEntityMention(chunk_id=chunks[0].id, entity_id=strahd.id),
                ChunkEntityMention(chunk_id=chunks[1].id, entity_id=barovia.id),
                ChunkEntityMention(chunk_id=chunks[2].id, entity_id=wizard.id),
                # in-range but campaign-private: must never appear publicly.
                ChunkEntityMention(chunk_id=chunks[0].id, entity_id=secret_npc.id),
            ]
        )
        session.add_all(
            [
                Relationship(
                    from_entity_id=strahd.id,
                    to_entity_id=neighbor.id,
                    rel_type="LOCATED_IN",
                )
                for neighbor in (barovia, wizard, secret_npc)
            ]
        )
        session.commit()
        adventure = Adventure(
            book_id="cos", name="Into the Mists", seq=0, start_seq=0, end_seq=100
        )
        session.add(adventure)
        session.commit()
        session.refresh(adventure)

        r = client.get(
            f"/api/grimoire/explore/ego?id={strahd.id}"
            f"&scope=adventure:{adventure.id}&lens=world"
        )
        assert r.status_code == 200
        body = r.json()
        # Wizard is in the adventure's chunk range but excluded by the world
        # lens (mechanics category); the private NPC is in-range too but
        # excluded because it is not is_global.
        assert {n["name"] for n in body["nodes"]} == {"Strahd", "Barovia"}
        assert body["edges"] == [
            {"from": strahd.id, "to": barovia.id, "rel_type": "LOCATED_IN"}
        ]
        barovia_node = next(n for n in body["nodes"] if n["name"] == "Barovia")
        assert barovia_node["entity_type"] == "location"
        assert barovia_node["category"] == "lore"
        assert barovia_node["region"] == "Barovia Valley"
        # Counts describe public neighbors before lens filtering. The focus
        # and the private neighbor do not contribute.
        assert body["lens_counts"] == {
            "world": 1,
            "story": 0,
            "quests": 0,
            "rules": 1,
        }

    def test_everything_scope_has_no_roster_restriction_but_still_applies_lens(
        self, session
    ):
        # seed_corpus: Aboleth (creature -> category lore) and Fireball (spell
        # -> category lore, but the "rules" lens unions spells in by
        # entity_type). "everything" scope applies no roster restriction, so
        # the rules lens is what does the filtering: the spell is kept, the
        # creature is dropped.
        seed_corpus(session)
        assert scope_entity_ids(session, "everything", "rules") == {"e-fireball"}

    def test_unknown_adventure_scope_has_no_entities(self, session):
        assert scope_entity_ids(session, "adventure:nope", "world") == set()


@pytest.mark.parametrize("path", ["graph", "path"])
def test_retired_explore_routes_are_not_registered(client, path):
    response = client.get(f"/api/grimoire/explore/{path}")
    assert response.status_code == 404


class TestExploreEgo:
    def test_drops_private_neighbor_and_its_edge(self, session, client):
        seed_corpus(session)  # e-aboleth --knows--> e-fireball
        secret_goblin = Entity(entity_type="npc", name="Secret Goblin", is_global=False)
        session.add(secret_goblin)
        session.commit()
        session.refresh(secret_goblin)
        session.add(
            Relationship(
                from_entity_id="e-aboleth",
                to_entity_id=secret_goblin.id,
                rel_type="knows",
            )
        )
        session.commit()

        r = client.get("/api/grimoire/explore/ego?id=e-aboleth")
        assert r.status_code == 200
        body = r.json()
        assert {n["name"] for n in body["nodes"]} == {"Aboleth", "Fireball"}
        assert {(e["from"], e["to"]) for e in body["edges"]} == {
            ("e-aboleth", "e-fireball")
        }
        # Aboleth (creature -> lore) and Fireball (spell) are both in the
        # neighborhood; "rules" unions spells in by entity_type, so the
        # rules count is 1 (Fireball) and world's is 1 (Aboleth, lore).
        assert body["lens_counts"] == {
            "world": 1,
            "story": 0,
            "quests": 0,
            "rules": 1,
        }

    def test_missing_or_non_public_focus_returns_empty_graph(self, session, client):
        r = client.get("/api/grimoire/explore/ego?id=nope")
        assert r.status_code == 200
        assert r.json() == {
            "nodes": [],
            "edges": [],
            "lens_counts": {"world": 0, "story": 0, "quests": 0, "rules": 0},
        }

    def test_adventure_scope_drops_neighbor_outside_adventure_keeps_focus(
        self, session, client
    ):
        # Aboleth is the focus and is never filtered out even though it has
        # no adventure roster membership seeded here; Fireball (its only
        # neighbor) is outside the adventure's roster, so an adventure scope
        # should drop it while keeping Aboleth.
        seed_corpus(session)  # e-aboleth --knows--> e-fireball
        book = Book(id="cos", display_name="Curse of Strahd", copyrighted_content=False)
        session.add(book)
        adventure = Adventure(
            id="cos-death-house",
            book_id="cos",
            name="Death House",
            seq=0,
            start_seq=0,
        )
        session.add(adventure)
        session.commit()

        r = client.get(
            "/api/grimoire/explore/ego?id=e-aboleth&scope=adventure:cos-death-house"
        )
        assert r.status_code == 200
        body = r.json()
        assert {n["name"] for n in body["nodes"]} == {"Aboleth"}
        assert body["edges"] == []

    def test_lens_filters_ego_neighbors(self, session, client):
        # Aboleth is a creature (category "lore", not a spell), so the
        # "rules" lens (mechanics category, or entity_type spell) drops it
        # as a neighbor even though the focus itself (Fireball, a spell) is
        # always kept.
        seed_corpus(session)  # e-aboleth --knows--> e-fireball
        r = client.get("/api/grimoire/explore/ego?id=e-fireball&lens=rules")
        assert r.status_code == 200
        body = r.json()
        assert {n["name"] for n in body["nodes"]} == {"Fireball"}
        assert body["edges"] == []


class TestSearch:
    def test_search_entities_and_lore(self, session, client):
        seed_corpus(session)
        r = client.get("/api/grimoire/search?q=abol")
        assert r.status_code == 200
        body = r.json()
        assert {e["name"] for e in body["entities"]} == {"Aboleth"}

    def test_search_requires_q(self, session, client):
        seed_corpus(session)
        r = client.get("/api/grimoire/search")
        assert r.status_code == 422
