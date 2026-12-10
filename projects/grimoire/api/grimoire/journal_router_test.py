"""Journal HTTP scope, pagination and the shared #6607 canary fixture."""

import base64
import json
from datetime import datetime, timedelta, timezone
from uuid import uuid4

import pytest
from fastapi.testclient import TestClient
from sqlalchemy import event as sql_event
from sqlmodel import select

from grimoire.models import GameSession, SessionEvent
from grimoire.router import JOURNAL_EVENTS_PER_SESSION
from grimoire.testing.leak_harness import MEMBERS, ROLES, sqlite_harness


@pytest.fixture
def harness(tmp_path, monkeypatch):
    with sqlite_harness(tmp_path / "journal.db") as h:
        # Keep this fixture's original narration-to-handout audience oracle.
        # The route inventory separately exercises the expanded reveal seed.
        for key in ("reveal_b", "reveal_partial", "reveal_name_only", "event_foreign"):
            h.session.delete(h.rows[f"embedding_{key}"])
            h.session.delete(h.rows[key])
        h.prepare("play")
        # Make the seeded audience/body canaries contribute to Received.
        rows = h.session.exec(select(SessionEvent)).all()
        for row in rows:
            row.kind = "handout"
        h.session.commit()
        with TestClient(h.app()) as client:
            yield h, client


def url(h, session=False, campaign=None, session_id=None):
    prefix = f"/api/grimoire/campaigns/{campaign or h.rows['campaign'].id}"
    if session:
        prefix += f"/sessions/{session_id or h.rows['campaign_session'].id}"
    return prefix + "/journal"


@pytest.mark.parametrize("session_route", [False, True])
@pytest.mark.parametrize("view", ["mine", "party"])
def test_both_routes_pass_shared_leak_canaries(harness, session_route, view):
    h, client = harness
    for viewer in ROLES:
        response = client.get(
            url(h, session_route), params={"view": view}, headers=h.headers(viewer)
        )
        assert response.status_code == (200 if viewer in MEMBERS else 404), (
            response.text
        )
        h.assert_no_leak(response, viewer)
        if viewer in MEMBERS:
            data = (
                response.json()
                if session_route
                else response.json()["sessions"][0]["journal"]
            )
            assert len(data["received"]) == (
                2
                if view == "party" or viewer == "no_character"
                else 6
                if viewer == "dm"
                else 4
                if viewer == "player_a"
                else 3
            )
            assert data["learned"] == []
            assert (
                all(item["audience"] == "table" for item in data["received"])
                if view == "party"
                else True
            )
            assert all(item["body"] is not None for item in data["received"])


@pytest.mark.parametrize("viewer", ["outsider", "other_campaign"])
@pytest.mark.parametrize("session_route", [False, True])
@pytest.mark.parametrize(
    "query", [{"view": "bogus"}, {"limit": 0}, {"limit": "abc"}, {"cursor": "bad"}]
)
def test_nonmembers_404_before_query_validation(harness, viewer, session_route, query):
    h, client = harness
    response = client.get(
        url(h, session_route), params=query, headers=h.headers(viewer)
    )
    assert response.status_code == 404, response.text


@pytest.mark.parametrize("viewer", ROLES)
@pytest.mark.parametrize("session_id", ["bad", "not-a-uuid", str(uuid4())])
def test_session_scope_404_including_malformed_ids(harness, viewer, session_id):
    h, client = harness
    response = client.get(
        url(h, True, session_id=session_id),
        params={"view": "bogus"},
        headers=h.headers(viewer),
    )
    assert response.status_code == 404, response.text


def test_other_campaign_session_is_404(harness):
    h, client = harness
    response = client.get(
        url(h, True, session_id=h.rows["other_session"].id), headers=h.headers("dm")
    )
    assert response.status_code == 404


@pytest.mark.parametrize("session_route", [False, True])
def test_reveal_snapshot_visibility_and_silent_revocation_on_routes(
    harness, session_route
):
    h, client = harness
    entity = h.rows["partial"]
    name_only = h.rows["name_only"]
    pc = h.rows["character_a"].id
    reveal = SessionEvent(
        campaign_id=h.rows["campaign"].id,
        session_id=h.rows["campaign_session"].id,
        seq=11,
        kind="reveal",
        audience="pcs",
        audience_pc_ids=[pc],
        author_member_id=h.rows["member_dm"].id,
        body={
            "reveals": [
                {
                    "entity_id": entity.id,
                    "name": entity.name,
                    "entity_type": entity.entity_type,
                    "grant_scope": "partial",
                    "entity": {
                        "id": entity.id,
                        "name": entity.name,
                        "entity_type": entity.entity_type,
                        "revealed_details": h.rows["grant_partial"].revealed_details,
                    },
                }
            ]
        },
    )
    narration = SessionEvent(
        campaign_id=h.rows["campaign"].id,
        session_id=h.rows["campaign_session"].id,
        seq=12,
        kind="narration",
        audience="table",
        audience_pc_ids=[],
        author_member_id=h.rows["member_dm"].id,
        body={"entity_ids": [name_only.id, h.rows["private"].id, "invalid", {}]},
    )
    h.session.add_all([reveal, narration])
    h.session.commit()

    def read(viewer):
        response = client.get(url(h, session_route), headers=h.headers(viewer))
        assert response.status_code == 200
        h.assert_no_leak(response, viewer)
        return (
            response.json()
            if session_route
            else response.json()["sessions"][0]["journal"]
        )

    learned = read("player_a")
    assert (
        learned["learned"][0]["entity"]["revealed_details"]
        == h.rows["grant_partial"].revealed_details
    )
    assert {row["id"] for row in learned["people_and_places"]} == {
        entity.id,
        name_only.id,
    }
    for viewer in ("player_b", "no_character"):
        assert read(viewer)["learned"] == []
        assert read(viewer)["people_and_places"] == []
    h.session.delete(h.rows["grant_partial"])
    h.session.commit()
    revoked = read("player_a")
    assert revoked["learned"] == []
    assert {row["id"] for row in revoked["people_and_places"]} == {name_only.id}


@pytest.mark.parametrize(
    "query",
    [
        {"view": "bogus"},
        {"limit": 0},
        {"limit": 51},
        {"limit": "abc"},
        {"cursor": "bad"},
        {"cursor": "x" * 257},
    ],
)
def test_member_invalid_campaign_queries_are_422(harness, query):
    h, client = harness
    response = client.get(url(h), params=query, headers=h.headers("dm"))
    assert response.status_code == 422


@pytest.mark.parametrize(
    "value",
    [
        {},
        [],
        [None, 1],
        ["2026-10-03T00:00:00", str(uuid4())],
        ["2026-10-03T00:00:00Z", "bad"],
    ],
)
def test_malformed_cursor_payloads_are_422(harness, value):
    h, client = harness
    cursor = base64.urlsafe_b64encode(json.dumps(value).encode()).decode()
    response = client.get(url(h), params={"cursor": cursor}, headers=h.headers("dm"))
    assert response.status_code == 422


def test_campaign_pagination_ties_and_one_filtered_event_query(harness):
    h, client = harness
    timestamp = datetime(2026, 10, 3, tzinfo=timezone.utc)
    h.rows["campaign_session"].started_at = timestamp
    extra = [
        GameSession(
            campaign_id=h.rows["campaign"].id,
            status="ended",
            started_at=timestamp if index < 3 else timestamp - timedelta(days=index),
        )
        for index in range(6)
    ]
    h.session.add_all(extra)
    h.session.commit()
    expected = [
        row.id
        for row in sorted(
            [h.rows["campaign_session"], *extra],
            key=lambda row: (row.started_at, row.id),
            reverse=True,
        )
    ]
    queries = []

    def record(connection, cursor, statement, parameters, context, executemany):
        if (
            statement.lstrip().startswith("SELECT")
            and "FROM session_event" in statement
        ):
            queries.append(statement)

    sql_event.listen(h.session.get_bind(), "before_cursor_execute", record)
    seen, cursor = [], None
    try:
        while True:
            params = {"limit": 2}
            if cursor is not None:
                params["cursor"] = cursor
            queries.clear()
            response = client.get(url(h), params=params, headers=h.headers("player_a"))
            assert response.status_code == 200, response.text
            h.assert_no_leak(response, "player_a")
            page = response.json()
            assert len(page["sessions"]) <= 2
            assert len(queries) == 1, queries
            assert "campaign_id" in queries[0] and "audience" in queries[0]
            seen.extend(row["session_id"] for row in page["sessions"])
            cursor = page["next_cursor"]
            if cursor is None:
                break
        assert seen == expected
    finally:
        sql_event.remove(h.session.get_bind(), "before_cursor_execute", record)


def test_journal_event_read_is_bounded_with_explicit_truncation(harness):
    h, client = harness
    session_id = h.rows["campaign_session"].id
    campaign_id = h.rows["campaign"].id
    headers = h.headers("player_a")

    def read_session():
        response = client.get(url(h, True), headers=headers)
        assert response.status_code == 200, response.text
        h.assert_no_leak(response, "player_a")
        return response.json()

    # A small stream folds completely with no overflow flag.
    assert read_session()["truncated"] is False

    existing = h.session.exec(
        select(SessionEvent).where(SessionEvent.session_id == session_id)
    ).all()
    start = max(row.seq for row in existing) + 1
    overflow = 10
    bulk = [
        SessionEvent(
            campaign_id=campaign_id,
            session_id=session_id,
            seq=start + index,
            kind="handout",
            audience="table",
            audience_pc_ids=[],
            author_member_id=h.rows["member_dm"].id,
            body={"index": index},
        )
        for index in range(JOURNAL_EVENTS_PER_SESSION + overflow)
    ]
    h.session.add_all(bulk)
    h.session.commit()
    total = h.session.exec(
        select(SessionEvent).where(SessionEvent.session_id == session_id)
    ).all()
    assert len(total) > JOURNAL_EVENTS_PER_SESSION

    statements = []

    def record(connection, cursor, statement, parameters, context, executemany):
        if (
            statement.lstrip().startswith("SELECT")
            and "FROM session_event" in statement
        ):
            statements.append(statement)

    sql_event.listen(h.session.get_bind(), "before_cursor_execute", record)
    try:
        data = read_session()
    finally:
        sql_event.remove(h.session.get_bind(), "before_cursor_execute", record)

    # The event read stays bounded and says so: earliest budgeted rows fold,
    # the probe tail is dropped, and the flag is explicit.
    assert data["truncated"] is True
    assert len(data["received"]) <= JOURNAL_EVENTS_PER_SESSION
    assert statements, "expected the session journal to read session_event rows"
    # One bounded read: an explicit LIMIT plus the per-session row_number
    # cap, so neither the statement count nor the row count can grow with
    # the session length.
    assert len(statements) == 1
    assert all("LIMIT" in statement.upper() for statement in statements)
    assert all("ROW_NUMBER" in statement.upper() for statement in statements)
    received_ids = {entry["id"] for entry in data["received"]}
    assert bulk[0].id in received_ids
    assert all(row.id not in received_ids for row in bulk[-overflow:])

    response = client.get(url(h), params={"limit": 50}, headers=headers)
    assert response.status_code == 200, response.text
    h.assert_no_leak(response, "player_a")
    entry = next(
        row for row in response.json()["sessions"] if row["session_id"] == session_id
    )
    assert entry["journal"]["truncated"] is True
    assert len(entry["journal"]["received"]) <= JOURNAL_EVENTS_PER_SESSION


@pytest.mark.parametrize("session_route", [False, True])
@pytest.mark.parametrize("viewer", ["dm", "player_a"])
def test_party_budget_ignores_private_and_retracted_events(
    harness, session_route, viewer
):
    h, client = harness
    session_id = h.rows["campaign_session"].id
    campaign_id = h.rows["campaign"].id
    existing = h.session.exec(
        select(SessionEvent).where(SessionEvent.session_id == session_id)
    ).all()
    start = max(row.seq for row in existing) + 1
    retracted_at = datetime.now(timezone.utc)

    def event(index, audience, **extra):
        return SessionEvent(
            campaign_id=campaign_id,
            session_id=session_id,
            seq=start + index,
            kind="handout",
            audience=audience,
            audience_pc_ids=[],
            author_member_id=h.rows["member_dm"].id,
            body={"index": index},
            **extra,
        )

    # Enough DM-only and retracted table rows ahead of one live table handout
    # to exhaust the budget if the Party view ranked them.
    noise = JOURNAL_EVENTS_PER_SESSION + 5
    rows = [event(i, "dm") for i in range(noise)]
    rows += [event(noise + i, "table", retracted_at=retracted_at) for i in range(noise)]
    live = event(2 * noise, "table")
    rows.append(live)
    h.session.add_all(rows)
    h.session.commit()

    response = client.get(
        url(h, session_route), params={"view": "party"}, headers=h.headers(viewer)
    )
    assert response.status_code == 200, response.text
    h.assert_no_leak(response, viewer)
    data = (
        response.json()
        if session_route
        else next(
            row["journal"]
            for row in response.json()["sessions"]
            if row["session_id"] == session_id
        )
    )
    assert data["truncated"] is False
    received_ids = {entry["id"] for entry in data["received"]}
    assert live.id in received_ids
    assert all(entry["audience"] == "table" for entry in data["received"])


def test_events_project_safe_author_and_recipient_labels(harness):
    h, client = harness
    cid = h.rows["campaign"].id
    sid = h.rows["campaign_session"].id
    pc_a = h.rows["character_a"]
    pc_b = h.rows["character"]

    # Player A rolls to table; DM whispers to both PCs.
    rolled = client.post(
        f"/api/grimoire/campaigns/{cid}/sessions/{sid}/rolls",
        headers=h.headers("player_a"),
        json={"formula": "d20 + 3", "label": "Perception", "visibility": "table"},
    )
    assert rolled.status_code == 200, rolled.text
    assert rolled.json()["author_label"] == pc_a.character_name
    assert rolled.json()["recipient_labels"] == []

    whisper = client.post(
        f"/api/grimoire/campaigns/{cid}/sessions/{sid}/events",
        headers=h.headers("dm"),
        json={
            "kind": "narration",
            "audience": "pcs",
            "audience_pc_ids": [pc_a.id, pc_b.id],
            "body": {"text": "You both spot the loose stone."},
        },
    )
    assert whisper.status_code == 200, whisper.text
    assert whisper.json()["author_label"] == h.rows["campaign"].dm_name
    assert set(whisper.json()["recipient_labels"]) == {
        pc_a.character_name,
        pc_b.character_name,
    }

    # Player B sees Player A's character name on the table roll, but only their
    # own character name in recipient_labels on the multi-PC whisper.
    b_events = client.get(
        f"/api/grimoire/campaigns/{cid}/sessions/{sid}/events",
        headers=h.headers("player_b"),
    )
    assert b_events.status_code == 200
    h.assert_no_leak(b_events, "player_b")
    by_id = {row["id"]: row for row in b_events.json()}
    assert by_id[rolled.json()["id"]]["author_label"] == pc_a.character_name
    assert by_id[rolled.json()["id"]]["author_member_id"] is None
    assert by_id[whisper.json()["id"]]["author_label"] == h.rows["campaign"].dm_name
    assert by_id[whisper.json()["id"]]["recipient_labels"] == [pc_b.character_name]
