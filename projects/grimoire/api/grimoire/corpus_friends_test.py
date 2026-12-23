"""The friends corpus explorer under /api/grimoire/corpus.

Joe's decision (HOME-1860): behind the friends sign-in there is no book-licence
check, so a copyrighted book's prose, mention text, chunk text and scans come
back in full. Campaign-private entities still never show.
"""

from __future__ import annotations

import pytest
from auth.api import Authority, Principal, PrincipalKind
from fastapi import FastAPI
from fastapi.testclient import TestClient

from grimoire import images
from grimoire.access import get_authenticated_email, get_authenticated_identity
from grimoire.corpus_friends import router
from grimoire.db import get_corpus_session, get_session
from grimoire.models import (
    Adventure,
    Book,
    ChunkEntityMention,
    Entity,
    EntityNpc,
    KnowledgeChunk,
    Relationship,
)
from grimoire.sqlite_fixture import sqlite_session
from grimoire.testing.leak_harness import BUCKET_URI

PROSE = "A cursed vampire lord who rules the valley from his castle."


@pytest.fixture(name="session")
def session_fixture():
    with sqlite_session() as session:
        session.add_all(
            [
                Book(id="curse", display_name="Curse", copyrighted_content=True),
                Book(id="srd", display_name="SRD", copyrighted_content=False),
            ]
        )
        chunks = [
            KnowledgeChunk(
                id="c-1",
                book_id="curse",
                chunk_ref="1",
                content="Strahd waits in Castle Ravenloft.",
                section_path="Chapter 1",
                seq=0,
            ),
            KnowledgeChunk(
                id="c-2",
                book_id="curse",
                chunk_ref="2",
                content="A map of the castle.",
                section_path="Chapter 1",
                seq=1,
                image_ref=BUCKET_URI + "books/curse/map.png",
            ),
            KnowledgeChunk(
                id="c-3",
                book_id="srd",
                chunk_ref="1",
                content="Fireball text.",
                seq=0,
            ),
        ]
        session.add_all(chunks)
        session.add_all(
            [
                Entity(id="e-strahd", entity_type="npc", name="Strahd"),
                Entity(id="e-castle", entity_type="location", name="Castle Ravenloft"),
                Entity(
                    id="e-secret", entity_type="npc", name="Secret NPC", is_global=False
                ),
                EntityNpc(entity_id="e-strahd", race="human", description=PROSE),
            ]
        )
        session.add_all(
            [
                ChunkEntityMention(
                    chunk_id="c-1", entity_id="e-strahd", mention_text="Strahd waits"
                ),
                ChunkEntityMention(chunk_id="c-1", entity_id="e-castle"),
                ChunkEntityMention(chunk_id="c-1", entity_id="e-secret"),
                Relationship(
                    from_entity_id="e-strahd", to_entity_id="e-castle", rel_type="rules"
                ),
                Relationship(
                    from_entity_id="e-secret",
                    to_entity_id="e-strahd",
                    rel_type="serves",
                ),
                Adventure(
                    id="a-1", book_id="curse", name="Into the Mists", seq=0, start_seq=0
                ),
            ]
        )
        session.commit()
        yield session


@pytest.fixture(name="client")
def client_fixture(session):
    app = FastAPI()
    app.include_router(router)
    app.dependency_overrides[get_corpus_session] = lambda: session
    app.dependency_overrides[get_session] = lambda: session
    app.dependency_overrides[get_authenticated_email] = lambda: "friend@example.test"
    yield TestClient(app)


def test_anonymous_request_is_refused(session):
    app = FastAPI()
    app.include_router(router)
    app.dependency_overrides[get_corpus_session] = lambda: session
    response = TestClient(app).get("/api/grimoire/corpus/books")
    assert response.status_code in (401, 403)


def test_entity_prose_of_a_copyrighted_book_is_served(client):
    response = client.get("/api/grimoire/corpus/entities/e-strahd")
    assert response.status_code == 200
    assert response.headers["cache-control"] == "private, no-store"
    body = response.json()
    assert body["name"] == "Strahd"
    assert body["details"]["description"] == PROSE
    assert body["details"]["race"] == "human"
    assert "text_withheld" not in body


def test_mentions_carry_text_of_a_copyrighted_book(client):
    rows = client.get("/api/grimoire/corpus/entities/e-strahd/mentions").json()
    assert rows == [
        {
            "chunk_id": "c-1",
            "book_id": "curse",
            "section_path": "Chapter 1",
            "mention_text": "Strahd waits",
            "preview": "Strahd waits in Castle Ravenloft.",
        }
    ]


def test_chunk_text_and_image_link_of_a_copyrighted_book(client):
    body = client.get("/api/grimoire/corpus/chunks/c-2").json()
    assert body["content"] == "A map of the castle."
    assert body["image_url"] == "/api/grimoire/corpus/chunks/c-2/image"
    assert body["prev_id"] == "c-1"
    names = [
        e["name"]
        for e in client.get("/api/grimoire/corpus/chunks/c-1").json()["entities"]
    ]
    assert names == ["Castle Ravenloft", "Strahd"]


def test_chunk_image_of_a_copyrighted_book(client, monkeypatch):
    calls = []

    def derivative(key, preset):
        calls.append((key, preset))
        return b"webp"

    monkeypatch.setattr(images, "derivative", derivative)
    response = client.get("/api/grimoire/corpus/chunks/c-2/image")
    assert response.status_code == 200
    assert response.content == b"webp"
    assert response.headers["cache-control"] == "private, no-store"
    assert calls == [("books/curse/map.png", "display")]
    assert client.get("/api/grimoire/corpus/chunks/c-1/image").status_code == 404


def test_chunk_image_outage_is_503(client, monkeypatch):
    def derivative(key, preset):
        raise images.StorageUnavailable("down")

    monkeypatch.setattr(images, "derivative", derivative)
    response = client.get("/api/grimoire/corpus/chunks/c-2/image")
    assert response.status_code == 503
    assert response.headers["cache-control"] == "private, no-store"


def test_chunk_image_work_holds_no_database_transaction(client, session, monkeypatch):
    """The sign-in check and the corpus read each use their own connection."""
    friend = Principal(
        subject="friend",
        issuer="https://issuer.example.test/",
        actor=(),
        scope=(),
        groups=(),
        email="friend@example.test",
        kind=PrincipalKind.HUMAN,
        authority=Authority.STANDING,
    )
    seen = []
    with sqlite_session() as sign_in:
        overrides = client.app.dependency_overrides
        del overrides[get_authenticated_email]
        overrides[get_authenticated_identity] = lambda: friend
        overrides[get_session] = lambda: sign_in

        def derivative(key, preset):
            seen.append((session.in_transaction(), sign_in.in_transaction()))
            return b"webp"

        monkeypatch.setattr(images, "derivative", derivative)
        response = client.get("/api/grimoire/corpus/chunks/c-2/image")
    assert response.status_code == 200
    assert seen == [(False, False)]


def test_private_entities_never_show(client):
    assert client.get("/api/grimoire/corpus/entities/e-secret").status_code == 404
    listed = client.get("/api/grimoire/corpus/entities").json()
    assert {row["id"] for row in listed["items"]} == {"e-strahd", "e-castle"}
    rels = client.get("/api/grimoire/corpus/entities/e-strahd/relationships").json()
    assert [r["entity"]["id"] for r in rels] == ["e-castle"]
    adventure = client.get("/api/grimoire/corpus/adventures/a-1").json()
    assert {e["id"] for e in adventure["entities"]} == {"e-strahd", "e-castle"}
    ego = client.get(
        "/api/grimoire/corpus/graph/ego",
        params={"id": "e-strahd", "lens": "everything"},
    ).json()
    assert {n["id"] for n in ego["nodes"]} == {"e-strahd", "e-castle"}


def test_scope_graph_keeps_the_best_connected_nodes(client, session):
    session.add(Entity(id="e-lonely", entity_type="npc", name="Lonely"))
    session.commit()
    graph = client.get(
        "/api/grimoire/corpus/graph",
        params={"scope": "everything", "lens": "everything", "limit": 2},
    ).json()
    assert graph["total"] == 3
    assert {n["id"] for n in graph["nodes"]} == {"e-strahd", "e-castle"}
    assert graph["edges"] == [
        {"from": "e-strahd", "to": "e-castle", "rel_type": "rules"}
    ]
    adventure = client.get(
        "/api/grimoire/corpus/graph",
        params={"scope": "adventure:a-1", "lens": "everything"},
    ).json()
    assert adventure["total"] == 2


def test_books_and_book_detail(client):
    books = client.get("/api/grimoire/corpus/books").json()
    assert [b["book_id"] for b in books] == ["curse", "srd"]
    detail = client.get("/api/grimoire/corpus/books/curse").json()
    assert detail["book"]["display_name"] == "Curse"
    assert detail["sections"][0]["first_chunk_id"] == "c-1"
    assert [a["name"] for a in detail["adventures"]] == ["Into the Mists"]
    assert detail["adventures"][0]["entity_count"] == 3
    assert client.get("/api/grimoire/corpus/books/missing").status_code == 404
    adventures = client.get("/api/grimoire/corpus/adventures").json()
    assert adventures[0]["book_display_name"] == "Curse"


def test_search_shows_text_of_a_copyrighted_book(client):
    body = client.get("/api/grimoire/corpus/search", params={"q": "castle"}).json()
    assert [e["name"] for e in body["entities"]] == ["Castle Ravenloft"]
    assert {hit["preview"] for hit in body["lore"]} == {
        "Strahd waits in Castle Ravenloft.",
        "A map of the castle.",
    }


def test_a_bad_degree_cursor_is_422(client):
    response = client.get("/api/grimoire/corpus/entities", params={"cursor": "x"})
    assert response.status_code == 422


def test_corpus_entity_returns_generic_detail_for_mechanics_types(client, session):
    session.add(
        Entity(
            id="e-grappled",
            entity_type="condition",
            name="Grappled",
            is_global=True,
            detail={
                "effects": ["Speed becomes 0"],
                "summary": "Held in place.",
                "details": "Ends if the grappler is incapacitated.",
            },
        )
    )
    session.commit()
    response = client.get("/api/grimoire/corpus/entities/e-grappled")
    assert response.status_code == 200
    body = response.json()
    assert body["details"]["effects"] == ["Speed becomes 0"]
    assert body["details"]["summary"] == "Held in place."
    assert body["details"]["details"] == "Ends if the grappler is incapacitated."
