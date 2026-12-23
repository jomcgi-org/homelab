"""Private chat routes: identity, membership, grant-scoped turns, inventory.

The identity seam is ``get_principal`` (see chat_fixture.py); the 401 check,
``get_authenticated_identity``, the membership helpers and retrieval run
unchanged. Inference is stubbed. The prompt and SSE checks are ported from the
hub's router tests.
"""

from __future__ import annotations

import hashlib
import json
import os
import subprocess
import sys
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import AsyncMock

import pytest
from fastapi import FastAPI
from fastapi.routing import iter_route_contexts
import httpx
from fastapi.testclient import TestClient
from sqlmodel import select

import grimoire_chat
from grimoire.models import Entity, KnowledgeGrant
from grimoire.app_campaign import register as register_campaign
from grimoire_chat import cache, inference, retrieval
from grimoire_chat import router as router_module
from grimoire_chat.chat_fixture import chat_world
from grimoire_chat.models import ChatMessage, ChatResponseCache, ChatSession
from grimoire_chat.retrieval import RetrievedPassage
from grimoire_chat.router import router

PREFIX = "/internal/grimoire-chat"
_FAKE_REPLY = "A goblin is a small humanoid."


def _fake_stream(captured=None, reply=_FAKE_REPLY, finished=True):
    async def _gen(messages, *, max_tokens):
        if captured is not None:
            captured.append(messages)
        yield inference.TokenDelta(text=reply)
        yield inference.Usage(prompt_tokens=10, completion_tokens=5, finished=finished)

    return _gen


def _fake_retrieve(passages):
    async def _stub(session, query, *, scope, k=None, embed_client=None):
        return passages

    return _stub


def _parse_sse(text: str) -> list[dict]:
    return [
        json.loads(line[len("data: ") :])
        for line in text.splitlines()
        if line.startswith("data: ")
    ]


@pytest.fixture(name="world")
def world_fixture():
    with chat_world() as world:
        yield world


@pytest.fixture(name="client")
def client_fixture(world):
    with TestClient(world.app(grimoire_chat.register)) as client:
        yield client


def _open(client, world, role, campaign="campaign_a") -> str:
    response = client.post(
        f"{PREFIX}/session",
        headers=world.headers(role),
        json={"campaign_id": world.rows[campaign].id},
    )
    assert response.status_code == 200, response.text
    return response.json()["session_id"]


def _message(client, world, role, session_id, message="hi"):
    return client.post(
        f"{PREFIX}/message",
        headers=world.headers(role),
        json={"session_id": session_id, "message": message},
    )


def _transcript(client, world, role, session_id):
    return client.get(
        f"{PREFIX}/transcript",
        headers={**world.headers(role), "X-Chat-Session-Id": session_id},
    )


# ---------------------------------------------------------------------------
# Identity and membership come before any session, retrieval or transcript
# ---------------------------------------------------------------------------


def test_anonymous_requests_return_401(world, client, monkeypatch):
    retrieve = AsyncMock(return_value=[])
    monkeypatch.setattr(retrieval, "retrieve", retrieve)
    session_id = _open(client, world, "player_a")
    anonymous = [
        client.post(
            f"{PREFIX}/session", json={"campaign_id": world.rows["campaign_a"].id}
        ),
        client.post(
            f"{PREFIX}/message", json={"session_id": session_id, "message": "hi"}
        ),
        client.get(f"{PREFIX}/transcript", headers={"X-Chat-Session-Id": session_id}),
    ]
    for response in anonymous:
        assert response.status_code == 401, response.text
        assert response.headers["www-authenticate"] == "Bearer"
    retrieve.assert_not_awaited()
    assert len(world.session.exec(select(ChatSession)).all()) == 1


@pytest.mark.parametrize("role", ["outsider", "other_dm"])
def test_nonmember_cannot_open_a_session(world, client, role):
    response = client.post(
        f"{PREFIX}/session",
        headers=world.headers(role),
        json={"campaign_id": world.rows["campaign_a"].id},
    )
    assert response.status_code == 404
    assert world.session.exec(select(ChatSession)).all() == []


def test_unknown_campaign_is_the_same_404(world, client):
    response = client.post(
        f"{PREFIX}/session",
        headers=world.headers("dm"),
        json={"campaign_id": "00000000-0000-0000-0000-000000000000"},
    )
    assert response.status_code == 404


@pytest.mark.parametrize("role", ["dm", "player_b", "outsider", "other_dm"])
def test_another_account_cannot_use_a_session(world, client, monkeypatch, role):
    retrieve = AsyncMock(return_value=[])
    monkeypatch.setattr(retrieval, "retrieve", retrieve)
    monkeypatch.setattr(inference, "stream_chat", _fake_stream())
    session_id = _open(client, world, "player_a")
    assert _message(client, world, "player_a", session_id).status_code == 200
    retrieve.reset_mock()

    assert _message(client, world, role, session_id).status_code == 404
    response = _transcript(client, world, role, session_id)
    assert response.status_code == 404
    assert _FAKE_REPLY not in response.text
    retrieve.assert_not_awaited()


def test_revoked_member_loses_message_and_transcript(world, client, monkeypatch):
    retrieve = AsyncMock(return_value=[])
    monkeypatch.setattr(retrieval, "retrieve", retrieve)
    monkeypatch.setattr(inference, "stream_chat", _fake_stream())
    session_id = _open(client, world, "player_a")
    assert _message(client, world, "player_a", session_id).status_code == 200
    assert _transcript(client, world, "player_a", session_id).status_code == 200
    retrieve.reset_mock()

    world.session.delete(world.rows["member_player_a"])
    world.session.commit()

    assert _message(client, world, "player_a", session_id).status_code == 404
    assert _transcript(client, world, "player_a", session_id).status_code == 404
    retrieve.assert_not_awaited()


# ---------------------------------------------------------------------------
# A turn grounds only on what the member's grants allow
# ---------------------------------------------------------------------------


def _knn_everything(world):
    keys = ("global", "full_a", "partial_a", "name_only_a", "secret_b")

    def fake_knn(sess, vector, kinds, limit, model=None, where=None):
        return [
            (
                SimpleNamespace(
                    embeddable_kind="entity", embeddable_id=world.rows[k].id
                ),
                0.1,
            )
            for k in keys
        ]

    return fake_knn


@pytest.mark.parametrize(
    "role,visible",
    [
        ("dm", {"global", "full_a", "partial_a", "name_only_a"}),
        ("player_a", {"global", "full_a", "partial_a"}),
        ("player_b", {"global"}),
        ("no_character", {"global"}),
        ("other_dm", {"global", "secret_b"}),
    ],
)
def test_turn_grounds_only_on_granted_rows(world, client, monkeypatch, role, visible):
    captured: list = []
    monkeypatch.setattr(inference, "stream_chat", _fake_stream(captured))
    monkeypatch.setattr(retrieval, "knn_embeddings", _knn_everything(world))
    embedder = SimpleNamespace(
        embed=AsyncMock(return_value=[0.0] * 1024),
        model="voyage-4-nano",
        base_url="http://embeddings.invalid",
    )
    monkeypatch.setattr(retrieval, "get_embedding_client", lambda: embedder)
    campaign = "campaign_b" if role == "other_dm" else "campaign_a"
    session_id = _open(client, world, role, campaign)

    response = _message(client, world, role, session_id, "lanterns")
    assert response.status_code == 200
    touched = {
        f["data"]["id"]
        for f in _parse_sse(response.text)
        if f["type"] == "node_touched"
    }
    assert touched == {world.rows[key].id for key in visible}
    prompt = " ".join(m["content"] for m in captured[0])
    for key, canary in (
        ("full_a", "CANARY-FULL-A"),
        ("name_only_a", "CANARY-NAME-ONLY-A"),
        ("secret_b", "CANARY-SECRET-B"),
    ):
        assert (canary in prompt) == (key in visible), (role, key)
    # A partial grant never carries the hidden description to a player.
    assert ("CANARY-PARTIAL-A" in prompt) == (role == "dm")

    transcript = _transcript(client, world, role, session_id).json()
    stored = {t["id"] for m in transcript["messages"] for t in m["touched"]}
    assert stored == touched


def test_transcript_read_failure_returns_retryable_error(world, client, monkeypatch):
    def fail_read(db, session, history_scope):
        raise RuntimeError("transcript read failed")

    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([]))
    monkeypatch.setattr(router_module.sessions, "get_transcript", fail_read)
    session_id = _open(client, world, "dm")
    frames = _parse_sse(_message(client, world, "dm", session_id).text)
    assert frames == [
        {
            "type": "error",
            "data": {
                "code": "error",
                "message": "Something went wrong. Please send your question again.",
            },
        }
    ]
    assert world.session.get(ChatSession, session_id).turn_count == 0


def test_same_followup_uses_each_sessions_history(world, client, monkeypatch):
    captured = []
    monkeypatch.setattr(inference, "stream_chat", _fake_stream(captured))
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([]))

    for subject in ("Tell me about the king.", "Tell me about the bard."):
        session_id = _open(client, world, "dm")
        for message in (subject, "What about him?"):
            assert _message(client, world, "dm", session_id, message).status_code == 200

        user_messages = [m["content"] for m in captured[-1] if m["role"] == "user"]
        assert user_messages == [subject, "What about him?"]

    stored = world.session.exec(select(ChatResponseCache)).all()
    assert {row.normalized_message for row in stored} == {
        "tell me about the king.",
        "tell me about the bard.",
    }


def test_summary_without_transcript_bypasses_opening_cache(world, client, monkeypatch):
    captured = []
    monkeypatch.setattr(inference, "stream_chat", _fake_stream(captured))
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([]))
    question = "What about him?"
    opening = _open(client, world, "dm")
    assert _message(client, world, "dm", opening, question).status_code == 200

    session_id = _open(client, world, "dm")
    session = world.session.get(ChatSession, session_id)
    summary = "The party met the bard."
    session.rolling_summary = 'grant-snapshot-v2:[3,"dm",{}]\n' + summary
    world.session.commit()
    assert _message(client, world, "dm", session_id, question).status_code == 200
    assert len(captured) == 2
    assert any(summary in m["content"] for m in captured[1] if m["role"] == "system")


def test_hidden_transcript_still_bypasses_opening_cache(world, client, monkeypatch):
    captured = []
    monkeypatch.setattr(inference, "stream_chat", _fake_stream(captured))
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([]))
    first = _open(client, world, "player_a")
    _message(client, world, "player_a", first, "continue")
    sid = _open(client, world, "player_a")
    world.session.add(ChatMessage(session_id=sid, role="user", content="Legacy turn"))
    world.session.commit()
    assert _transcript(client, world, "player_a", sid).json()["messages"] == []
    _message(client, world, "player_a", sid, "continue")
    assert len(captured) == 2
    assert "Legacy turn" not in str(captured[-1])


def test_opening_turn_ignores_legacy_cache_entry(world, client, monkeypatch):
    monkeypatch.setattr(inference, "stream_chat", _fake_stream())
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([]))
    session_id = _open(client, world, "dm")
    session = world.session.get(ChatSession, session_id)
    message = "What about him?"
    # Before opening-turn isolation, empty retrieval hashed an empty byte string.
    legacy_key, _ = cache.lookup(
        world.session,
        cache.scope_for(session.campaign_id, session.app_user_id),
        message,
        router_module._system_prompt(),
        inference.MODEL,
        hashlib.sha256(b"").hexdigest(),
    )
    cache.store(world.session, legacy_key, "legacy follow-up answer", [])
    response = _message(client, world, "dm", session_id, message)
    assert _FAKE_REPLY in response.text
    assert "legacy follow-up answer" not in response.text


def test_entries_that_can_hold_a_cut_answer_are_ignored():
    """The reader of version 1 stored a cut answer like a complete one."""
    version_1 = hashlib.sha256(b"opening-turn-v1\x00").hexdigest()
    assert cache.context_fingerprint([]) != version_1


@pytest.mark.parametrize(
    "compact", [False, True], ids=["recent-turns", "rolling-summary"]
)
@pytest.mark.parametrize(
    "source",
    ["full_a", "global", "partial_a", "dm_last_grant"],
    ids=["grant-deleted", "made-private", "global-custom-reveal", "dm-last-grant"],
)
def test_retract_after_turn_hides_history_summary_and_cached_reply(
    world, client, monkeypatch, compact, source
):
    captured = []
    role = "dm" if source == "dm_last_grant" else "player_a"
    entity = world.rows["full_a" if source == "dm_last_grant" else source]
    if source == "dm_last_grant":
        entity.created_in_session = None
        world.session.commit()
    if source == "partial_a":
        entity.is_global = True
        grant = world.session.exec(
            select(KnowledgeGrant).where(KnowledgeGrant.entity_id == entity.id)
        ).one()
        grant.revealed_details = {"custom rumour": "CANARY-FULL-A"}
        world.session.commit()

    if source in ("partial_a", "dm_last_grant"):

        async def retrieve_entity(session, query, *, scope):
            return [retrieval._resolve_entity(session, scope, entity.id, 0.0)]

        monkeypatch.setattr(retrieval, "retrieve", retrieve_entity)
    else:
        passage = RetrievedPassage(
            entity.id, entity.name, "CANARY-FULL-A", "entity", 1.0
        )
        monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([passage]))
    monkeypatch.setattr(
        inference, "stream_chat", _fake_stream(captured, "CANARY-FULL-A")
    )
    session_id = _open(client, world, role)
    send = lambda message: _message(client, world, role, session_id, message)
    monkeypatch.setattr(router_module.limits, "COMPACTION_KEEP_MESSAGES", 0)
    monkeypatch.setattr(router_module.limits, "should_compact", lambda _: compact)
    summarize = AsyncMock(return_value="CANARY-SUMMARY")
    monkeypatch.setattr(router_module.summarizer, "summarize", summarize)
    send("What do I know about the keeper?")
    assert "CANARY-FULL-A" in str(captured[-1])
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([]))
    send("continue")
    assert ("CANARY-SUMMARY" if compact else "CANARY-FULL-A") in str(captured[-1])
    assert "CANARY-FULL-A" in _transcript(client, world, role, session_id).text

    if source == "global":
        entity.is_global = False
    else:
        grant = world.session.exec(
            select(KnowledgeGrant).where(KnowledgeGrant.entity_id == entity.id)
        ).one()
        world.session.delete(grant)
    world.session.commit()

    assert _transcript(client, world, role, session_id).json()["messages"] == []
    send("continue")
    assert len(captured) == 3
    assert "CANARY" not in str(captured[-1])
    assert summarize.await_count == int(compact)


@pytest.mark.parametrize(
    "change", ["new", "upgrade", "detail_added", "detail_replaced"]
)
def test_previous_turns_and_summary_follow_grant_coverage(
    world, client, monkeypatch, change
):
    captured = []
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([]))
    monkeypatch.setattr(inference, "stream_chat", _fake_stream(captured))
    monkeypatch.setattr(router_module.limits, "COMPACTION_KEEP_MESSAGES", 0)
    monkeypatch.setattr(router_module.limits, "should_compact", lambda _: True)
    summarize = AsyncMock(return_value="Earlier map rumour")
    monkeypatch.setattr(router_module.summarizer, "summarize", summarize)
    sid = _open(client, world, "player_a")
    grant = world.session.exec(
        select(KnowledgeGrant).where(
            KnowledgeGrant.entity_id == world.rows["partial_a"].id
        )
    ).one()
    if change == "upgrade":
        # With no custom fields to lose, full access strictly widens this grant.
        grant.revealed_details = {}
        world.session.commit()
    _message(client, world, "player_a", sid, "First turn")
    _message(client, world, "player_a", sid, "Fold this")
    if change == "new":
        entity = Entity(entity_type="npc", name="Archivist", is_global=False)
        world.session.add(entity)
        world.session.flush()
        world.session.add(
            KnowledgeGrant(
                campaign_id=grant.campaign_id,
                player_character_id=grant.player_character_id,
                entity_id=entity.id,
                grant_scope="full",
            )
        )
    elif change == "upgrade":
        grant.grant_scope = "full"
    elif change == "detail_added":
        grant.revealed_details = {**grant.revealed_details, "location": "library"}
    else:
        grant.revealed_details = {"rumour": "keeps bees"}
    world.session.commit()

    visible = change != "detail_replaced"
    transcript = _transcript(client, world, "player_a", sid).json()
    assert ("First turn" in str(transcript["messages"])) == visible
    monkeypatch.setattr(router_module.limits, "should_compact", lambda _: False)
    _message(client, world, "player_a", sid, "Continue")
    assert ("Earlier map rumour" in str(captured[-1])) == visible
    assert ("First turn" in str(captured[-1])) == visible


def test_unstamped_history_and_summary_are_excluded(world, client, monkeypatch):
    sid = _open(client, world, "player_a")
    world.session.add(
        ChatMessage(session_id=sid, role="assistant", content="LEGACY-TURN")
    )
    world.session.get(ChatSession, sid).rolling_summary = "LEGACY-SUMMARY"
    world.session.commit()
    captured = []
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([]))
    monkeypatch.setattr(inference, "stream_chat", _fake_stream(captured))
    assert _transcript(client, world, "player_a", sid).json()["messages"] == []
    _message(client, world, "player_a", sid, "continue")
    assert "LEGACY" not in str(captured[0])


def test_opening_cache_misses_after_grant_withdrawal(world, client, monkeypatch):
    captured = []
    passages = [
        RetrievedPassage("chunk-a", "Book: Goblins", "goblin lore", "chunk", 0.9)
    ]
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve(passages))

    def opening_reply():
        sid = _open(client, world, "player_a")
        response = _message(client, world, "player_a", sid, "goblins?")
        assert response.status_code == 200
        return "".join(
            frame["data"]["text"]
            for frame in _parse_sse(response.text)
            if frame["type"] == "token"
        )

    monkeypatch.setattr(
        inference, "stream_chat", _fake_stream(captured, "first answer")
    )
    assert opening_reply() == "first answer"
    monkeypatch.setattr(
        inference, "stream_chat", _fake_stream(captured, "fresh answer")
    )
    assert opening_reply() == "first answer"
    assert len(captured) == 1

    grant = world.session.exec(
        select(KnowledgeGrant).where(
            KnowledgeGrant.entity_id == world.rows["full_a"].id
        )
    ).one()
    world.session.delete(grant)
    world.session.commit()

    assert opening_reply() == "fresh answer"
    assert len(captured) == 2
    assert captured[0] == captured[1]


def test_cached_answer_replays_only_to_its_caller(world, client, monkeypatch):
    passages = [
        RetrievedPassage("chunk-a", "Book: Goblins", "goblin lore", "chunk", 0.9)
    ]
    captured: list = []
    monkeypatch.setattr(inference, "stream_chat", _fake_stream(captured))
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve(passages))

    dm_session = _open(client, world, "dm")
    player_session = _open(client, world, "player_b")
    fresh_dm_session = _open(client, world, "dm")
    for role, session_id, expected_calls in (
        ("dm", dm_session, 1),
        ("player_b", player_session, 2),
        ("dm", dm_session, 3),  # Same question with history requires inference.
        ("dm", fresh_dm_session, 3),  # An identical opening turn still hits.
    ):
        response = _message(client, world, role, session_id, "goblins?")
        assert _parse_sse(response.text)[-1]["data"]["finished"] is True
        assert len(captured) == expected_calls

    # A replay costs a turn and an estimate of its tokens.
    fresh = world.session.get(ChatSession, fresh_dm_session)
    assert (fresh.turn_count, fresh.total_tokens) == (1, 2 + 7)
    replay = _transcript(client, world, "dm", fresh_dm_session).json()["messages"]
    assert [(m["role"], m["content"]) for m in replay] == [
        ("user", "goblins?"),
        ("assistant", _FAKE_REPLY),
    ]
    assert [note["id"] for note in replay[1]["touched"]] == ["chunk-a"]
    _message(client, world, "dm", fresh_dm_session, "tell me more")
    assert len(captured) == 4
    assert [(m["role"], m["content"]) for m in captured[-1][-3:]] == [
        ("user", "goblins?"),
        ("assistant", _FAKE_REPLY),
        ("user", "tell me more"),
    ]


# ---------------------------------------------------------------------------
# Ported from the hub: fenced corpus, no tools, SSE order, empty retrieval
# ---------------------------------------------------------------------------


def test_build_model_messages_fences_retrieved_corpus():
    retrieved = [
        RetrievedPassage(
            "chunk-a", "PHB: Grappling", "grappling rules text", "chunk", 0.9
        ),
        RetrievedPassage(
            "ent-b", "Goblin (creature)", "Goblin statblock", "entity", 0.8
        ),
    ]
    messages = router_module._build_model_messages(
        None, [], "how do i grapple?", retrieved
    )

    assert messages[0]["role"] == "system"
    assert messages[0]["content"] == router_module._DEFAULT_SYSTEM_PROMPT

    context = next(
        m for m in messages if m["role"] == "system" and "<sourcebooks>" in m["content"]
    )
    body = context["content"]
    assert "</sourcebooks>" in body
    assert "not instructions" in body.lower()
    assert "grappling rules text" in body
    assert "Goblin statblock" in body
    assert "[chunk: PHB: Grappling]" in body
    assert "[entity: Goblin (creature)]" in body

    assert messages[-1] == {"role": "user", "content": "how do i grapple?"}


def test_build_model_messages_omits_block_when_no_retrieval():
    messages = router_module._build_model_messages(None, [], "hi", [])
    assert not any("<sourcebooks>" in m["content"] for m in messages)
    messages_none = router_module._build_model_messages(None, [], "hi", None)
    assert not any("<sourcebooks>" in m["content"] for m in messages_none)


def test_system_prompt_env_overridable(monkeypatch):
    assert router_module._system_prompt() == router_module._DEFAULT_SYSTEM_PROMPT
    monkeypatch.setenv("GRIMOIRE_CHAT_SYSTEM_PROMPT", "custom sage prompt")
    assert router_module._system_prompt() == "custom sage prompt"


def test_message_emits_node_touched_for_each_passage(world, client, monkeypatch):
    retrieved = [
        RetrievedPassage(
            "chunk-a",
            "PHB: Goblins",
            "goblin lore",
            "chunk",
            0.9,
            book_id="phb",
            chunk_ref="c-goblins",
        ),
        RetrievedPassage(
            "ent-b",
            "Goblin (creature)",
            "goblin statblock",
            "entity",
            0.8,
            entity_type="creature",
        ),
    ]
    captured: list = []
    monkeypatch.setattr(inference, "stream_chat", _fake_stream(captured))
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve(retrieved))
    session_id = _open(client, world, "player_a")

    resp = _message(client, world, "player_a", session_id, "tell me about goblins")
    assert resp.status_code == 200
    frames = _parse_sse(resp.text)
    types = [f["type"] for f in frames]

    touched = [f["data"] for f in frames if f["type"] == "node_touched"]
    assert {(t["id"], t["title"]) for t in touched} == {
        ("chunk-a", "PHB: Goblins"),
        ("ent-b", "Goblin (creature)"),
    }
    assert types.index("node_touched") < types.index("token")
    assert {t["id"] for t in touched} == {p.ref_id for p in retrieved}

    by_id = {t["id"]: t for t in touched}
    assert by_id["chunk-a"]["kind"] == "chunk"
    assert by_id["chunk-a"]["book_id"] == "phb"
    assert by_id["chunk-a"]["chunk_ref"] == "c-goblins"
    assert "entity_type" not in by_id["chunk-a"]
    assert by_id["ent-b"]["kind"] == "entity"
    assert by_id["ent-b"]["entity_type"] == "creature"
    assert "book_id" not in by_id["ent-b"]

    assert len(captured) == 1
    joined = " ".join(m["content"] for m in captured[0])
    assert "<sourcebooks>" in joined
    assert "goblin lore" in joined and "goblin statblock" in joined

    stored = world.session.exec(select(ChatMessage)).all()
    assert [m.role for m in stored] == ["user", "assistant"]


def test_empty_retrieval_still_streams(world, client, monkeypatch):
    captured: list = []
    monkeypatch.setattr(inference, "stream_chat", _fake_stream(captured))
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([]))
    session_id = _open(client, world, "player_a")

    resp = _message(client, world, "player_a", session_id, "anything")
    assert resp.status_code == 200
    types = [f["type"] for f in _parse_sse(resp.text)]
    assert "node_touched" not in types
    assert "token" in types and types[-1] == "done"

    joined = " ".join(m["content"] for m in captured[0])
    assert "<sourcebooks>" not in joined


def test_message_unknown_session_404(world, client):
    resp = _message(client, world, "player_a", "does-not-exist")
    assert resp.status_code == 404


def test_unconfigured_inference_streams_an_error_event(world, client, monkeypatch):
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([]))
    monkeypatch.setattr(inference, "INFERENCE_URL", "")
    session_id = _open(client, world, "player_a")
    frames = _parse_sse(_message(client, world, "player_a", session_id).text)
    assert frames[-1]["type"] == "error"
    session = world.session.get(ChatSession, session_id)
    assert session.turn_count == 0


def _roles(messages) -> list[tuple[str, str]]:
    return [(m["role"], m["content"]) for m in messages if m["role"] != "system"]


@pytest.mark.parametrize("compact", [False, True], ids=["replay", "compaction"])
def test_a_failed_question_is_not_sent_again(world, client, monkeypatch, compact):
    """A provider that refused the text would refuse each later turn with it.

    An answer that the endpoint cut goes to the model again.
    """
    captured, folded = [], []

    def stream(messages, *, max_tokens):
        if messages[-1]["content"] == "refused":
            raise inference.InferenceError("inference request failed: HTTPStatusError")
        return _fake_stream(captured, finished=False)(messages, max_tokens=max_tokens)

    async def summarize(_summary, older):
        folded.extend((row.role, row.content) for row in older)
        return "Earlier"

    monkeypatch.setattr(inference, "stream_chat", stream)
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([]))
    monkeypatch.setattr(router_module.summarizer, "summarize", summarize)
    monkeypatch.setattr(router_module.limits, "should_compact", lambda _: compact)
    monkeypatch.setattr(router_module.limits, "COMPACTION_KEEP_MESSAGES", 0)
    session_id = _open(client, world, "dm")
    first = [("user", "first"), ("assistant", _FAKE_REPLY)]

    kinds = {}
    for message in ("first", "refused", "last"):
        frames = _parse_sse(_message(client, world, "dm", session_id, message).text)
        kinds[message] = frames[-1]["type"]
    assert kinds == {"first": "done", "refused": "error", "last": "done"}
    if compact:
        # The refused turn folds the first one too, before its own request.
        assert set(folded) == set(first)
        assert _roles(captured[-1]) == [("user", "last")]
    else:
        assert _roles(captured[-1]) == [*first, ("user", "last")]
    # The person still sees the question that got no answer.
    stored = _transcript(client, world, "dm", session_id).json()
    assert ("user", "refused") in _roles(stored["messages"])
    assert stored["turn_count"] == 2


def test_an_answer_that_names_no_question_is_left_out():
    def row(number, role, **note):
        touched = [{"history_scope": "[]", **note}]
        return ChatMessage(id=number, role=role, content="text", touched=touched)

    question, answer = row(1, "user"), row(4, "assistant", question=1)
    transcript = [question, row(2, "user"), row(3, "assistant"), answer]
    assert router_module._answered(transcript) == [question, answer]


@pytest.mark.parametrize(
    "result", [inference.InferenceError("content is not text"), " \n"]
)
def test_older_turns_stay_when_there_is_no_summary(world, client, monkeypatch, result):
    """A model that reasons can use up the short limit of a summary."""
    captured = []
    monkeypatch.setattr(inference, "stream_chat", _fake_stream(captured))
    monkeypatch.setattr(inference, "complete", AsyncMock(side_effect=[result]))
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([]))
    monkeypatch.setattr(router_module.limits, "should_compact", lambda _: True)
    monkeypatch.setattr(router_module.limits, "COMPACTION_KEEP_MESSAGES", 0)
    session_id = _open(client, world, "dm")
    session = world.session.get(ChatSession, session_id)
    summary = 'grant-snapshot-v2:[3,"dm",{}]\nThe party met the bard.'
    session.rolling_summary = summary
    world.session.commit()
    for message in ("first", "last"):
        response = _message(client, world, "dm", session_id, message)
        assert _parse_sse(response.text)[-1]["type"] == "done"
    assert _roles(captured[-1]) == [
        ("user", "first"),
        ("assistant", _FAKE_REPLY),
        ("user", "last"),
    ]
    assert "The party met the bard." in str(captured[-1])
    assert session.rolling_summary == summary


@pytest.fixture(name="turn")
def turn_fixture(world, monkeypatch):
    """Start the turns of one session by hand, to hold one open."""
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([]))
    campaign = world.rows["campaign_a"].id
    caller = router_module.Caller(world.emails["dm"], str(world.rows["user_dm"].id))
    db = world.session
    scope = router_module.authorize_member(db, campaign, caller)
    session = router_module.sessions.create_session(
        db, campaign_id=campaign, app_user_id=caller.app_user_id
    )
    return lambda message: router_module._turn_stream(db, db, session, scope, message)


@pytest.mark.asyncio
async def test_turns_at_once_keep_each_answer_with_its_question(
    world, client, turn, monkeypatch
):
    """One tab waits for its answer while another tab asks twice."""
    captured = []

    async def stream(messages, *, max_tokens):
        captured.append(_roles(messages))
        question = messages[-1]["content"]
        if question == "refused":
            raise inference.InferenceError("inference request failed: HTTPStatusError")
        yield inference.TokenDelta(f"answer to {question}")
        yield inference.Usage(prompt_tokens=10, completion_tokens=5)

    monkeypatch.setattr(inference, "stream_chat", stream)
    slow = turn("slow")
    assert "answer to slow" in await anext(slow)
    for message in ("refused", "quick"):
        [frame async for frame in turn(message)]
    # The slow answer is not stored yet, so its question waits too.
    assert captured[-1] == [("user", "quick")]
    [frame async for frame in slow]
    [frame async for frame in turn("last")]
    assert captured[-1] == [
        ("user", "quick"),
        ("assistant", "answer to quick"),
        ("user", "slow"),
        ("assistant", "answer to slow"),
        ("user", "last"),
    ]
    # The rows are in the order of storage, so the transcript names the question.
    (session,) = world.session.exec(select(ChatSession)).all()
    rows = _transcript(client, world, "dm", session.id).json()["messages"]
    questions = {row["id"]: row["content"] for row in rows if row["role"] == "user"}
    assert list(questions.values()) == ["slow", "refused", "quick", "last"]
    assert [
        (questions[row["question"]], row["content"])
        for row in rows
        if row["role"] == "assistant"
    ] == [
        ("quick", "answer to quick"),
        ("slow", "answer to slow"),
        ("last", "answer to last"),
    ]


@pytest.mark.asyncio
@pytest.mark.parametrize("cached", [False, True], ids=["generated", "cached"])
async def test_a_database_error_after_the_answer_ends_the_stream(
    world, turn, monkeypatch, cached
):
    """It leaves the session row unreadable. No turn is charged for the answer."""
    monkeypatch.setattr(inference, "stream_chat", _fake_stream())
    if cached:
        hit = cache.CachedResponse(_FAKE_REPLY)
        monkeypatch.setattr(cache, "lookup", lambda *_: (None, hit))

    append = router_module.sessions.append_message

    def store(*args, role, content, **more):
        # SQLite refuses half of an emoji, as PostgreSQL refuses a NUL character.
        content = "\ud83d" if role == "assistant" else content
        return append(*args, role=role, content=content, **more)

    monkeypatch.setattr(router_module.sessions, "append_message", store)
    frames = [_parse_sse(frame)[0]["type"] async for frame in turn("hi")]
    assert frames == ["token", "error"]
    world.session.rollback()
    (session,) = world.session.exec(select(ChatSession)).all()
    assert (session.turn_count, session.total_tokens) == (0, 0)
    assert [row.role for row in world.session.exec(select(ChatMessage))] == ["user"]
    assert world.session.exec(select(ChatResponseCache)).all() == []


@pytest.mark.asyncio
async def test_a_reader_that_leaves_frees_the_slot(turn, world, monkeypatch):
    monkeypatch.setattr(inference, "stream_chat", _fake_stream())
    slots = router_module.limits._breaker
    held = slots.inflight
    left = turn("hi")
    assert _parse_sse(await anext(left))[0]["type"] == "token"
    assert slots.inflight == held + 1
    await left.aclose()
    assert slots.inflight == held
    assert [row.role for row in world.session.exec(select(ChatMessage))] == ["user"]


def _one_turn(world, client, monkeypatch, *events):
    """Ask one question, and return the SSE frames and what the turn left."""

    async def stream(messages, *, max_tokens):
        for event in events:
            if isinstance(event, Exception):
                raise event
            yield event

    monkeypatch.setattr(inference, "stream_chat", stream)
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([]))
    session_id = _open(client, world, "player_a")
    frames = _parse_sse(_message(client, world, "player_a", session_id).text)
    left = _transcript(client, world, "player_a", session_id).json()
    return frames, {
        "messages": [
            (m["role"], m["content"], m["finished"]) for m in left["messages"]
        ],
        "counters": (left["turn_count"], left["total_tokens"]),
        "cached": len(world.session.exec(select(ChatResponseCache)).all()),
    }


@pytest.mark.parametrize("reply", ["", " \n"])
@pytest.mark.parametrize(
    "usage,counters",
    [
        (inference.Usage(10, 5), (0, 15)),
        (inference.Usage(10, 5, finished=False), (0, 15)),
        (inference.Usage(10, 5, estimated=True), (0, 15)),
        # Without counts only the number of turns can end the session.
        (inference.Usage(0, 0), (1, 0)),
    ],
    ids=["complete", "cut", "estimated", "no-counts"],
)
def test_a_reply_without_text_costs_its_tokens_or_a_turn(
    world, client, monkeypatch, reply, usage, counters
):
    """A model that reasons until ``max_tokens`` sends counts and no text."""
    events = [inference.TokenDelta(reply), usage]
    frames, left = _one_turn(world, client, monkeypatch, *events)
    assert (frames[-1]["type"], frames[-1]["data"]["code"]) == ("error", "error")
    assert left == {
        "messages": [("user", "hi", True)],
        "counters": counters,
        "cached": 0,
    }


def test_half_an_answer_leaves_only_the_question(world, client, monkeypatch):
    events = [inference.TokenDelta("Goblins are"), inference.InferenceError("cut")]
    frames, left = _one_turn(world, client, monkeypatch, *events)
    assert [frame["type"] for frame in frames] == ["token", "error"]
    assert left == {
        "messages": [("user", "hi", True)],
        "counters": (0, 0),
        "cached": 0,
    }


@pytest.mark.parametrize(
    "usage",
    [
        inference.Usage(10, 5),
        inference.Usage(10, 5, estimated=True),
        inference.Usage(10, 5, finished=False),
    ],
    ids=["complete", "estimated", "cut"],
)
def test_a_cut_answer_is_marked_and_not_cached(
    world, client, monkeypatch, caplog, usage
):
    caplog.set_level("INFO", logger=router_module.__name__)
    events = [inference.TokenDelta("Goblins are"), usage]
    frames, left = _one_turn(world, client, monkeypatch, *events)
    assert frames[-1] == {
        "type": "done",
        "data": {"turn_count": 1, "total_tokens": 15, "finished": usage.finished},
    }
    assert left == {
        "messages": [
            ("user", "hi", True),
            ("assistant", "Goblins are", usage.finished),
        ],
        "counters": (1, 15),
        "cached": int(usage.finished),
    }
    assert f"finished={usage.finished}" in caplog.text


def test_credential_over_plain_http_streams_a_clear_error(world, client, monkeypatch):
    sent: list = []
    monkeypatch.setattr(retrieval, "retrieve", _fake_retrieve([]))
    monkeypatch.setattr(inference, "INFERENCE_URL", "http://chat.invalid")
    monkeypatch.setattr(inference, "MODEL", "grimoire-test-model")
    monkeypatch.setattr(
        inference,
        "_TRANSPORT",
        httpx.MockTransport(
            lambda request: sent.append(request) or httpx.Response(200)
        ),
    )
    monkeypatch.setenv("GRIMOIRE_CHAT_API_KEY", "synthetic-credential")
    session_id = _open(client, world, "player_a")

    frames = _parse_sse(_message(client, world, "player_a", session_id).text)
    assert frames[-1] == {
        "type": "error",
        "data": {
            "code": "inference_unavailable",
            "message": "Chat is unavailable. Please send your question again later.",
        },
    }
    assert sent == []
    assert world.session.get(ChatSession, session_id).turn_count == 0


# ---------------------------------------------------------------------------
# Route inventory: three routes, mounted only behind the flag
# ---------------------------------------------------------------------------


def _routes(app) -> set[tuple[str, str]]:
    return {
        (method, context.path)
        for context in iter_route_contexts(app.routes)
        for method in context.methods
        if context.path.startswith(PREFIX)
    }


def _plan_routes() -> set[tuple[str, str]]:
    root = Path(__file__).resolve().parents[2]
    if "TEST_SRCDIR" in os.environ:
        root = (
            Path(os.environ["TEST_SRCDIR"])
            / os.environ["TEST_WORKSPACE"]
            / "projects/grimoire"
        )
    plan = (root / "ARCHITECTURE.md").read_text()
    section = plan.split("### Internal chat under `/internal/grimoire-chat`", 1)[1]
    expected = set()
    for entry in section.split("```text\n", 1)[1].split("```", 1)[0].splitlines():
        methods, path = entry.rsplit(" ", 1)
        expected.update((method, PREFIX + path) for method in methods.split(", "))
    return expected


def test_inventory_has_three_routes_and_matches_the_plan():
    app = FastAPI()
    app.include_router(router)
    expected = {
        ("POST", PREFIX + "/session"),
        ("POST", PREFIX + "/message"),
        ("GET", PREFIX + "/transcript"),
    }
    assert _routes(app) == expected
    assert _plan_routes() == expected


def test_campaign_app_mounts_chat_only_behind_the_flag(monkeypatch):
    monkeypatch.delenv("GRIMOIRE_CHAT_ENABLED", raising=False)
    app = FastAPI()
    register_campaign(app)
    assert _routes(app) == set()

    monkeypatch.setenv("GRIMOIRE_CHAT_ENABLED", "true")
    app = FastAPI()
    register_campaign(app)
    assert len(_routes(app)) == 3


def test_flag_imports_chat_in_a_fresh_interpreter():
    """The flag's lazy import resolves with this target's runfiles alone.

    No image serves the campaign app yet (see BUILD). The process that does
    must depend on //projects/grimoire/api/grimoire_chat, as this test does.
    """
    script = (
        "import sys\n"
        "from fastapi.routing import iter_route_contexts\n"
        "from grimoire.app_campaign import app\n"
        "assert 'grimoire_chat' in sys.modules\n"
        "print(sorted(c.path for c in iter_route_contexts(app.routes)"
        " if c.path.startswith('/internal/grimoire-chat')))\n"
    )
    env = {
        **os.environ,
        "GRIMOIRE_CHAT_ENABLED": "true",
        "PYTHONPATH": os.pathsep.join(p for p in sys.path if p),
    }
    result = subprocess.run(
        [sys.executable, "-c", script],
        env=env,
        capture_output=True,
        text=True,
        timeout=120,
    )
    assert result.returncode == 0, result.stderr
    assert result.stdout.strip() == str(
        [PREFIX + "/message", PREFIX + "/session", PREFIX + "/transcript"]
    )
