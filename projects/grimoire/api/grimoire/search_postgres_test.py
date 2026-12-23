"""The search for the written word, as PostgreSQL groups, sorts and escapes it."""

from uuid import uuid4

import pytest
from sqlalchemy import create_engine
from sqlmodel import Session

from grimoire import search
from grimoire.models import (
    AppUser,
    Campaign,
    CampaignMember,
    Entity,
    KnowledgeGrant,
    Note,
    PlayerCharacter,
)


class NoEmbedder:
    base_url = ""


@pytest.fixture
def session(pg):
    engine = create_engine(pg.url)
    # Nothing is committed, so the other tests do not see these rows.
    with Session(engine) as session:
        yield session
    engine.dispose()


def test_names_come_first_with_each_grant_and_leave_places(session):
    campaign = Campaign(name="Search")
    users = [AppUser(email=f"{uuid4()}@example.test") for _ in range(2)]
    session.add_all([campaign, *users])
    session.flush()
    heroes = [
        PlayerCharacter(campaign_id=campaign.id, character_name=f"Hero {i}")
        for i in range(3)
    ]
    session.add_all(heroes)
    session.flush()
    dm = CampaignMember(campaign_id=campaign.id, app_user_id=users[0].id, role="dm")
    player = CampaignMember(
        campaign_id=campaign.id,
        app_user_id=users[1].id,
        role="player",
        player_character_id=heroes[0].id,
    )
    names = [f"A 5%_wolf {i:02d}" for i in range(24)] + ["5%_Wolf", "5%_wolf den"]
    wolves = [Entity(entity_type="npc", name=name, is_global=False) for name in names]
    # The signs % and _ stand for themselves.
    other = Entity(entity_type="npc", name="50 wolf", is_global=False)
    session.add_all([dm, player, *wolves, other])
    session.flush()
    session.add_all(
        KnowledgeGrant(
            campaign_id=campaign.id,
            entity_id=entity.id,
            player_character_id=hero.id,
            grant_scope="full",
        )
        for entity in [*wolves, other]
        for hero in heroes
    )
    notes = [
        Note(
            campaign_id=campaign.id,
            author_member_id=dm.id,
            kind="party",
            title=f"Watch {i}",
            markdown="A 5%_WOLF waits.",
        )
        for i in range(2)
    ]
    session.add_all(notes)
    session.flush()

    for viewer, member, grants in (("dm", dm, 3), (heroes[0].id, player, 0)):
        hits = search.search_knowledge(
            session, NoEmbedder(), campaign.id, viewer, member, "5%_wolf", 10
        )
        assert [(hit["name"], len(hit.get("grants", ()))) for hit in hits[:8]] == [
            (name, grants)
            for name in ("5%_Wolf", "5%_wolf den", *(names[i] for i in range(6)))
        ]
        assert {hit["id"] for hit in hits[8:]} == {note.id for note in notes}
