"""The Grimoire-owned fact queue on real PostgreSQL: upsert and row locks."""

from uuid import uuid4

from sqlalchemy import create_engine, text
from sqlmodel import Session, select

from grimoire import fact_extraction
from grimoire.models import (
    AppUser,
    Campaign,
    CampaignMember,
    FactExtractionJob,
    GameSession,
    PlayerCharacter,
)


def test_enqueue_is_replay_safe_and_claims_skip_locked_rows(pg):
    engine = create_engine(
        pg.url,
        connect_args={"options": "-c lock_timeout=5000 -c statement_timeout=10000"},
    )
    campaign = Campaign(name=f"Fact queue test {uuid4()}")
    user = AppUser(email=f"fact-queue-{uuid4()}@example.test")
    campaign_id, user_id = campaign.id, user.id
    enqueue = fact_extraction.enqueue_session_facts
    try:
        with Session(engine) as session:
            session.add_all([campaign, user])
            session.flush()
            character = PlayerCharacter(campaign_id=campaign_id, character_name="PC")
            game = GameSession(campaign_id=campaign_id, status="ended")
            session.add_all([character, game])
            session.flush()
            game_id = game.id
            session.add(
                CampaignMember(
                    campaign_id=campaign_id,
                    app_user_id=user_id,
                    role="player",
                    player_character_id=character.id,
                )
            )
            session.flush()
            assert enqueue(session, campaign_id, game_id) == 2
            assert enqueue(session, campaign_id, game_id) == 0
            session.commit()

        with Session(engine) as first, Session(engine) as second:
            held = fact_extraction.claim_job(first, "first").name
            # The first claim is uncommitted. Its row lock hides the row.
            other = fact_extraction.claim_job(second, "second").name
            assert held != other
            assert fact_extraction.claim_job(second, "second") is None
            first.commit()
            second.commit()
            assert fact_extraction.fail_job(first, held, "first", "Timeout") == "queued"
            first.commit()
            summary = fact_extraction.apply_job(
                second, other, "second", '{"facts": []}'
            )
            second.commit()
            assert summary == "facts=0 rejected=0"
            rows = first.exec(
                select(FactExtractionJob).where(
                    FactExtractionJob.campaign_id == campaign_id
                )
            ).all()
            assert sorted((row.status, row.attempts) for row in rows) == [
                ("done", 1),
                ("queued", 1),
            ]
    finally:
        with engine.begin() as connection:
            # The session delete removes its queue rows through the cascade.
            for statement in (
                "DELETE FROM grimoire.campaign_member WHERE campaign_id = :id",
                "DELETE FROM grimoire.game_session WHERE campaign_id = :id",
                "DELETE FROM grimoire.player_character WHERE campaign_id = :id",
                "DELETE FROM grimoire.campaign WHERE id = :id",
            ):
                connection.execute(text(statement), {"id": campaign_id})
            connection.execute(
                text("DELETE FROM grimoire.app_user WHERE id = :id"), {"id": user_id}
            )
        engine.dispose()
