"""The campaign lens parses strictly and queues immutable identities.

The prompt canary test and the session-end route test of the hub file need
the leak harness and the campaign router. They arrive with that slice.
"""

import asyncio
import json
from datetime import UTC, datetime, timedelta

import httpx
import pytest
from sqlmodel import Session, SQLModel, create_engine, select

from grimoire import db, fact_extraction, jobs
from grimoire.character_facts import build_fact_payload
from grimoire.fact_extraction import (
    EXTRACTION_VERSION,
    JOB_KIND,
    MAX_ATTEMPTS,
    MAX_FACTS,
    MAX_RESULT_CHARS,
    MAX_STATEMENT_CHARS,
    FactExtractionInvalid,
    build_fact_prompt,
    enqueue_session_facts,
    parse_facts,
)
from grimoire.models import (
    AppUser,
    Campaign,
    CampaignMember,
    CharacterFact,
    FactExtractionJob,
    GameSession,
    Note,
    PlayerCharacter,
    SessionEvent,
)


@pytest.fixture
def play(tmp_path, monkeypatch):
    """A file database that the job's own sessions can open too."""
    original = {}
    for table in SQLModel.metadata.tables.values():
        if table.schema is not None:
            original[table.name] = table.schema
            table.schema = None
    url = f"sqlite:///{tmp_path / 'facts.db'}"
    monkeypatch.setenv("DATABASE_URL", url)
    db.engine.cache_clear()
    engine = create_engine(url, connect_args={"check_same_thread": False})
    try:
        SQLModel.metadata.create_all(engine)
        with Session(engine) as session:
            campaign = Campaign(name="Synthetic table")
            users = [AppUser(email=f"viewer-{i}@example.test") for i in range(4)]
            session.add_all([campaign, *users])
            session.flush()
            characters = [
                PlayerCharacter(campaign_id=campaign.id, character_name=name)
                for name in ("First", "Second")
            ]
            game = GameSession(campaign_id=campaign.id, status="ended")
            session.add_all([*characters, game])
            session.flush()
            players = [
                CampaignMember(
                    campaign_id=campaign.id,
                    app_user_id=user.id,
                    role="player",
                    player_character_id=character.id,
                )
                for user, character in zip(users[1:3], characters)
            ]
            session.add_all(
                [
                    CampaignMember(
                        campaign_id=campaign.id, app_user_id=users[0].id, role="dm"
                    ),
                    *players,
                    # A player without a character is not a viewer.
                    CampaignMember(
                        campaign_id=campaign.id, app_user_id=users[3].id, role="player"
                    ),
                ]
            )
            event = SessionEvent(
                campaign_id=campaign.id,
                session_id=game.id,
                seq=1,
                kind="narration",
                audience="table",
                body={"text": "The bridge toll doubled."},
            )
            session.add(event)
            session.commit()
            yield {
                "session": session,
                "campaign": campaign.id,
                "game": game.id,
                "event": event.id,
                "viewers": {*(row.id for row in characters), "party"},
                "characters": [row.id for row in characters],
                "members": [row.id for row in players],
            }
    finally:
        engine.dispose()
        db.engine.cache_clear()
        for table in SQLModel.metadata.tables.values():
            if table.name in original:
                table.schema = original[table.name]


def queue(session):
    session.expire_all()
    return session.exec(select(FactExtractionJob)).all()


def answer(play, statement="The toll doubled"):
    return json.dumps(
        {
            "facts": [
                {
                    "statement": statement,
                    "evidence_event_ids": [play["event"]],
                    "entity_id": None,
                    "confidence": 0.9,
                }
            ]
        }
    )


@pytest.mark.parametrize(
    "wrapper", ["{}", "before ```json\n{}\n``` after", "before {} after"]
)
def test_parser_accepts_strict_facts_and_fenced_json(wrapper):
    value = {
        "facts": [
            {
                "statement": "A {brace} was learned",
                "evidence_event_ids": ["id"],
                "entity_id": None,
                "confidence": 0,
            }
        ]
    }
    assert parse_facts(wrapper.format(json.dumps(value)))[0].confidence == 0
    assert parse_facts('{"facts": []}') == []


@pytest.mark.parametrize(
    "output",
    [
        "not JSON",
        '{"oops": {"facts": []}',
        '{"facts": [], "extra": 1}',
        '{"facts": "none"}',
        "{}",
        '{"facts": [{"statement": "x"}]}',
        *[
            json.dumps(
                {
                    "facts": [
                        {
                            "statement": "x",
                            "evidence_event_ids": ["id"],
                            "entity_id": None,
                            "confidence": value,
                        }
                    ]
                }
            )
            for value in (True, "0.8", -0.1, 1.1, float("nan"), float("inf"))
        ],
    ],
)
def test_malformed_output_fails_cleanly(output):
    with pytest.raises(FactExtractionInvalid):
        parse_facts(output)


def test_parser_uses_last_fenced_result_not_earlier_example():
    assert (
        parse_facts(
            'Example ```json {"facts": "bad"}```\nResult ```json {"facts": []}```'
        )
        == []
    )


def test_enqueue_adds_each_viewer_once_with_identities_only(play):
    session = play["session"]
    assert enqueue_session_facts(session, play["campaign"], play["game"]) == 3
    assert enqueue_session_facts(session, play["campaign"], play["game"]) == 0
    session.commit()
    rows = queue(session)
    assert {row.viewer_key for row in rows} == play["viewers"]
    for row in rows:
        assert row.name == f"{JOB_KIND}:{play['game']}:{row.viewer_key}"
        assert (row.campaign_id, row.session_id) == (play["campaign"], play["game"])
        assert (row.status, row.attempts, row.summary) == ("queued", 0, None)


def test_enqueue_belongs_to_session_end_transaction(play):
    session = play["session"]
    assert enqueue_session_facts(session, play["campaign"], play["game"]) == 3
    session.rollback()
    assert queue(session) == []


def test_prompt_names_the_lens_and_cites_visible_evidence(play):
    prompt = build_fact_prompt(play["session"], play["campaign"], play["game"], "party")
    assert EXTRACTION_VERSION in prompt
    payload = json.loads(prompt.split("Viewer-visible payload:\n", 1)[1])
    assert play["event"] in payload["evidence_event_ids"]


def test_a_claim_holds_for_its_lease_then_frees(play):
    session = play["session"]
    enqueue_session_facts(session, play["campaign"], play["game"])
    session.commit()
    now = datetime.now(UTC)
    names = set()
    for _ in range(3):
        names.add(fact_extraction.claim_job(session, "first", now=now).name)
        session.commit()
    assert len(names) == 3
    assert fact_extraction.claim_job(session, "second", now=now) is None
    later = now + fact_extraction.CLAIM_LEASE + timedelta(seconds=1)
    taken = fact_extraction.claim_job(session, "second", now=later)
    assert taken.claimed_by == "second" and taken.attempts == 2
    session.commit()
    # The first holder lost that job and can no longer write its facts.
    with pytest.raises(RuntimeError, match="claim ownership changed"):
        fact_extraction.apply_job(session, taken.name, "first", '{"facts": []}')
    session.rollback()
    assert session.exec(select(CharacterFact)).all() == []


def run_job(monkeypatch, answers, limit="5"):
    prompts = []

    async def completion(base_url, model, prompt, timeout):
        prompts.append(prompt)
        value = answers(len(prompts)) if callable(answers) else answers
        if isinstance(value, Exception):
            raise value
        return value

    monkeypatch.setattr(jobs, "_fact_completion", completion)
    monkeypatch.setenv("GRIMOIRE_FACT_LIMIT", limit)
    monkeypatch.setenv("GRIMOIRE_FACT_BASE_URL", "https://inference.example.test/v1")
    monkeypatch.setenv("GRIMOIRE_FACT_MODEL", "synthetic-model")
    asyncio.run(jobs.grimoire_extract_facts(None))
    return prompts


@pytest.mark.parametrize(
    "unset", ["GRIMOIRE_FACT_LIMIT", "GRIMOIRE_FACT_BASE_URL", "GRIMOIRE_FACT_MODEL"]
)
def test_job_claims_nothing_until_every_setting_is_present(play, monkeypatch, unset):
    session = play["session"]
    enqueue_session_facts(session, play["campaign"], play["game"])
    session.commit()

    async def completion(*_args):
        raise AssertionError("no model call is expected")

    monkeypatch.setattr(jobs, "_fact_completion", completion)
    monkeypatch.setenv("GRIMOIRE_FACT_LIMIT", "5")
    monkeypatch.setenv("GRIMOIRE_FACT_BASE_URL", "https://inference.example.test/v1")
    monkeypatch.setenv("GRIMOIRE_FACT_MODEL", "synthetic-model")
    monkeypatch.delenv(unset)
    asyncio.run(jobs.grimoire_extract_facts(None))
    assert all(row.attempts == 0 and row.claimed_by is None for row in queue(session))


def test_job_writes_facts_and_finishes_each_viewer(play, monkeypatch):
    session = play["session"]
    enqueue_session_facts(session, play["campaign"], play["game"])
    session.commit()
    prompts = run_job(monkeypatch, answer(play))
    assert len(prompts) == 3
    rows = queue(session)
    assert {row.status for row in rows} == {"done"}
    assert {row.summary for row in rows} == {"facts=1 rejected=0"}
    facts = session.exec(select(CharacterFact)).all()
    assert {row.viewer_key for row in facts} == play["viewers"]
    assert {row.extraction_version for row in facts} == {EXTRACTION_VERSION}
    # A second run has nothing to claim.
    assert run_job(monkeypatch, answer(play)) == []


def test_job_run_limit_holds(play, monkeypatch):
    session = play["session"]
    enqueue_session_facts(session, play["campaign"], play["game"])
    session.commit()
    assert len(run_job(monkeypatch, answer(play), limit="1")) == 1
    assert sorted(row.status for row in queue(session)) == ["done", "queued", "queued"]


def test_failed_attempts_keep_no_text_and_stop_at_the_cap(play, monkeypatch):
    session = play["session"]
    enqueue_session_facts(session, play["campaign"], play["game"])
    session.commit()
    for attempt in range(1, MAX_ATTEMPTS + 1):
        run_job(monkeypatch, "PRIVATE-CANARY is not JSON")
        rows = queue(session)
        assert {row.attempts for row in rows} == {attempt}
        assert {row.summary for row in rows} == {"FactExtractionInvalid"}
        assert all(row.claimed_by is None for row in rows)
        expected = "failed" if attempt == MAX_ATTEMPTS else "queued"
        assert {row.status for row in rows} == {expected}
        # A failed attempt waits for the lease to end. End it here.
        assert run_job(monkeypatch, answer(play)) == []
        for row in rows:
            row.claimed_at -= fact_extraction.CLAIM_LEASE
        session.commit()
    assert run_job(monkeypatch, answer(play)) == []
    assert session.exec(select(CharacterFact)).all() == []


def test_create_queue_table_is_idempotent(play):
    session = play["session"]
    FactExtractionJob.__table__.drop(session.get_bind())
    for _ in range(2):
        asyncio.run(jobs.grimoire_create_fact_queue(session))
    assert enqueue_session_facts(session, play["campaign"], play["game"]) == 3


def test_embed_play_stays_off_without_an_endpoint(play, monkeypatch):
    monkeypatch.delenv("EMBEDDING_URL", raising=False)

    def collect(*_args):
        raise AssertionError("no collection is expected")

    monkeypatch.setattr(jobs, "_collect_play_inputs", collect)
    asyncio.run(jobs.grimoire_embed_play(None))


@pytest.mark.parametrize(
    "name,value",
    [
        ("GRIMOIRE_FACT_TIMEOUT", "soon"),
        ("GRIMOIRE_FACT_TIMEOUT", "0"),
        ("GRIMOIRE_FACT_TIMEOUT", "inf"),
        ("GRIMOIRE_FACT_LIMIT", "many"),
        ("GRIMOIRE_FACT_LIMIT", "-1"),
        ("GRIMOIRE_FACT_BASE_URL", "inference.example.test/v1"),
    ],
)
def test_a_malformed_setting_stops_the_run_before_any_claim(
    play, monkeypatch, name, value
):
    session = play["session"]
    enqueue_session_facts(session, play["campaign"], play["game"])
    session.commit()
    monkeypatch.setenv("GRIMOIRE_FACT_LIMIT", "5")
    monkeypatch.setenv("GRIMOIRE_FACT_BASE_URL", "https://inference.example.test/v1")
    monkeypatch.setenv("GRIMOIRE_FACT_MODEL", "synthetic-model")
    monkeypatch.setenv(name, value)
    with pytest.raises(ValueError, match=name):
        asyncio.run(jobs.grimoire_extract_facts(None))
    assert all(row.attempts == 0 and row.claimed_at is None for row in queue(session))


def status_error(code):
    request = httpx.Request("POST", "https://inference.example.test/v1")
    return httpx.HTTPStatusError(
        "refused", request=request, response=httpx.Response(code, request=request)
    )


@pytest.mark.parametrize(
    "fault", [httpx.ConnectError("down"), status_error(503), status_error(429)]
)
def test_an_endpoint_fault_on_the_first_job_stops_the_run_uncounted(
    play, monkeypatch, fault
):
    session = play["session"]
    enqueue_session_facts(session, play["campaign"], play["game"])
    session.commit()
    assert len(run_job(monkeypatch, fault)) == 1
    rows = queue(session)
    assert {(row.status, row.attempts, row.claimed_by) for row in rows} == {
        ("queued", 0, None)
    }
    assert sorted(row.summary or "" for row in rows) == ["", "", type(fault).__name__]


def test_an_endpoint_fault_after_an_answer_counts_for_that_job_only(play, monkeypatch):
    session = play["session"]
    enqueue_session_facts(session, play["campaign"], play["game"])
    session.commit()
    prompts = run_job(
        monkeypatch, lambda call: status_error(500) if call == 2 else answer(play)
    )
    assert len(prompts) == 3
    assert sorted((row.status, row.attempts) for row in queue(session)) == [
        ("done", 1),
        ("done", 1),
        ("queued", 1),
    ]


def test_a_lost_lease_writes_nothing_and_the_run_continues(play, monkeypatch):
    session = play["session"]
    enqueue_session_facts(session, play["campaign"], play["game"])
    session.commit()

    def steal_first(call):
        if call == 1:
            with Session(session.get_bind()) as other:
                row = other.exec(
                    select(FactExtractionJob).where(
                        FactExtractionJob.claimed_by.is_not(None)
                    )
                ).one()
                row.claimed_by = "another-run"
                other.add(row)
                other.commit()
        return answer(play)

    assert len(run_job(monkeypatch, steal_first)) == 3
    rows = queue(session)
    assert sorted(row.status for row in rows) == ["done", "done", "queued"]
    assert [row.claimed_by for row in rows if row.status == "queued"] == ["another-run"]
    assert len(session.exec(select(CharacterFact)).all()) == 2


def test_an_abandoned_claim_is_claimable_only_to_the_cap(play):
    session = play["session"]
    enqueue_session_facts(session, play["campaign"], play["game"])
    session.commit()
    now = datetime.now(UTC)
    claims = 0
    for step in range(MAX_ATTEMPTS + 2):
        at = now + step * (fact_extraction.CLAIM_LEASE + timedelta(seconds=1))
        while fact_extraction.claim_job(session, f"run-{step}", now=at):
            claims += 1
        session.commit()
    rows = queue(session)
    assert claims == 3 * MAX_ATTEMPTS
    assert {(row.status, row.attempts, row.summary) for row in rows} == {
        ("failed", MAX_ATTEMPTS, "AttemptsExhausted")
    }


def facts(count=1, statement="x"):
    return json.dumps(
        {
            "facts": [
                {
                    "statement": statement,
                    "evidence_event_ids": ["id"],
                    "entity_id": None,
                    "confidence": 0.5,
                }
            ]
            * count
        }
    )


def test_model_output_over_a_cap_is_invalid():
    assert len(parse_facts(facts(MAX_FACTS, "x" * MAX_STATEMENT_CHARS))) == MAX_FACTS
    for output in (
        facts(MAX_FACTS + 1),
        facts(1, "x" * (MAX_STATEMENT_CHARS + 1)),
        '{"facts": []}' + " " * MAX_RESULT_CHARS,
    ):
        with pytest.raises(FactExtractionInvalid) as caught:
            parse_facts(output)
        assert "xxx" not in str(caught.value)


def test_completion_refuses_a_body_over_the_cap_and_sends_no_tools():
    sent = []

    def handler(request):
        sent.append(json.loads(request.content))
        padding = " " * jobs.MAX_FACT_RESPONSE_BYTES if len(sent) == 2 else ""
        return httpx.Response(
            200,
            content=json.dumps({"choices": [{"message": {"content": "ok"}}]}) + padding,
        )

    def call():
        return asyncio.run(
            jobs._fact_completion(
                "https://inference.example.test/v1",
                "synthetic-model",
                "prompt",
                5.0,
                transport=httpx.MockTransport(handler),
            )
        )

    assert call() == "ok"
    assert set(sent[0]) == {"model", "messages", "temperature"}
    with pytest.raises(jobs.FactResponseTooLarge):
        call()


def test_payload_never_holds_a_marker_hidden_from_its_viewer(play):
    """The hub canary test, without the leak harness: two characters and party."""
    session = play["session"]
    first, second = play["characters"]
    first_member, second_member = play["members"]

    def event(seq, marker, audience, pcs=(), **changes):
        return SessionEvent(
            campaign_id=play["campaign"],
            session_id=play["game"],
            seq=seq,
            kind="narration",
            audience=audience,
            audience_pc_ids=list(pcs),
            body={"text": marker},
            **changes,
        )

    def note(marker, kind, member=None, readable=False):
        return Note(
            campaign_id=play["campaign"],
            kind=kind,
            title=f"title {marker}",
            markdown=marker,
            author_member_id=member,
            dm_readable=readable,
        )

    session.add_all(
        [
            event(10, "CANARY-TABLE", "table"),
            event(11, "CANARY-DM", "dm"),
            event(12, "CANARY-FIRST", "pcs", [first]),
            event(13, "CANARY-SECOND", "pcs", [second]),
            event(14, "CANARY-RETRACTED", "table", retracted_at=datetime.now(UTC)),
            note("CANARY-NOTE-PARTY", "party"),
            note("CANARY-NOTE-FIRST-PRIVATE", "character", first_member),
            note("CANARY-NOTE-FIRST-SHARED", "character", first_member, True),
            note("CANARY-NOTE-SECOND-SHARED", "character", second_member, True),
        ]
    )
    session.commit()
    expected = {
        first: {"CANARY-TABLE", "CANARY-FIRST", "CANARY-NOTE-FIRST-SHARED"},
        second: {"CANARY-TABLE", "CANARY-SECOND", "CANARY-NOTE-SECOND-SHARED"},
        "party": {"CANARY-TABLE", "CANARY-NOTE-PARTY"},
    }
    markers = {
        "CANARY-TABLE",
        "CANARY-DM",
        "CANARY-FIRST",
        "CANARY-SECOND",
        "CANARY-RETRACTED",
        "CANARY-NOTE-PARTY",
        "CANARY-NOTE-FIRST-PRIVATE",
        "CANARY-NOTE-FIRST-SHARED",
        "CANARY-NOTE-SECOND-SHARED",
    }
    for viewer, visible in expected.items():
        payload = json.dumps(
            build_fact_payload(session, play["campaign"], play["game"], viewer)
        )
        prompt = build_fact_prompt(session, play["campaign"], play["game"], viewer)
        for text in (payload, prompt):
            # No marker is a part of another marker.
            assert {m for m in markers if m in text} == visible, viewer
