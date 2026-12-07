"""The Grimoire-owned fact queue on real PostgreSQL: upsert, locks and leases."""

from contextlib import contextmanager
from datetime import UTC, datetime, timedelta
from uuid import uuid4

from sqlalchemy import create_engine, text
from sqlmodel import Session, select

from grimoire import fact_extraction
from grimoire.fact_extraction import CLAIM_LEASE, MAX_ATTEMPTS
from grimoire.models import (
    AppUser,
    Campaign,
    CampaignMember,
    FactExtractionJob,
    GameSession,
    PlayerCharacter,
)


@contextmanager
def ended_session(pg):
    """An ended session with one player character: two viewers to queue."""
    engine = create_engine(
        pg.url,
        connect_args={"options": "-c lock_timeout=5000 -c statement_timeout=10000"},
    )
    campaign = Campaign(name=f"Fact queue test {uuid4()}")
    user = AppUser(email=f"fact-queue-{uuid4()}@example.test")
    campaign_id, user_id = campaign.id, user.id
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
            session.commit()
        yield engine, campaign_id, game_id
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


def rows(session, campaign_id):
    session.expire_all()
    return session.exec(
        select(FactExtractionJob).where(FactExtractionJob.campaign_id == campaign_id)
    ).all()


def test_enqueue_is_replay_safe_and_claims_skip_locked_rows(pg):
    enqueue = fact_extraction.enqueue_session_facts
    with ended_session(pg) as (engine, campaign_id, game_id):
        with Session(engine) as session:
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
            assert sorted(
                (row.status, row.attempts) for row in rows(first, campaign_id)
            ) == [("done", 1), ("queued", 1)]


def test_a_lease_holds_then_frees_and_release_returns_the_attempt(pg):
    with ended_session(pg) as (engine, campaign_id, game_id):
        now = datetime.now(UTC)
        later = now + CLAIM_LEASE + timedelta(seconds=1)
        with Session(engine) as session:
            fact_extraction.enqueue_session_facts(session, campaign_id, game_id)
            session.commit()
            names = {fact_extraction.claim_job(session, "dead", now=now).name}
            names.add(fact_extraction.claim_job(session, "dead", now=now).name)
            session.commit()
            assert len(names) == 2
            # Inside the lease nothing is free. After it, both rows are.
            assert fact_extraction.claim_job(session, "next", now=now) is None
            before = now + CLAIM_LEASE - timedelta(seconds=1)
            assert fact_extraction.claim_job(session, "next", now=before) is None
            taken = fact_extraction.claim_job(session, "next", now=later)
            assert (taken.claimed_by, taken.attempts) == ("next", 2)
            name = taken.name
            session.commit()
            fact_extraction.release_job(session, name, "next", "ConnectError")
            session.commit()
            released = session.get(FactExtractionJob, name)
            assert (released.status, released.attempts, released.claimed_by) == (
                "queued",
                1,
                None,
            )


def test_an_abandoned_claim_is_claimable_only_to_the_cap(pg):
    with ended_session(pg) as (engine, campaign_id, game_id):
        now = datetime.now(UTC)
        claims = 0
        with Session(engine) as session:
            fact_extraction.enqueue_session_facts(session, campaign_id, game_id)
            session.commit()
            # Each run claims both rows and dies before it fails or applies them.
            for step in range(MAX_ATTEMPTS + 2):
                at = now + step * (CLAIM_LEASE + timedelta(seconds=1))
                while fact_extraction.claim_job(session, f"run-{step}", now=at):
                    claims += 1
                session.commit()
            assert claims == 2 * MAX_ATTEMPTS
            assert {
                (row.status, row.attempts, row.claimed_by, row.summary)
                for row in rows(session, campaign_id)
            } == {("failed", MAX_ATTEMPTS, None, "AttemptsExhausted")}
