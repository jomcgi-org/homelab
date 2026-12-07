"""The two default-off paths of the campaign app make no outside call."""

from __future__ import annotations

from datetime import datetime, timezone

import httpx
import pytest
from auth.api import Authority, Principal, PrincipalKind
from fastapi import FastAPI
from fastapi.testclient import TestClient
from sqlalchemy import inspect
from sqlmodel import select

from grimoire import fact_extraction, feedback
from grimoire.access import get_authenticated_identity
from grimoire.app_campaign import register
from grimoire.db import get_session
from grimoire.models import FactExtractionJob, Feedback, GameSession
from grimoire.sqlite_fixture import sqlite_session

OPERATOR = "operator@example.test"


@pytest.fixture(name="client")
def client_fixture(monkeypatch):
    """An operator on the campaign app. Any outbound HTTP call fails the test."""
    monkeypatch.delenv("GRIMOIRE_FACT_EXTRACTION_ENABLED", raising=False)
    monkeypatch.delenv("GRIMOIRE_FEEDBACK_FILING_ENABLED", raising=False)

    def refuse(*_args, **_kwargs):
        raise AssertionError("an off path made an outside call")

    for name in ("create_issue", "list_issue_states"):
        monkeypatch.setattr(feedback, name, refuse)
    monkeypatch.setattr(httpx.HTTPTransport, "handle_request", refuse)
    monkeypatch.setattr(httpx.AsyncHTTPTransport, "handle_async_request", refuse)
    with sqlite_session() as session:
        app = FastAPI()
        register(app)
        app.dependency_overrides[get_session] = lambda: session
        app.dependency_overrides[get_authenticated_identity] = lambda: Principal(
            subject=f"test:{OPERATOR}",
            actor=(),
            scope=(),
            groups=("operators",),
            email=OPERATOR,
            kind=PrincipalKind.HUMAN,
            authority=Authority.STANDING,
        )
        with TestClient(app) as client:
            client.table = session
            yield client


def test_filing_feedback_is_off(client):
    assert feedback.ISSUE_FILING_ENABLED is False
    created = client.post(
        "/api/grimoire/feedback", json={"text": "The dice feel slow.", "page": "/"}
    )
    assert created.status_code == 201, created.text
    response = client.post(
        f"/api/grimoire/feedback/{created.json()['id']}/file",
        json={"title": "Slow dice", "body": "The roll takes too long."},
    )
    assert response.status_code == 503
    assert response.json() == {"detail": "Issue filing is off."}
    row = client.table.exec(select(Feedback)).one()
    assert (row.status, row.issue_number, row.resolved_at) == ("new", None, None)


def test_roadmap_skips_the_issue_state_refresh(client):
    # A filed row that was never read back is what starts a refresh on the hub.
    client.table.add(
        Feedback(
            author_email=OPERATOR,
            page="/",
            text="The dice feel slow.",
            status="filed",
            issue_number=7,
            tracker_issue_id=2007,
            title="Slow dice",
            resolved_at=datetime.now(timezone.utc),
        )
    )
    client.table.commit()
    response = client.get("/api/grimoire/feedback/roadmap")
    assert response.status_code == 200, response.text
    assert [item["state"] for item in response.json()] == ["accepted"]
    row = client.table.exec(select(Feedback)).one()
    assert (row.issue_checked_at, row.issue_state) == (None, None)


def test_ending_a_session_never_reaches_the_queue_by_default(client, monkeypatch):
    def refuse(*_args, **_kwargs):
        raise AssertionError("fact extraction ran while off")

    monkeypatch.setattr(fact_extraction, "enqueue_session_facts", refuse)
    # The queue table is absent until its create job runs. Drop it here too.
    FactExtractionJob.__table__.drop(client.table.get_bind())
    assert (
        "fact_extraction_job" not in inspect(client.table.get_bind()).get_table_names()
    )
    campaign = client.post("/api/grimoire/campaigns", json={"name": "Synthetic"})
    assert campaign.status_code == 200, campaign.text
    base = f"/api/grimoire/campaigns/{campaign.json()['id']}/sessions"
    created = client.post(base)
    assert created.status_code == 200, created.text
    ended = client.patch(f"{base}/{created.json()['id']}", json={"status": "ended"})
    assert ended.status_code == 200, ended.text
    assert client.table.exec(select(GameSession)).one().status == "ended"
