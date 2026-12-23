"""Knowledge retrieval blocks leaks even when kNN ignores every SQL filter."""

import asyncio
import socket
import threading
from datetime import UTC, datetime, timedelta
from uuid import uuid4

import httpx
import pytest
from fastapi.testclient import TestClient
from sqlalchemy import event as sqlalchemy_event
from sqlalchemy.dialects import postgresql
from sqlmodel import select

from grimoire import inference, search
from grimoire.embedding import get_embedding_client
from grimoire.inference import EmbeddingClient
from grimoire.models import (
    Book,
    CharacterFact,
    Embedding,
    Entity,
    KnowledgeChunk,
    KnowledgeGrant,
    Note,
    PlayerCharacter,
    SessionEvent,
)
from grimoire.play_embeddings import audience_columns
from grimoire.testing.leak_harness import (
    ROLES,
    FakeEmbedClient,
    fake_knn,
    sqlite_harness,
)


@pytest.fixture
def harness(tmp_path, monkeypatch):
    monkeypatch.setattr(search, "knn_embeddings", fake_knn)
    with sqlite_harness(tmp_path / "knowledge.db") as h:
        yield h


def request(client, h, viewer, **params):
    response = client.get(
        f"/api/grimoire/campaigns/{h.rows['campaign'].id}/knowledge/search",
        headers=h.headers(viewer),
        params={"q": "knowledge", "k": 50, **params},
    )
    h.assert_no_leak(response, viewer)
    return response


@pytest.mark.parametrize("viewer", ROLES)
def test_private_note_positive_control_and_no_other_viewer(harness, viewer):
    h = harness
    with TestClient(h.app()) as client:
        response = request(client, h, viewer)
    assert response.status_code == (
        404 if viewer in ("outsider", "other_campaign") else 200
    )
    assert (h.rows["note_private"].markdown[:200] in response.text) == (
        viewer == "player_a"
    )
    assert (h.rows["note_private"].id in response.text) == (viewer == "player_a")


@pytest.mark.parametrize("viewer", ("player_a", "player_b"))
def test_dm_narration_never_reaches_players(harness, viewer):
    h = harness
    with TestClient(h.app()) as client:
        response = request(client, h, viewer)
    assert response.status_code == 200
    assert h.rows["event_dm"].body["secret"] not in response.text
    assert h.rows["event_dm"].id not in response.text


@pytest.mark.parametrize("viewer", ("player_a", "player_b", "dm"))
def test_b_only_reveal_has_authorized_positive_control(harness, viewer):
    h = harness
    with TestClient(h.app()) as client:
        response = request(client, h, viewer)
    assert response.status_code == 200
    token = h.rows["reveal_b"].body["reveals"][0]["text"]
    assert (token in response.text) == (viewer in ("player_b", "dm"))


def test_partial_grant_and_reveal_return_only_revealed_details(harness):
    h = harness
    with TestClient(h.app()) as client:
        response = request(client, h, "player_a")
    results = {row["id"]: row for row in response.json()}
    entity = results[h.rows["partial"].id]
    assert entity["revealed_details"] == h.rows["grant_partial"].revealed_details
    assert "detail" not in entity and "source_book" not in entity
    assert h.rows["partial"].detail["secret"] not in response.text
    assert h.rows["partial_detail"].description not in response.text
    assert (
        h.rows["grant_partial"].revealed_details["secret"]
        in results[h.rows["reveal_partial"].id]["preview"]
    )


def test_name_only_identity_and_reveal_text_are_excluded_from_retrieval(harness):
    h = harness
    with TestClient(h.app()) as client:
        response = request(client, h, "player_a")
    assert response.status_code == 200
    assert h.rows["name_only"].id not in response.text
    assert h.rows["name_only"].name not in response.text
    assert h.rows["reveal_name_only"].id not in response.text
    assert h.rows["reveal_name_only"].body["reveals"][0]["text"] not in response.text


@pytest.mark.parametrize("grouped", (False, True))
def test_name_only_feed_preserves_recognition_without_text(harness, grouped):
    h = harness
    row = h.rows["reveal_name_only"]
    token = row.body["reveals"][0]["text"]
    if not grouped:
        row.body = row.body["reveals"][0]
        h.session.commit()
    with TestClient(h.app()) as client:
        response = client.get(
            f"/api/grimoire/campaigns/{h.rows['campaign'].id}/sessions/{row.session_id}/events",
            headers=h.headers("player_a"),
        )
    assert response.status_code == 200
    h.assert_no_leak(response, "player_a")
    assert h.rows["name_only"].name in response.text
    assert token not in response.text


@pytest.mark.parametrize("viewer", ROLES)
def test_deleted_retracted_and_foreign_sources_never_return(harness, viewer):
    h = harness
    with TestClient(h.app()) as client:
        response = request(client, h, viewer)
    assert response.status_code == (
        404 if viewer in ("outsider", "other_campaign") else 200
    )
    for key in (
        "note_deleted_character",
        "note_deleted_party",
        "note_foreign",
        "event_foreign",
        "fact_foreign",
        "fact_retracted",
        "foreign",
    ):
        assert h.rows[key].id not in response.text
    for key, row in h.rows.items():
        if isinstance(row, SessionEvent) and row.retracted_at is not None:
            assert row.id not in response.text, key
            assert row.body["secret"] not in response.text


def test_live_note_and_event_audience_changes_override_stale_copies(harness):
    h = harness
    note, event = h.rows["note_shared"], h.rows["event_table"]
    note.dm_readable = False
    event.audience = "dm"
    h.session.commit()
    assert h.rows["embedding_note_shared"].dm_readable is True
    assert h.rows["embedding_event_table"].audience == "table"
    with TestClient(h.app()) as client:
        assert note.id not in request(client, h, "dm").text
        assert event.id not in request(client, h, "player_a").text


@pytest.mark.parametrize(
    "viewer,key",
    [
        ("dm", "member_dm"),
        ("player_a", "member_player_a"),
        ("player_b", "member"),
        ("no_character", "member_no_character"),
    ],
)
def test_sqlite_knn_applies_candidate_predicate_independently_of_recheck(
    harness, monkeypatch, viewer, key
):
    h = harness
    candidates = []

    def sqlite_knn(session, query_vector, kinds, limit, model=None, where=None):
        assert where is not None
        rows = session.exec(
            select(Embedding).where(Embedding.embeddable_kind.in_(kinds), where)
        ).all()
        candidates.extend(row.embeddable_id for row in rows)
        return [(row, 0.0) for row in rows][:limit]

    monkeypatch.setattr(search, "knn_embeddings", sqlite_knn)
    with TestClient(h.app()) as client:
        response = request(client, h, viewer)
    assert response.status_code == 200
    member = h.rows[key]
    expected = {
        h.rows[f"embedding_{entity}"].embeddable_id
        for entity in ("private", "a_only", "b_only", "partial", "name_only", "foreign")
    }
    expected.add(h.rows["chunk_private"].id)
    for source in h.rows.values():
        if (
            isinstance(source, SessionEvent)
            and source.campaign_id == h.rows["campaign"].id
        ) and (
            viewer == "dm"
            or source.audience == "table"
            or (
                viewer != "no_character"
                and (
                    member.player_character_id in source.audience_pc_ids
                    or source.author_member_id == member.id
                )
            )
        ):
            expected.add(source.id)
    for note_key in (
        "note_private",
        "note_shared",
        "note_party",
        "note_deleted_character",
        "note_deleted_party",
    ):
        note = h.rows[note_key]
        if (note.kind == "party" and viewer != "no_character") or (
            note.kind == "character"
            and (
                note.dm_readable
                if viewer == "dm"
                else note.author_member_id == member.id
            )
        ):
            expected.add(note.id)
    for fact in h.rows.values():
        if (
            isinstance(fact, CharacterFact)
            and fact.campaign_id == h.rows["campaign"].id
            and viewer != "no_character"
            and (
                fact.viewer_key == "party"
                or viewer == "dm"
                or fact.player_character_id == member.player_character_id
            )
        ):
            expected.add(fact.id)
    # Compare pre-resolution ids. The live-source check cannot conceal a widened
    # SQL predicate, including foreign rows or DM-readable private-note copies.
    assert set(candidates) == expected


def test_types_sources_sorting_limit_and_live_note_preview(harness, monkeypatch):
    h = harness
    note = h.rows["note_private"]
    note.markdown = "Fresh live markdown " * 20
    h.session.commit()
    calls = []

    def ranked_knn(session, vector, kinds, limit, model=None, where=None):
        calls.append((kinds, limit, where))
        return [
            (row, index / 100)
            for index, (row, _) in enumerate(fake_knn(session, vector, kinds, limit))
        ][::-1]

    monkeypatch.setattr(search, "knn_embeddings", ranked_knn)
    with TestClient(h.app()) as client:
        result = request(client, h, "player_a").json()
        limited = request(client, h, "player_a", k=2).json()
    assert {row["type"] for row in result} == {
        "entity",
        "note",
        "event",
        "chunk",
        "fact",
    }
    assert result == sorted(result, key=lambda row: row["score"], reverse=True)
    assert len(limited) == 2 and limited == result[:2]
    assert len(calls) == 2 and calls[1][1] == 2 * search.OVERFETCH_FACTOR
    for row in result:
        expected = {"entity": {"entity_id": row["id"]}, "note": {"note_id": row["id"]}}
        if row["type"] == "event":
            assert row["source"] == {"session_id": row["session_id"], "seq": row["seq"]}
        elif row["type"] == "chunk":
            assert row["source"] == {"book_id": row["book_id"], "chunk_id": row["id"]}
        elif row["type"] == "fact":
            assert row["source"] == {
                "fact_id": row["id"],
            }
            assert row["status"] in ("active", "disputed")
        else:
            assert row["source"] == expected[row["type"]]
    assert (
        next(row for row in result if row["id"] == note.id)["preview"]
        == note.markdown[:200]
    )


@pytest.mark.parametrize("viewer,key", (("player_a", "fact_a"), ("player_b", "fact_b")))
def test_search_returns_own_and_party_facts_but_never_another_pc(harness, viewer, key):
    h = harness
    with TestClient(h.app()) as client:
        response = request(client, h, viewer)
    facts = {row["id"]: row for row in response.json() if row["type"] == "fact"}
    assert h.rows[key].id in facts and h.rows["fact_party"].id in facts
    if viewer == "player_a":
        assert facts[h.rows["fact_disputed"].id]["status"] == "disputed"
        assert h.rows["fact_b"].id not in facts
    else:
        assert h.rows["fact_a"].id not in facts


def test_live_fact_owner_and_status_override_forged_embedding_copies(harness):
    h = harness
    fact = h.rows["fact_a"]
    fact.viewer_key = h.rows["character"].id
    fact.player_character_id = fact.viewer_key
    h.rows["fact_party"].status = "retracted"
    h.session.commit()
    assert h.rows["embedding_fact_a"].audience_pc_ids == [h.rows["character_a"].id]
    with TestClient(h.app()) as client:
        response = request(client, h, "player_a")
    assert fact.id not in response.text
    assert h.rows["fact_party"].id not in response.text


@pytest.mark.parametrize("params", [{"q": ""}, {"q": "x" * 201}, {"k": 0}, {"k": 51}])
def test_query_and_limit_validation(harness, params):
    with TestClient(harness.app()) as client:
        assert request(client, harness, "player_a", **params).status_code == 422


def test_knn_seam_composes_candidate_clause_and_model_before_limit():
    class Recorder:
        def execute(self, stmt):
            self.statement = stmt
            return self

        def all(self):
            return []

    recorder = Recorder()
    campaign_id = str(uuid4())
    assert (
        search.knn_embeddings(
            recorder,
            [0.0] * 1024,
            ("note", "event"),
            17,
            model="test-model",
            where=Embedding.campaign_id == campaign_id,
        )
        == []
    )
    compiled = recorder.statement.compile(dialect=postgresql.dialect())
    sql = str(compiled)
    assert "embedding.campaign_id =" in sql
    assert "embedding.model =" in sql
    assert "ORDER BY" in sql and "LIMIT" in sql
    assert campaign_id in compiled.params.values()
    assert "test-model" in compiled.params.values()
    assert 17 in compiled.params.values()


@pytest.mark.parametrize(
    "kind,body,retracted,embedding_kind,visible",
    [
        ("utterance", {"text": "In character"}, False, "transcript", True),
        (
            "utterance",
            {"text": "Out of character", "ooc": True},
            False,
            "transcript",
            False,
        ),
        ("utterance", {"text": "Retracted"}, True, "transcript", False),
        ("action", {"text": "Private action"}, False, "event", False),
        (
            "handout",
            {"title": "Shared handout", "markdown": "Read this"},
            False,
            "event",
            True,
        ),
        ("handout", {"text": "Legacy handout"}, False, "event", False),
        ("narration", {}, False, "event", False),
        ("utterance", {"text": "Wrong embedding kind"}, False, "event", False),
    ],
)
def test_only_eligible_live_events_and_transcripts_return(
    harness, kind, body, retracted, embedding_kind, visible
):
    h = harness
    row = SessionEvent(
        id=str(uuid4()),
        campaign_id=h.rows["campaign"].id,
        session_id=h.rows["campaign_session"].id,
        seq=90,
        kind=kind,
        audience="table",
        body=body,
        retracted_at=datetime.now(UTC) if retracted else None,
    )
    vector = Embedding(
        embeddable_kind=embedding_kind,
        embeddable_id=row.id,
        model="test",
        dim=1024,
        vector=[0.0] * 1024,
        **audience_columns(row),
    )
    h.session.add_all([row, vector])
    h.session.commit()
    with TestClient(h.app()) as client:
        result = request(client, h, "player_a").json()
    assert (row.id in {hit["id"] for hit in result}) == visible


def test_missing_sources_and_revoked_grants_fail_closed(harness):
    h = harness
    h.session.delete(h.rows["grant_a_only"])
    h.rows["embedding_note_shared"].embeddable_id = str(uuid4())
    h.rows["embedding_event_table"].embeddable_id = str(uuid4())
    h.session.commit()
    with TestClient(h.app()) as client:
        response = request(client, h, "player_a")
    assert response.status_code == 200
    for key in ("a_only", "note_shared", "event_table"):
        assert h.rows[key].id not in response.text


def test_grouped_reveal_drops_retracted_and_name_only_items(harness):
    h = harness
    row = h.rows["reveal_partial"]
    row.body = {
        "reveals": [
            row.body["reveals"][0],
            h.rows["reveal_name_only"].body["reveals"][0],
            h.rows["reveal_b"].body["reveals"][0],
        ],
        "retracted_entity_ids": [h.rows["b_only"].id],
    }
    h.session.commit()
    member = h.rows["member_player_a"]
    result = search.search_knowledge(
        h.session,
        FakeEmbedClient(),
        h.rows["campaign"].id,
        member.player_character_id,
        member,
        "knowledge",
        50,
    )
    hit = next(hit for hit in result if hit["id"] == row.id)
    assert h.rows["grant_partial"].revealed_details["secret"] in hit["preview"]
    assert h.rows["name_only"].name not in hit["preview"]
    assert h.rows["reveal_b"].body["reveals"][0]["text"] not in hit["preview"]


def book_page(h, content):
    book = Book(id="clockwork-book", display_name="Tales")
    page = KnowledgeChunk(book_id=book.id, chunk_ref="p1", seq=0, content=content)
    h.session.add_all([book, page])
    return page


@pytest.mark.parametrize(
    "embedder",
    [
        lambda: EmbeddingClient(base_url=""),
        lambda: EmbeddingClient(base_url=" "),
        FakeEmbedClient,
    ],
)
def test_search_for_a_written_word_preserves_audience(
    harness, caplog, monkeypatch, embedder
):
    """Without the embedder, a search used to answer 500."""
    monkeypatch.delenv("EMBEDDING_URL", raising=False)
    h = harness
    page = book_page(h, "The clockwork bird sings at the inn.")
    # Seed a DM-only private note and a player_a-only note with shared search word.
    dm_note = Note(
        campaign_id=h.rows["campaign"].id,
        author_member_id=h.rows["member_dm"].id,
        kind="dm",
        dm_readable=True,
        title="Clockwork Secret",
        markdown="Hidden clockwork vault behind the throne",
    )
    h.session.add(dm_note)
    h.rows["note_private"].markdown = "Clockwork clues from player A"
    h.rows["note_party"].markdown = "Clockwork tower seen by whole party"
    h.rows["a_only"].name = "Clockwork Agent"
    h.session.commit()

    app = h.app()
    app.dependency_overrides[get_embedding_client] = embedder
    with TestClient(app) as client:
        dm_resp = request(client, h, "dm", q="clockwork")
        a_resp = request(client, h, "player_a", q="clockwork")
        b_resp = request(client, h, "player_b", q="clockwork")

    assert dm_resp.status_code == 200
    assert a_resp.status_code == 200
    assert b_resp.status_code == 200

    dm_ids = {hit["id"] for hit in dm_resp.json()}
    a_ids = {hit["id"] for hit in a_resp.json()}
    b_ids = {hit["id"] for hit in b_resp.json()}

    assert dm_note.id in dm_ids
    assert dm_note.id not in a_ids and dm_note.id not in b_ids
    assert h.rows["note_private"].id in a_ids
    assert (
        h.rows["note_private"].id not in dm_ids
        and h.rows["note_private"].id not in b_ids
    )
    assert h.rows["note_party"].id in a_ids and h.rows["note_party"].id in b_ids
    assert h.rows["a_only"].id in a_ids and h.rows["a_only"].id not in b_ids
    assert page.id in dm_ids & a_ids & b_ids
    # An unset address is the live setting, so it is no fault to log.
    assert not [r for r in caplog.records if r.name == search.__name__]


def lexical_search(h, viewer, q):
    """Search as ``viewer`` with no embedding endpoint, as the live site runs."""
    app = h.app()
    app.dependency_overrides[get_embedding_client] = lambda: EmbeddingClient(
        base_url=""
    )
    with TestClient(app) as client:
        return request(client, h, viewer, q=q, k=10).json()


@pytest.mark.parametrize("viewer", ("dm", "player_a"))
def test_lexical_search_leads_with_the_exact_name(harness, viewer):
    """Twenty earlier names used to push the exact one off the page."""
    h = harness
    for i in range(20):
        h.session.add(Entity(entity_type="creature", name=f"Arctic Wolf {i:02d}"))
    last_id = "ffffffff-ffff-ffff-ffff-ffffffffffff"
    h.session.add(Entity(id=last_id, entity_type="creature", name="Wolf"))
    h.session.commit()

    hits = lexical_search(h, viewer, "wolf")

    assert len(hits) == 10
    assert (hits[0]["name"], hits[0]["score"]) == ("Wolf", 1.0)


def test_lexical_search_reads_past_the_newest_events(harness):
    """A match older than the newest 500 events used to return nothing."""
    h = harness
    session_id = h.rows["campaign_session"].id
    now = datetime.now(UTC)

    def event(age_days, seq, text, **audience):
        return SessionEvent(
            campaign_id=h.rows["campaign"].id,
            session_id=session_id,
            seq=seq,
            kind="utterance",
            author_member_id=h.rows["member_dm"].id,
            created_at=now - timedelta(days=age_days),
            body={"text": text},
            **audience,
        )

    old = event(
        9,
        10_000,
        "The clockwork vault opens",
        audience="pcs",
        audience_pc_ids=[h.rows["character_a"].id],
    )
    h.session.add(old)
    h.session.add_all(
        event(1, 1_000 + i, "Rain falls", audience="table") for i in range(500)
    )
    h.session.commit()

    found = {
        viewer: [hit["id"] for hit in lexical_search(h, viewer, "clockwork")]
        for viewer in ("dm", "player_a", "player_b")
    }
    assert found == {"dm": [old.id], "player_a": [old.id], "player_b": []}


def refuse(text):
    request = httpx.Request("POST", "http://embed.example.test")
    raise httpx.HTTPStatusError(text, request=request, response=httpx.Response(503))


@pytest.mark.parametrize(
    "fault,name",
    [
        (refuse, "HTTPStatusError"),
        (httpx.ConnectError, "ConnectError"),
        (httpx.UnsupportedProtocol, "UnsupportedProtocol"),
        # The client stops the wait, and it does not take an unusable vector.
        (TimeoutError, "TimeoutError"),
        (ValueError, "ValueError"),
    ],
)
def test_search_finds_the_written_word_without_the_embedder(
    harness, caplog, fault, name
):
    h = harness
    page = book_page(h, "The clockwork bird sings at the inn.")
    h.rows["note_private"].markdown = "Clockwork clues from player A"
    h.session.commit()

    class Client:
        base_url = "http://embed.example.test"

        async def embed(self, text):
            raise fault(text)

    app = h.app()
    app.dependency_overrides[get_embedding_client] = Client
    with TestClient(app) as client:
        found = {
            viewer: [
                hit["id"] for hit in request(client, h, viewer, q="clockwork").json()
            ]
            for viewer in ("player_a", "player_b")
        }
    assert found == {
        "player_a": [h.rows["note_private"].id, page.id],
        "player_b": [page.id],
    }
    # The query is private, so the log names only the error.
    logged = [r.getMessage() for r in caplog.records if r.name == search.__name__]
    assert logged == [f"Search without the embedder: {name}"] * 2


def test_a_dns_lookup_that_hangs_does_not_hold_the_search(harness, monkeypatch):
    """No time limit can stop the thread of a lookup, so nothing may wait for it."""
    lookup, release, ended = socket.getaddrinfo, threading.Event(), []

    def hang(host, *args, **kwargs):
        if host not in ("embed.example.test", b"embed.example.test"):
            return lookup(host, *args, **kwargs)
        release.wait(10)
        ended.append(host)
        raise socket.gaierror("no answer")

    monkeypatch.setattr(socket, "getaddrinfo", hang)
    monkeypatch.setattr(inference, "EMBED_QUESTION_SECONDS", 0.1)
    app = harness.app()
    app.dependency_overrides[get_embedding_client] = lambda: EmbeddingClient(
        base_url="http://embed.example.test"
    )
    with TestClient(app) as client:
        response = request(client, harness, "player_a")
    assert (response.status_code, ended) == (200, [])
    release.set()


def test_what_the_members_wrote_leads_the_near_hits(harness):
    """The nearest vectors used to push the exact name off the page."""
    h = harness
    mention = book_page(h, "The clockwork bird sings at the inn.")
    spell = Entity(entity_type="spell", name="Clockwork")
    h.session.add(spell)
    h.rows["note_private"].markdown = "Clockwork clues from player A"
    h.rows["fact_a"].statement = "Keeps a clockwork mouse"
    h.rows["event_character_a"].body = {"text": "The clockwork vault opens"}
    h.rows["chunk_private"].content += " Clockwork."
    h.session.commit()
    own = [h.rows[key].id for key in ("note_private", "fact_a", "event_character_a")]
    near_chunk = h.rows["chunk_private"].id

    with TestClient(h.app()) as client:
        near = request(client, h, "player_a", q="nobody wrote this").json()
        hits = request(client, h, "player_a", q="clockwork").json()
        page = request(client, h, "player_a", q="clockwork", k=3).json()

    ids = [hit["id"] for hit in near]
    assert {*own, near_chunk} <= set(ids) and ids[0] not in own
    assert not {spell.id, mention.id} & set(ids)
    # A row that is written and near comes once. A mention in a book comes last,
    # unless it is near.
    assert [hit["id"] for hit in hits[:4]] == [spell.id, *own]
    assert hits[4:-1] == [hit for hit in near if hit["id"] not in own]
    assert hits[-1]["id"] == mention.id
    assert page == hits[:3]


def wolves(h, names, notes):
    """This many names and party notes that hold the word "wolf"."""
    h.session.add_all(
        Entity(entity_type="creature", name=f"Wolf {i:02d}") for i in range(names)
    )
    h.session.add_all(
        Note(
            campaign_id=h.rows["campaign"].id,
            author_member_id=h.rows["member_dm"].id,
            kind="party",
            title=f"Watch {i}",
            markdown="A wolf waits at the gate.",
        )
        for i in range(notes)
    )
    h.session.commit()


@pytest.fixture
def questions(monkeypatch):
    """What the embedder is asked."""
    asked = []
    embed = FakeEmbedClient.embed

    async def record(self, text):
        asked.append(text)
        return await embed(self, text)

    monkeypatch.setattr(FakeEmbedClient, "embed", record)
    return asked


@pytest.mark.parametrize(
    "names,notes,asked",
    [
        (2, 0, ["wolf"]),
        (3, 0, []),
        (4, 0, []),
        (1, 1, ["wolf"]),
        (1, 2, []),
        (0, 3, []),
    ],
)
def test_a_full_page_of_written_hits_asks_no_embedder(
    harness, questions, names, notes, asked
):
    h = harness
    wolves(h, names, notes)
    with TestClient(h.app()) as client:
        hits = request(client, h, "player_a", q=" wolf ", k=3).json()
    assert questions == asked
    assert len(hits) == 3
    assert [hit.get("name", hit["type"]) for hit in hits[: names + notes]] == [
        *(f"Wolf {i:02d}" for i in range(min(names, 3))),
        *["note"] * notes,
    ]


@pytest.mark.parametrize(
    "notes,k,names",
    [(0, 10, 10), (1, 10, 9), (4, 10, 7), (4, 4, 2), (4, 3, 2), (4, 1, 1)],
)
def test_many_names_leave_places_to_what_the_members_wrote(harness, notes, k, names):
    h = harness
    wolves(h, 30, notes)
    with TestClient(h.app()) as client:
        hits = request(client, h, "player_a", q="wolf", k=k).json()
    assert [hit["type"] for hit in hits] == ["entity"] * names + ["note"] * (k - names)


def test_a_common_word_reads_a_limited_number_of_names(harness, monkeypatch):
    h = harness
    wolves(h, 30, 0)
    read, project = [], search.project_entity

    def record(entity, *args, **kwargs):
        read.append(entity.name)
        return project(entity, *args, **kwargs)

    monkeypatch.setattr(search, "project_entity", record)
    assert len(lexical_search(h, "player_a", "wolf")) == 10
    assert read == [f"Wolf {i:02d}" for i in range(20)]


def test_the_word_in_a_title_leads_the_word_in_a_text(harness):
    h = harness
    wolves(h, 0, 2)
    old = h.session.exec(select(Note).where(Note.title == "Watch 0")).one()
    old.title, old.updated_at = "The wolf", datetime.now(UTC) - timedelta(days=9)
    h.session.commit()
    titles = [hit["title"] for hit in lexical_search(h, "player_a", "wolf")]
    assert titles == ["The wolf", "Watch 1"]


def test_a_page_of_mentions_in_books_still_asks_the_embedder(harness, questions):
    """A page can hold a common word and not be about it."""
    h = harness
    book = Book(id="bestiary", display_name="Bestiary")
    h.session.add(book)
    h.session.add_all(
        KnowledgeChunk(
            book_id=book.id, chunk_ref=f"p{i}", seq=i, content="A wolf howls."
        )
        for i in range(3)
    )
    h.session.commit()
    with TestClient(h.app()) as client:
        hits = request(client, h, "player_a", q="wolf", k=3).json()
    assert questions == ["wolf"]
    assert len(hits) == 3
    assert book.id not in [hit.get("book_id") for hit in hits]


def test_the_dm_gets_each_name_with_each_grant(harness):
    """One row for each grant used to fill the page, so names and grants were cut."""
    h = harness
    wolves(h, 8, 0)
    heroes = [
        PlayerCharacter(campaign_id=h.rows["campaign"].id, character_name=f"Hero {i}")
        for i in range(6)
    ]
    h.session.add_all(heroes)
    h.session.flush()
    granted = h.session.exec(select(Entity).where(Entity.name.like("Wolf %"))).all()
    h.session.add_all(
        KnowledgeGrant(
            campaign_id=h.rows["campaign"].id,
            entity_id=wolf.id,
            player_character_id=hero.id,
            grant_scope="full",
        )
        for wolf in granted
        for hero in heroes
    )
    h.session.commit()

    hits = lexical_search(h, "dm", "wolf")

    assert [(hit["name"], len(hit["grants"])) for hit in hits] == [
        (f"Wolf {i:02d}", 6) for i in range(8)
    ]


def test_a_blank_question_finds_nothing(harness, questions):
    with TestClient(harness.app()) as client:
        assert request(client, harness, "player_a", q="  ").json() == []
    assert questions == []


def test_a_disputed_fact_is_no_context(harness):
    h = harness
    h.rows["fact_disputed"].statement = "Keeps a clockwork mouse"
    h.session.commit()
    member = h.rows["member_player_a"]

    class NoEmbedder:
        base_url = ""

    found = {
        for_context: search.search_knowledge(
            h.session,
            NoEmbedder(),
            h.rows["campaign"].id,
            member.player_character_id,
            member,
            "clockwork",
            for_context=for_context,
        )
        for for_context in (False, True)
    }
    assert [hit["id"] for hit in found[False]] == [h.rows["fact_disputed"].id]
    assert found[True] == []


def test_a_search_holds_no_connection_while_the_embedder_works(harness, monkeypatch):
    h = harness
    held = []

    async def embed(self, text):
        held.append(h.session.in_transaction())
        return [0.0] * 1024

    monkeypatch.setattr(FakeEmbedClient, "embed", embed)
    with TestClient(h.app()) as client:
        assert request(client, h, "player_a").json()
    assert held == [False]


def test_a_search_leaves_the_event_loop_to_the_other_requests(harness):
    """The one API pod has one event loop. SQL on it stops each other request."""
    h = harness
    where = set()

    def record(*_):
        try:
            asyncio.get_running_loop()
        except RuntimeError:
            where.add("thread")
        else:
            where.add("event loop")

    sqlalchemy_event.listen(h.session.get_bind(), "before_cursor_execute", record)
    with TestClient(h.app()) as client:
        assert request(client, h, "player_a").json()
    assert where == {"thread"}


def test_vector_search_passes_the_vector_and_its_model_to_knn(harness, monkeypatch):
    h = harness
    captured = {}

    class ModelEmbedClient:
        model = "voyage-4-nano"
        base_url = "http://embed.local"

        async def embed(self, text: str) -> list[float]:
            return [0.5] * 1024

    def spy_knn(session, query_vector, kinds, limit, model=None, where=None):
        captured.update(model=model, vector=query_vector)
        return []

    monkeypatch.setattr(search, "knn_embeddings", spy_knn)
    member = h.rows["member_dm"]
    search.search_knowledge(
        h.session,
        ModelEmbedClient(),
        h.rows["campaign"].id,
        "dm",
        member,
        "dragon",
        10,
    )
    assert captured == {"model": "voyage-4-nano", "vector": [0.5] * 1024}
