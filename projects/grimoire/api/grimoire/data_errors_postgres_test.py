"""A value that PostgreSQL refuses gets an answer. A fault of the server does not."""

from types import SimpleNamespace

import pytest
from auth.api import Authority, Principal, PrincipalKind
from fastapi import FastAPI, Response
from fastapi.testclient import TestClient
from sqlalchemy import text
from sqlalchemy.exc import DataError
from sqlalchemy.pool import NullPool
from sqlmodel import Session, create_engine, func, select

from grimoire.access import get_authenticated_identity
from grimoire.admission import require_admission
from grimoire.app import app as corpus_app
from grimoire.app_campaign import register
from grimoire.data_errors import answer_bad_values
from grimoire.db import get_corpus_session, get_session
from grimoire.models import (
    AppUser,
    Campaign,
    CampaignMember,
    GameSession,
    Note,
    PlayerCharacter,
    SessionEvent,
)

EMAIL = "data-errors@example.test"
TEXT = "The text has a character that Grimoire cannot store."
NUMBER = "A number is out of range."


@pytest.fixture(scope="module")
def lane(pg):
    """The campaign app and the corpus app on one database with one live table."""
    engine = create_engine(pg.url, poolclass=NullPool)

    def sessions():
        with Session(engine) as session:
            yield session

    campaign_app = FastAPI()
    register(campaign_app)
    overrides = {
        get_session: sessions,
        get_corpus_session: sessions,
        require_admission: lambda: None,
        get_authenticated_identity: lambda: Principal(
            subject="data-errors",
            issuer="https://auth.example/",
            actor=(),
            scope=(),
            groups=(),
            email=EMAIL,
            email_verified=True,
            kind=PrincipalKind.HUMAN,
            authority=Authority.STANDING,
        ),
    }
    with Session(engine) as session:
        dm, campaign = AppUser(email=EMAIL), Campaign(name="Data errors")
        session.add_all([dm, campaign])
        session.flush()
        live = GameSession(campaign_id=campaign.id)
        session.add_all(
            [
                live,
                CampaignMember(campaign_id=campaign.id, app_user_id=dm.id, role="dm"),
            ]
        )
        session.commit()
        ids = SimpleNamespace(campaign=campaign.id, live=live.id)
    corpus_app.dependency_overrides = campaign_app.dependency_overrides = overrides
    try:
        yield SimpleNamespace(
            engine=engine,
            campaign=TestClient(campaign_app, raise_server_exceptions=False),
            corpus=TestClient(corpus_app, raise_server_exceptions=False),
            ids=vars(ids),
        )
    finally:
        corpus_app.dependency_overrides = {}
        engine.dispose()


TABLE = "/api/grimoire/campaigns/{campaign}"
EVENTS = TABLE + "/sessions/{live}/events"


@pytest.mark.parametrize(
    "path,body,detail",
    [
        (TABLE + "/notes", {"kind": "dm", "title": "a", "markdown": "a\x00b"}, TEXT),
        (TABLE + "/characters", {"character_name": "a\x00b"}, TEXT),
        # These two become JSON in the database.
        (
            TABLE + "/sessions/{live}/rolls",
            {"formula": "1d20", "label": "a\x00b"},
            TEXT,
        ),
        (
            EVENTS,
            {
                "kind": "handout",
                "audience": "table",
                "body": {"title": "a", "markdown": "a\x00b"},
            },
            TEXT,
        ),
        (TABLE + "/characters", {"character_name": "a", "level": 2**31}, NUMBER),
    ],
)
def test_a_value_that_cannot_be_stored_is_refused(lane, path, body, detail):
    response = lane.campaign.post(path.format(**lane.ids), json=body)
    assert (response.status_code, response.json()) == (422, {"detail": detail})
    with Session(lane.engine) as session:
        for model in (Note, PlayerCharacter, SessionEvent):
            assert session.scalar(select(func.count()).select_from(model)) == 0


@pytest.mark.parametrize(
    "path,detail",
    [
        (TABLE + "/knowledge/search?q=a%00b", TEXT),
        ("/api/grimoire/corpus/entities?q=a%00b", TEXT),
        (EVENTS + "?after=9223372036854775808", NUMBER),
    ],
)
def test_a_value_that_cannot_be_sought_is_refused(lane, path, detail):
    response = lane.campaign.get(path.format(**lane.ids))
    assert (response.status_code, response.json()) == (422, {"detail": detail})


@pytest.mark.parametrize(
    "path,body",
    [
        ("/characters", '{"character_name":"a\\ud83d"}'),
        ("/notes", '{"kind":"dm","title":"a\\ud83d","markdown":"b"}'),
        # This one becomes JSON in the database.
        ("/sessions/{live}/rolls", '{"formula":"1d20","label":"a\\ud83d"}'),
    ],
)
def test_half_of_an_emoji_is_refused(lane, path, body):
    response = lane.campaign.post(
        (TABLE + path).format(**lane.ids),
        content=body,
        headers={"content-type": "application/json"},
    )
    assert (response.status_code, response.json()) == (422, {"detail": TEXT})


def test_the_corpus_app_refuses_the_same_values(lane):
    response = lane.corpus.get("/api/grimoire/search?q=a%00b")
    assert (response.status_code, response.json()) == (422, {"detail": TEXT})
    assert response.headers["cache-control"] == "private, no-store"


@pytest.mark.parametrize(
    "words",
    [
        "PostgreSQL text fields cannot contain NUL (0x00) bytes",
        "invalid input syntax for type json",
    ],
)
def test_an_id_that_reads_like_a_message_is_not_found(lane, words):
    """PostgreSQL quotes the refused id in its message."""
    response = lane.corpus.get(f"/api/grimoire/entities/{words}")
    assert (response.status_code, response.json()) == (404, {"detail": "not found"})


def test_a_path_with_a_malformed_id_is_not_found(lane):
    for path in (
        "/api/grimoire/campaigns/not-a-uuid",
        TABLE + "/entities/not-a-uuid",
        TABLE + "/notes/not-a-uuid",
        TABLE + "/sessions/not-a-uuid/events",
        "/api/grimoire/corpus/entities/not-a-uuid",
        "/api/grimoire/corpus/adventures/not-a-uuid",
        "/api/grimoire/corpus/chunks/not-a-uuid",
    ):
        response = lane.campaign.get(path.format(**lane.ids))
        assert response.status_code == 404, (path, response.text)
    response = lane.campaign.patch(
        (TABLE + "/grants/not-a-uuid").format(**lane.ids),
        json={"grant_scope": "full"},
    )
    assert response.status_code == 404, response.text


@pytest.mark.parametrize(
    "fault,values",
    [
        ("SELECT 1 / 0", {}),
        # The errors of these two come from psycopg and have no code either. The
        # word NULL is in the statement of the second.
        ("SELECT 'infinity'::timestamptz", {}),
        ("SELECT CAST(:x AS text[]), NULL", {"x": [1, "a"]}),
    ],
)
def test_a_fault_of_the_server_stays_a_500(lane, fault, values):
    app = FastAPI()
    answer_bad_values(app)

    @app.get("/")
    def read():
        with lane.engine.connect() as connection:
            connection.execute(text(fault), values).all()

    client = TestClient(app, raise_server_exceptions=False)
    assert client.get("/").status_code == 500
    # The log of the server shows the error itself.
    with pytest.raises(DataError):
        TestClient(app).get("/")


def test_a_header_that_cannot_be_written_stays_a_500():
    app = FastAPI()
    answer_bad_values(app)

    @app.get("/")
    def read():
        return Response(headers={"x-name": "\u017baba"})

    with pytest.raises(UnicodeEncodeError):
        TestClient(app).get("/")
