"""Grant-scoped retrieval for private chat.

The query embedding and the pgvector kNN are stubbed (SQLite has no
cosine_distance operator, as in grimoire/search_test.py). Every stubbed kNN
returns every entity and the chunk, so only the caller's visibility predicate
decides what reaches the model. Ported from the hub's retrieval tests, plus
the leak matrix over two campaigns.
"""

from __future__ import annotations

from types import SimpleNamespace
from unittest.mock import AsyncMock

import pytest

from grimoire.models import Book, Entity, EntitySpell, KnowledgeChunk
from grimoire.router import _viewer_for_member
from grimoire_chat import retrieval
from grimoire_chat.chat_fixture import chat_world
from grimoire_chat.retrieval import RetrievalScope

CANARIES = {
    "full_a": "CANARY-FULL-A",
    "partial_a": "CANARY-PARTIAL-A",
    "name_only_a": "CANARY-NAME-ONLY-A",
    "secret_b": "CANARY-SECRET-B",
}


@pytest.fixture(name="world")
def world_fixture():
    with chat_world() as world:
        yield world


def _mock_client(vector, model="voyage-4-nano"):
    return SimpleNamespace(embed=AsyncMock(return_value=vector), model=model)


def _hit(kind, embeddable_id, distance):
    return (
        SimpleNamespace(embeddable_kind=kind, embeddable_id=embeddable_id),
        distance,
    )


def _scope(world, role) -> RetrievalScope:
    member = world.rows[f"member_{role}"]
    return RetrievalScope(
        campaign_id=member.campaign_id,
        viewer=_viewer_for_member(world.session, member.campaign_id, member),
        member=member,
    )


def _knn_everything(world):
    keys = ("global", "full_a", "partial_a", "name_only_a", "secret_b")

    def fake_knn(sess, vector, kinds, limit, model=None, where=None):
        hits = [_hit("chunk", world.rows["chunk"].id, 0.05)]
        hits += [
            _hit("entity", world.rows[key].id, 0.1 + i / 100)
            for i, key in enumerate(keys)
        ]
        return hits

    return fake_knn


# What each role may read: (visible entity keys, keys whose detail is hidden).
EXPECTED = {
    "dm": ({"global", "full_a", "partial_a", "name_only_a"}, set()),
    "player_a": ({"global", "full_a", "partial_a"}, {"partial_a"}),
    "player_b": ({"global"}, set()),
    "no_character": ({"global"}, set()),
    "other_dm": ({"global", "secret_b"}, set()),
}


@pytest.mark.asyncio
@pytest.mark.parametrize("role", sorted(EXPECTED))
@pytest.mark.parametrize("query", ["zorvane", "lanterns"])
async def test_retrieval_returns_only_what_the_grants_allow(
    world, monkeypatch, role, query
):
    """Vector hits ("lanterns") and lexical anchors ("zorvane") obey one predicate."""
    monkeypatch.setattr(retrieval, "knn_embeddings", _knn_everything(world))
    passages = await retrieval.retrieve(
        world.session,
        f"tell me about {query}",
        scope=_scope(world, role),
        k=20,
        embed_client=_mock_client([0.1] * 1024),
    )

    visible, hidden_detail = EXPECTED[role]
    ids = {p.ref_id for p in passages if p.kind == "entity"}
    assert ids == {world.rows[key].id for key in visible}
    assert world.rows["chunk"].id in {p.ref_id for p in passages}
    text = " ".join(p.text + p.title for p in passages)
    for key, canary in CANARIES.items():
        if key in visible and key not in hidden_detail:
            assert canary in text, (role, key)
        else:
            assert canary not in text, (role, key)


@pytest.mark.asyncio
async def test_partial_grant_shows_only_revealed_details(world, monkeypatch):
    monkeypatch.setattr(retrieval, "knn_embeddings", _knn_everything(world))
    passages = await retrieval.retrieve(
        world.session,
        "lanterns",
        scope=_scope(world, "player_a"),
        k=20,
        embed_client=_mock_client([0.1] * 1024),
    )
    partial = next(p for p in passages if p.ref_id == world.rows["partial_a"].id)
    assert partial.text == "Zorvane Broker (npc)\nrumour: trades in maps"


@pytest.mark.asyncio
async def test_retrieve_scopes_the_knn_candidates(world, monkeypatch):
    seen = {}

    def fake_knn(sess, vector, kinds, limit, model=None, where=None):
        seen.update(kinds=kinds, limit=limit, model=model, where=where)
        return []

    monkeypatch.setattr(retrieval, "knn_embeddings", fake_knn)
    client = _mock_client([0.1] * 1024, model="voyage-4-nano")

    await retrieval.retrieve(
        world.session,
        "how does grappling work?",
        scope=_scope(world, "player_a"),
        k=6,
        embed_client=client,
    )

    client.embed.assert_awaited_once_with("how does grappling work?")
    # The model space of the stored corpus is passed to knn so the cosine search
    # is restricted to that model (never scored against a mismatched vector).
    assert seen["model"] == "voyage-4-nano"
    assert seen["kinds"] == ("chunk", "entity")
    assert seen["limit"] == 6 * retrieval.OVERFETCH_FACTOR
    # The campaign search's candidate clause narrows the kNN before ranking.
    assert seen["where"] is not None


@pytest.mark.asyncio
async def test_retrieve_maps_chunk_and_entity(world, monkeypatch):
    session = world.session
    session.add(Book(id="phb", display_name="Player's Handbook"))
    chunk = KnowledgeChunk(
        book_id="phb",
        chunk_ref="c1",
        content="Fireball is a 3rd-level evocation spell.",
        section_path="Spells > Fireball",
    )
    entity = Entity(entity_type="spell", name="Fireball", is_global=True)
    session.add(chunk)
    session.add(entity)
    session.commit()
    session.refresh(chunk)
    session.refresh(entity)
    session.add(EntitySpell(entity_id=entity.id, level=3, school="evocation"))
    session.commit()

    def fake_knn(sess, vector, kinds, limit, model=None, where=None):
        return [_hit("chunk", chunk.id, 0.1), _hit("entity", entity.id, 0.3)]

    monkeypatch.setattr(retrieval, "knn_embeddings", fake_knn)

    passages = await retrieval.retrieve(
        session,
        "fireball",
        scope=_scope(world, "player_b"),
        k=6,
        embed_client=_mock_client([0.1] * 1024),
    )

    by_kind = {p.kind: p for p in passages}
    assert "Player's Handbook" in by_kind["chunk"].title
    assert "Fireball" in by_kind["chunk"].title
    assert "Fireball is a 3rd-level" in by_kind["chunk"].text
    assert by_kind["entity"].title == "Fireball (spell)"
    # The compact statblock folds typed detail (level/school) into the text.
    assert "level: 3" in by_kind["entity"].text
    assert "school: evocation" in by_kind["entity"].text


@pytest.mark.asyncio
async def test_retrieve_blank_query_returns_empty_without_embedding(world):
    client = _mock_client([0.1] * 1024)
    scope = _scope(world, "dm")
    assert (
        await retrieval.retrieve(world.session, "   ", scope=scope, embed_client=client)
        == []
    )
    client.embed.assert_not_awaited()


@pytest.mark.asyncio
async def test_retrieve_fails_open_on_embedder_error(world):
    client = SimpleNamespace(
        embed=AsyncMock(side_effect=RuntimeError("embedder down")),
        model="voyage-4-nano",
    )
    scope = _scope(world, "dm")
    assert (
        await retrieval.retrieve(
            world.session, "query", scope=scope, embed_client=client
        )
        == []
    )


@pytest.mark.asyncio
async def test_retrieve_surfaces_named_entity_via_lexical_match(world, monkeypatch):
    # The real "who is Gundren?" miss: the named NPC exists but the pure vector
    # search ranks his siblings above him, so he never reaches the answer.
    session = world.session
    gundren = Entity(entity_type="npc", name="Gundren Rockseeker", is_global=True)
    sibling_a = Entity(entity_type="npc", name="Sildar Hallwinter", is_global=True)
    sibling_b = Entity(entity_type="npc", name="Nundro Rockseeker", is_global=True)
    session.add_all([gundren, sibling_a, sibling_b])
    session.commit()
    for e in (gundren, sibling_a, sibling_b):
        session.refresh(e)

    # Vector search returns ONLY the siblings, never Gundren himself.
    def fake_knn(sess, vector, kinds, limit, model=None, where=None):
        return [_hit("entity", sibling_a.id, 0.1), _hit("entity", sibling_b.id, 0.2)]

    monkeypatch.setattr(retrieval, "knn_embeddings", fake_knn)

    passages = await retrieval.retrieve(
        session,
        "who is Gundren?",
        scope=_scope(world, "player_b"),
        k=6,
        embed_client=_mock_client([0.1] * 1024),
    )

    ids = [p.ref_id for p in passages]
    # The lexical anchor surfaces Gundren and ranks him first, ahead of the
    # vector-only siblings which still appear.
    assert gundren.id in ids
    assert passages[0].ref_id == gundren.id
    assert sibling_a.id in ids
    # The anchor carries the clickable entity_type for the GROUNDED IN chip.
    assert passages[0].entity_type == "npc"


def test_candidate_name_tokens_drops_stopwords_keeps_proper_nouns():
    tokens = retrieval._candidate_name_tokens("Who is Gundren? Tell me about the lair")
    assert "gundren" in tokens
    # Stopwords and sub-3-char tokens are dropped.
    for dropped in ("who", "is", "tell", "me", "about", "the", "lair"):
        assert dropped not in tokens
