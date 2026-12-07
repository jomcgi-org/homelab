"""A campaign started from a book adventure, and the DM's prep view (HOME-1861)."""

from __future__ import annotations

import pytest
from fastapi.testclient import TestClient
from sqlmodel import select

from grimoire import search
from grimoire.models import (
    Adventure,
    Campaign,
    ChunkEntityMention,
    Entity,
    KnowledgeChunk,
)
from grimoire.testing.leak_harness import ROLES, fake_knn, sqlite_harness

ADVENTURE = "a0000000-0000-4000-8000-000000000001"
NPC = "e0000000-0000-4000-8000-000000000001"
SECRET = "e0000000-0000-4000-8000-000000000002"


@pytest.fixture
def harness(tmp_path, monkeypatch):
    monkeypatch.setattr(search, "knn_embeddings", fake_knn)
    with sqlite_harness(tmp_path / "adventure.db") as h:
        h.session.add_all(
            [
                KnowledgeChunk(
                    id="c0000000-0000-4000-8000-000000000001",
                    book_id="heron",
                    chunk_ref="adv-1",
                    content="The Grey Heron waits.",
                    seq=1000,
                ),
                Entity(id=NPC, entity_type="npc", name="Grey Heron"),
                Entity(
                    id=SECRET,
                    entity_type="npc",
                    name="Homebrew rival",
                    is_global=False,
                ),
                Adventure(
                    id=ADVENTURE,
                    book_id="heron",
                    name="Beneath the Reeds",
                    seq=0,
                    start_seq=1000,
                    level_range="1-3",
                ),
            ]
        )
        h.session.add_all(
            [
                ChunkEntityMention(
                    chunk_id="c0000000-0000-4000-8000-000000000001", entity_id=NPC
                ),
                ChunkEntityMention(
                    chunk_id="c0000000-0000-4000-8000-000000000001", entity_id=SECRET
                ),
            ]
        )
        h.session.commit()
        yield h


def url(h, campaign_id=None):
    return f"/api/grimoire/campaigns/{campaign_id or h.rows['campaign'].id}/adventure"


def test_a_dm_creates_a_campaign_from_an_adventure(harness):
    client = TestClient(harness.app())
    created = client.post(
        "/api/grimoire/campaigns",
        json={"name": "Reeds", "adventure_id": ADVENTURE},
        headers=harness.headers("dm"),
    )
    assert created.status_code == 200, created.text
    assert "adventure_id" not in created.json()
    campaign_id = created.json()["id"]
    assert harness.session.get(Campaign, campaign_id).adventure_id == ADVENTURE
    prep = client.get(url(harness, campaign_id), headers=harness.headers("dm"))
    assert prep.status_code == 200
    body = prep.json()
    assert body["adventure"]["name"] == "Beneath the Reeds"
    assert body["adventure"]["level_range"] == "1-3"
    # Only shared corpus entities: another campaign's private entity never shows.
    assert [e["name"] for e in body["entities"]] == ["Grey Heron"]
    assert body["entities"][0]["grants"] == []


@pytest.mark.parametrize(
    "adventure_id", ["not-a-uuid", "a0000000-0000-4000-8000-00000000ffff"]
)
def test_an_unknown_adventure_is_refused(harness, adventure_id):
    client = TestClient(harness.app())
    response = client.post(
        "/api/grimoire/campaigns",
        json={"name": "Reeds", "adventure_id": adventure_id},
        headers=harness.headers("dm"),
    )
    assert response.status_code == 404
    assert not harness.session.exec(
        select(Campaign).where(Campaign.name == "Reeds")
    ).all()


def test_the_dm_links_unlinks_and_sees_grants(harness):
    client = TestClient(harness.app())
    dm = harness.headers("dm")
    assert client.get(url(harness), headers=dm).json() == {
        "adventure": None,
        "entities": [],
    }
    linked = client.put(url(harness), json={"adventure_id": ADVENTURE}, headers=dm)
    assert linked.status_code == 200
    assert linked.json()["adventure"]["id"] == ADVENTURE
    character = harness.rows["character_a"].id
    granted = client.post(
        f"/api/grimoire/campaigns/{harness.rows['campaign'].id}/grants/bulk",
        json={
            "grants": [
                {
                    "entity_id": NPC,
                    "player_character_id": character,
                    "grant_scope": "name_only",
                }
            ]
        },
        headers=dm,
    )
    assert granted.status_code == 200, granted.text
    (entity,) = client.get(url(harness), headers=dm).json()["entities"]
    assert entity["grants"] == [
        {
            "id": granted.json()[0]["id"],
            "player_character_id": character,
            "grant_scope": "name_only",
        }
    ]
    unlinked = client.put(url(harness), json={"adventure_id": None}, headers=dm)
    assert unlinked.json() == {"adventure": None, "entities": []}


@pytest.mark.parametrize("viewer", [r for r in ROLES if r != "dm"])
def test_only_the_dm_sees_or_changes_the_adventure(harness, viewer):
    client = TestClient(harness.app())
    harness.rows["campaign"].adventure_id = ADVENTURE
    harness.session.add(harness.rows["campaign"])
    harness.session.commit()
    headers = harness.headers(viewer)
    expected = 403 if viewer in ("player_a", "player_b", "no_character") else 404
    assert client.get(url(harness), headers=headers).status_code == expected
    assert (
        client.put(
            url(harness), json={"adventure_id": None}, headers=headers
        ).status_code
        == expected
    )
    assert harness.session.get(Campaign, harness.rows["campaign"].id).adventure_id
    # Players do not learn the adventure from the campaign read.
    campaign = client.get(
        f"/api/grimoire/campaigns/{harness.rows['campaign'].id}", headers=headers
    )
    assert "adventure_id" not in campaign.text
