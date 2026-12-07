"""The campaign lens sees authorized input only, and session end queues it.

These two hub cases need the leak harness and the campaign router. The queue
is ``grimoire.fact_extraction_job``, not the hub's shared routine-jobs table.
"""

import json
from datetime import UTC, datetime

import httpx
import pytest
from fastapi.testclient import TestClient
from sqlmodel import select

from grimoire.fact_extraction import (
    EXTRACTION_VERSION,
    JOB_KIND,
    build_fact_prompt,
)
from grimoire.models import FactExtractionJob, SessionEvent
from grimoire.testing.leak_harness import sqlite_harness
from grimoire.testing.sql_capture import assert_no_knowledge_sql, capture_sql


@pytest.fixture
def harness(tmp_path, monkeypatch):
    monkeypatch.delenv("GRIMOIRE_FACT_EXTRACTION_ENABLED", raising=False)
    with sqlite_harness(tmp_path / "fact-lens.db") as h:
        yield h


@pytest.mark.parametrize("viewer", ["character_a", "party"])
def test_rendered_prompt_has_no_dm_other_pc_ooc_or_retracted_canaries(harness, viewer):
    h = harness
    rows = []
    forbidden = []
    for index, (audience, pc, body, retracted, allowed) in enumerate(
        (
            ("table", None, {}, False, ("dm", "player_a", "player_b")),
            ("dm", None, {}, False, ("dm",)),
            ("pcs", "character", {}, False, ("dm", "player_b")),
            ("table", None, {"ooc": True}, False, ()),
            ("table", None, {"redacted": True}, False, ()),
            ("table", None, {}, True, ()),
        ),
        200,
    ):
        token = h.token(f"fact-lens.utterance.{index}", allowed)
        if index != 200:
            forbidden.append(token)
        rows.append(
            SessionEvent(
                campaign_id=h.rows["campaign"].id,
                session_id=h.rows["campaign_session"].id,
                seq=index,
                kind="utterance",
                audience=audience,
                audience_pc_ids=[h.rows[pc].id] if pc else [],
                body={"text": token, **body},
                retracted_at=datetime.now(UTC) if retracted else None,
            )
        )
    h.session.add_all(rows)
    h.session.commit()
    viewer_key = "party" if viewer == "party" else h.rows[viewer].id
    prompt = build_fact_prompt(
        h.session, h.rows["campaign"].id, h.rows["campaign_session"].id, viewer_key
    )
    response = httpx.Response(
        200, request=httpx.Request("GET", "https://test/prompt"), text=prompt
    )
    h.assert_no_leak(response, "player_a")
    if viewer == "party":
        h.assert_no_leak(response, "player_b")
    else:
        # Private character notes stay out of the PC extraction prompt; the
        # DM-readable shared note still goes in.
        assert h.rows["note_private"].markdown not in prompt
        assert h.rows["note_shared"].markdown in prompt
        assert h.rows["event_character_a"].id in prompt
    assert rows[0].body["text"] in prompt
    assert EXTRACTION_VERSION in prompt
    for token in forbidden:
        assert token not in prompt
    payload = json.loads(prompt.split("Viewer-visible payload:\n", 1)[1])
    assert rows[0].id in payload["evidence_event_ids"]
    assert all(row.id not in payload["evidence_event_ids"] for row in rows[3:])


def _end_session_twice(h):
    h.prepare("play")
    url = (
        f"/api/grimoire/campaigns/{h.rows['campaign'].id}"
        f"/sessions/{h.rows['campaign_session'].id}"
    )
    with capture_sql(h.session.get_bind()) as statements, TestClient(h.app()) as client:
        for _ in range(2):
            response = client.patch(
                url,
                json={"status": "ended"},
                headers={"X-Test-Auth-Email": h.emails["dm"]},
            )
            assert response.status_code == 200
    return statements


def test_session_end_enqueues_each_viewer_once_when_switched_on(harness, monkeypatch):
    h = harness
    monkeypatch.setenv("GRIMOIRE_FACT_EXTRACTION_ENABLED", "true")
    assert_no_knowledge_sql(_end_session_twice(h))
    rows = h.session.exec(select(FactExtractionJob)).all()
    viewers = {h.rows["character_a"].id, h.rows["character"].id, "party"}
    assert {row.viewer_key for row in rows} == viewers
    assert len(rows) == len(viewers)
    for row in rows:
        assert (row.campaign_id, row.session_id) == (
            h.rows["campaign"].id,
            h.rows["campaign_session"].id,
        )
        assert row.name == f"{JOB_KIND}:{row.session_id}:{row.viewer_key}"
        assert row.status == "queued"


def test_session_end_enqueues_nothing_by_default(harness):
    h = harness
    statements = _end_session_twice(h)
    assert not any("fact_extraction_job" in statement for statement in statements)
    assert h.session.exec(select(FactExtractionJob)).all() == []
    assert h.rows["campaign_session"].status == "ended"
