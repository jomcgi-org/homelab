"""Unit tests for grimoire/library.py and the Library/reader endpoints.

File-backed SQLite + a minimal FastAPI app mounting only the grimoire router,
mirroring the schema-stripping + ``app.dependency_overrides[get_session]``
pattern in router_test.py / entities_test.py. Aggregations are asserted both
directly (calling library.*) and through the HTTP endpoints.
"""

from __future__ import annotations

from urllib.parse import urlunsplit

from types import SimpleNamespace

import pytest
from grimoire.admission import COOKIE, signed_expiry
from grimoire.db import get_session
from fastapi import FastAPI
from fastapi.testclient import TestClient
from sqlmodel import Session, SQLModel, create_engine

from grimoire import library
from grimoire.extraction_key import current_extraction_key
from grimoire.models import (
    Book,
    ChunkEntityMention,
    ChunkExtraction,
    Entity,
    KnowledgeChunk,
)
from grimoire.router_public import router


@pytest.fixture(name="session")
def session_fixture(tmp_path):
    engine = create_engine(
        f"sqlite:///{tmp_path / 'grimoire-library.db'}",
        connect_args={"check_same_thread": False},
    )
    original_schemas = {}
    for table in SQLModel.metadata.tables.values():
        if table.schema is not None:
            original_schemas[table.name] = table.schema
            table.schema = None
    try:
        SQLModel.metadata.create_all(engine)
        with Session(engine) as session:
            yield session
    finally:
        for table in SQLModel.metadata.tables.values():
            if table.name in original_schemas:
                table.schema = original_schemas[table.name]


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
    session,
    *,
    book_id,
    chunk_ref,
    content,
    seq,
    section_path=None,
    section_hierarchy=None,
    image_ref=None,
):
    row = KnowledgeChunk(
        book_id=book_id,
        chunk_ref=chunk_ref,
        content=content,
        section_path=section_path,
        section_hierarchy=section_hierarchy,
        image_ref=image_ref,
        seq=seq,
    )
    session.add(row)
    session.commit()
    session.refresh(row)
    return row


def seed_book(session):
    """One book, four chunks across two sections (one image chunk), two entities
    mentioned, partial extraction coverage under the live model+prompt."""
    session.add(Book(id="mm", display_name="Monster Manual", copyrighted_content=False))
    c0 = _chunk(
        session,
        book_id="mm",
        chunk_ref="r0",
        content="Aboleths are ancient aberrations. " * 10,
        seq=0,
        section_path="Monsters/Aboleth",
    )
    c1 = _chunk(
        session,
        book_id="mm",
        chunk_ref="r1",
        content="The aboleth's tentacle attack.",
        seq=1,
        section_path="Monsters/Aboleth",
    )
    c2 = _chunk(
        session,
        book_id="mm",
        chunk_ref="r2",
        content="Illustration caption: an aboleth lurking.",
        seq=2,
        section_path="Monsters/Aboleth",
        image_ref=urlunsplit(("s3", "example.invalid", "/sample.png", "", "")),
    )
    c3 = _chunk(
        session,
        book_id="mm",
        chunk_ref="r3",
        content="Beholders float and glare.",
        seq=3,
        section_path="Monsters/Beholder",
    )

    aboleth = Entity(id="e-aboleth", entity_type="creature", name="Aboleth")
    beholder = Entity(id="e-beholder", entity_type="creature", name="Beholder")
    session.add_all([aboleth, beholder])
    session.add_all(
        [
            ChunkEntityMention(
                chunk_id=c0.id, entity_id="e-aboleth", mention_text="Aboleth"
            ),
            ChunkEntityMention(
                chunk_id=c1.id, entity_id="e-aboleth", mention_text="aboleth"
            ),
            ChunkEntityMention(
                chunk_id=c3.id, entity_id="e-beholder", mention_text="Beholder"
            ),
        ]
    )

    # Extraction coverage: mark c0 and c1 done under the live (model, version).
    model, prompt_version = current_extraction_key()
    session.add_all(
        [
            ChunkExtraction(
                chunk_id=c0.id, model=model, prompt_version=prompt_version, status="ok"
            ),
            ChunkExtraction(
                chunk_id=c1.id,
                model=model,
                prompt_version=prompt_version,
                status="empty",
            ),
            # A stale-key marker must NOT count toward coverage.
            ChunkExtraction(
                chunk_id=c3.id, model="old/model", prompt_version="v0", status="ok"
            ),
        ]
    )
    session.commit()
    return SimpleNamespace(
        c0=c0, c1=c1, c2=c2, c3=c3, aboleth=aboleth, beholder=beholder
    )


class TestListBooks:
    def test_coverage_counts(self, session, client):
        seed = seed_book(session)
        body = client.get("/api/grimoire/books").json()
        assert len(body) == 1
        book = body[0]
        assert book["book_id"] == "mm"
        assert book["display_name"] == "Monster Manual"
        # book_kind is derived from the slug; the "mm" test slug is unmapped.
        assert book["book_kind"] is None
        assert book["chunk_count"] == 4
        assert book["image_count"] == 1
        # c0 (ok) + c1 (empty) under the live key; the stale-key c3 excluded.
        assert book["extracted_count"] == 2
        assert book["entity_count"] == 2
        assert book["latest_chunk_at"] is not None
        assert book["last_loaded_at"] is not None
        # Only image chunk is c2 (seq 2, below _COVER_MIN_SEQ): falls back to it.
        assert book["cover_chunk_id"] == seed.c2.id


class TestCoverChunk:
    def test_no_images_yields_none_cover(self, session, client):
        session.add(Book(id="empty-book", display_name="No Pictures"))
        session.add(
            KnowledgeChunk(
                book_id="empty-book", chunk_ref="r0", content="Just words.", seq=0
            )
        )
        session.commit()
        body = client.get("/api/grimoire/books").json()
        book = next(b for b in body if b["book_id"] == "empty-book")
        assert book["cover_chunk_id"] is None

    def test_prefers_seq_at_or_past_min_over_earlier_image(self, session, client):
        """An image at seq 1 (front matter) loses to a later image at seq 5,
        even though seq 1 comes first in reading order."""
        session.add(Book(id="illustrated", display_name="Illustrated Tome"))
        front_matter = _chunk(
            session,
            book_id="illustrated",
            chunk_ref="r1",
            content="Title page scan.",
            seq=1,
            image_ref=urlunsplit(("s3", "example.invalid", "/sample.png", "", "")),
        )
        art = _chunk(
            session,
            book_id="illustrated",
            chunk_ref="r5",
            content="A proper illustration.",
            seq=5,
            image_ref=urlunsplit(("s3", "example.invalid", "/sample.png", "", "")),
        )
        body = client.get("/api/grimoire/books").json()
        book = next(b for b in body if b["book_id"] == "illustrated")
        assert book["cover_chunk_id"] == art.id
        assert book["cover_chunk_id"] != front_matter.id

    def test_falls_back_to_earliest_image_when_none_past_min_seq(self, session, client):
        session.add(Book(id="only-front-matter", display_name="Sparse Tome"))
        only_image = _chunk(
            session,
            book_id="only-front-matter",
            chunk_ref="r1",
            content="The only art in this book, alas.",
            seq=1,
            image_ref=urlunsplit(("s3", "example.invalid", "/sample.png", "", "")),
        )
        body = client.get("/api/grimoire/books").json()
        book = next(b for b in body if b["book_id"] == "only-front-matter")
        assert book["cover_chunk_id"] == only_image.id


class TestSections:
    def test_ordered_by_reading_order(self, session, client):
        """seed_book sets only section_path (no section_hierarchy), so every
        chunk falls back to splitting it on "/", collapsing "Monsters/Aboleth"
        and "Monsters/Beholder" under a shared "Monsters" chapter node."""
        seed = seed_book(session)
        body = client.get("/api/grimoire/books/mm/sections").json()
        assert [s["section_path"] for s in body] == [
            "Monsters",
            "Monsters > Aboleth",
            "Monsters > Beholder",
        ]
        chapter, aboleth, beholder = body
        assert chapter["depth"] == 0
        assert chapter["parent_path"] is None
        # The chapter node has no chunks tagged with its OWN full breadcrumb
        # (nothing is section_path="Monsters" alone), but still gets a
        # first_chunk_id (the earliest descendant chunk) so it's clickable.
        assert chapter["chunk_count"] == 0
        assert chapter["first_chunk_id"] == seed.c0.id

        assert aboleth["title"] == "Aboleth"
        assert aboleth["depth"] == 1
        assert aboleth["parent_path"] == "Monsters"
        assert aboleth["chunk_count"] == 3
        assert aboleth["image_count"] == 1
        assert aboleth["first_chunk_id"] == seed.c0.id
        assert aboleth["raw_section_paths"] == ["Monsters/Aboleth"]

        assert beholder["title"] == "Beholder"
        assert beholder["first_chunk_id"] == seed.c3.id

    def test_nests_from_section_hierarchy_when_present(self, session, client):
        """A chunk with section_hierarchy set is grouped by its full breadcrumb
        (split on " > "), not by section_path, and can nest deeper than two
        levels."""
        session.add(Book(id="deep", display_name="Deep Book"))
        c0 = _chunk(
            session,
            book_id="deep",
            chunk_ref="d0",
            content="Vulnerability details.",
            seq=0,
            section_path="Chapter 3/Armor",
            section_hierarchy="Chapter 3: Magic Items > Armor > Armor of Vulnerability",
        )
        body = client.get("/api/grimoire/books/deep/sections").json()
        assert [s["section_path"] for s in body] == [
            "Chapter 3: Magic Items",
            "Chapter 3: Magic Items > Armor",
            "Chapter 3: Magic Items > Armor > Armor of Vulnerability",
        ]
        leaf = body[2]
        assert leaf["title"] == "Armor of Vulnerability"
        assert leaf["depth"] == 2
        assert leaf["parent_path"] == "Chapter 3: Magic Items > Armor"
        assert leaf["first_chunk_id"] == c0.id
        # raw_section_paths tracks the chunk-level column for the reader's
        # scroll-highlight match, independent of the section_hierarchy nesting.
        assert leaf["raw_section_paths"] == ["Chapter 3/Armor"]

    def test_falls_back_per_chunk_when_hierarchy_missing(self, session, client):
        """Within one book, chunks with section_hierarchy nest by breadcrumb
        while chunks missing it (pre-backfill) fall back to section_path,
        matching the mixed-coverage case (e.g. monster-manual, 1222/2028)."""
        session.add(Book(id="mixed", display_name="Mixed Coverage"))
        with_hierarchy = _chunk(
            session,
            book_id="mixed",
            chunk_ref="m0",
            content="Has hierarchy.",
            seq=0,
            section_path="Ch1/Intro",
            section_hierarchy="Chapter 1 > Introduction",
        )
        without_hierarchy = _chunk(
            session,
            book_id="mixed",
            chunk_ref="m1",
            content="Missing hierarchy.",
            seq=1,
            section_path="Ch2/Setup",
            section_hierarchy=None,
        )
        body = client.get("/api/grimoire/books/mixed/sections").json()
        paths = [s["section_path"] for s in body]
        assert "Chapter 1 > Introduction" in paths
        assert "Ch2 > Setup" in paths
        by_path = {s["section_path"]: s for s in body}
        assert (
            by_path["Chapter 1 > Introduction"]["first_chunk_id"] == with_hierarchy.id
        )
        assert by_path["Ch2 > Setup"]["first_chunk_id"] == without_hierarchy.id


class TestReadBook:
    def test_full_content_and_image_url(self, session, client):
        seed = seed_book(session)
        page = client.get("/api/grimoire/books/mm/read").json()
        assert [c["seq"] for c in page["items"]] == [0, 1, 2, 3]
        assert page["next_cursor"] is None
        first = page["items"][0]
        # Full content, not the 200-char list preview.
        assert first["content"] == seed.c0.content
        assert len(first["content"]) > 200
        assert first["image_url"] is None
        img = page["items"][2]
        assert img["kind"] == "image"
        assert img["image_url"] == f"/api/grimoire/chunks/{img['id']}/image"
        for payload in (page, client.get(f"/api/grimoire/chunks/{img['id']}").json()):
            for private in ("image_key", "sample.png", "/img/"):
                assert private not in str(payload)

    def test_keyset_pagination(self, session, client):
        seed_book(session)
        first = client.get("/api/grimoire/books/mm/read?limit=3").json()
        assert [c["seq"] for c in first["items"]] == [0, 1, 2]
        assert first["next_cursor"] == "2"
        second = client.get(
            f"/api/grimoire/books/mm/read?limit=3&cursor={first['next_cursor']}"
        ).json()
        assert [c["seq"] for c in second["items"]] == [3]
        assert second["next_cursor"] is None

    def test_malformed_image_ref_degrades_to_no_key(self):
        assert library._image_object_key(None) is None
        assert library._image_object_key("https://x/y.png") is None
        assert (
            library._image_object_key(urlunsplit(("s3", "example.invalid", "", "", "")))
            is None
        )


def test_private_image_cache(session, client, monkeypatch):
    from io import BytesIO

    from botocore.exceptions import ClientError
    from botocore.response import StreamingBody
    from PIL import Image

    from grimoire import images

    seed = seed_book(session)
    url = f"/api/grimoire/chunks/{seed.c2.id}/image"
    objects = {}

    class Storage:
        def get_object(self, *, Bucket, Key):
            assert Bucket == (
                "grimoire-derivatives"
                if Key.startswith("derivatives/")
                else "grimoire-private"
            )
            if Key not in objects:
                raise ClientError({"Error": {"Code": "NoSuchKey"}}, "GetObject")
            data = objects[Key]
            return {"Body": StreamingBody(BytesIO(data), len(data))}

        def put_object(self, *, Bucket, Key, Body, ContentType):
            assert Bucket == "grimoire-derivatives" and Key.startswith("derivatives/")
            assert ContentType == "image/webp" and Key not in objects
            objects[Key] = Body

    monkeypatch.setenv("BUCKET", "grimoire-private")
    monkeypatch.setenv("DERIVATIVES_BUCKET", "grimoire-derivatives")
    monkeypatch.setattr(images, "derivative_storage", Storage)
    monkeypatch.setattr(images, "storage", Storage)
    assert client.get(url).status_code == 404
    png = BytesIO()
    Image.new("RGB", (2000, 100)).save(png, "PNG")
    objects["sample.png"] = png.getvalue()
    for preset, width in [("display", 1920), ("full", 2000)]:
        path = f"{url}?preset={preset}"
        response = client.get(path)
        assert response.status_code == 200
        assert response.headers["content-type"] == "image/webp"
        assert Image.open(BytesIO(response.content)).width == width
        assert client.get(path).content == response.content
