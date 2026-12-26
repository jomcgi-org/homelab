from datetime import datetime, timedelta, timezone

import hashlib
import json
import logging
import re
import sqlite3
from contextlib import closing, nullcontext
from functools import partial
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
import sys
import threading
import types
from unittest.mock import MagicMock
from urllib.error import HTTPError

import pytest
from jsonschema import Draft7Validator

import runtime

FINISHED = datetime(2026, 11, 2, 12, tzinfo=timezone.utc)
LABELS = [
    {"id": 7, "name": "Private"},
    {"id": 8, "name": "security"},
    {"id": 9, "name": "INTSEC"},
    {"id": 10, "name": "deferred"},
]


def public_id(session):
    return "session-" + hashlib.sha256(session.encode()).hexdigest()


def no_secrets(bodies):
    return set()


def secret_scan(bodies):
    return {i for i, body in enumerate(bodies) if b"SECRET" in body}


def validate(docs):
    schema = json.loads(
        (Path(__file__).parent / "schema/v1/snapshot.schema.json").read_text()
    )
    story, goals, issues, sessions = docs
    validator = Draft7Validator(schema)
    for doc in [story, *goals.values(), *issues.values(), *sessions.values()]:
        validator.validate(doc)


class Store:
    """The connector views: delivery facts and the text of eligible messages.

    The store test checks that storyboard_prose_messages holds completed HOME
    tasks that the binding's own agent ran, never the security agent's.
    """

    def __init__(self, monkeypatch, messages, merged_at=None, prs=(), verdicts=()):
        self.queried = []
        self.messages = messages
        self.merged_at = merged_at
        self.prs = prs
        self.verdicts = verdicts
        monkeypatch.setattr(runtime, "delivery", self.delivery)
        monkeypatch.setattr(runtime, "session_messages", self.session_messages)
        monkeypatch.setattr(runtime, "pull_requests", self.pull_requests)
        monkeypatch.setattr(runtime, "reviews", self.reviews)
        monkeypatch.setattr(runtime, "check_views", lambda cursor, usage_stats: None)

    def pull_requests(self, cursor, project, issue_id):
        assert project == "HOME"
        self.queried.append(("pull_requests", issue_id))
        return [dict(pr) for issue, pr in self.prs if issue == issue_id]

    def reviews(self, cursor, project, issue_id):
        assert project == "HOME"
        self.queried.append(("reviews", issue_id))
        return [dict(v) for issue, v in self.verdicts if issue == issue_id]

    def delivery(self, cursor, project, issue_id):
        self.queried.append(("delivery", issue_id))
        return dict(
            issue_key=f"HOME-{issue_id}",
            state="done" if self.merged_at else "review",
            merged_at=self.merged_at,
            pr_number=10,
            review_rounds=0,
        )

    def session_messages(self, cursor, project, issue_id):
        assert project == "HOME"
        self.queried.append(("messages", issue_id))
        return [
            dict(session_id=session, task_id=task, finished_at=at, text=text)
            for issue, session, task, at, text in self.messages
            if issue == issue_id
        ]


def board(*issues):
    return [
        dict(
            id=i,
            identifier=f"HOME-{i}",
            projectId=project,
            labelIds=labels,
            title="private-user shipped",
            description="Asked by a@test.dev",
            createdAt="2026-11-02T00:00:00Z",
        )
        for i, project, labels in issues
    ]


PROJECT = {
    "project": {"id": 1},
    "labels": LABELS,
    "assignees": [{"userId": "private-user"}],
}


def test_private_and_security_issues_never_reach_the_connector(monkeypatch):
    store = Store(monkeypatch, [(i, "s", "t", FINISHED, "Reply") for i in range(2, 7)])
    items = board(
        (2, 2, []),  # another project
        (3, 1, [7]),  # Private
        (4, 1, [10]),  # deferred only: public
        (5, 1, [8]),  # security
        (6, 1, [10, 9]),  # INTSEC
    )
    _, _, issues, sessions = runtime.documents(None, "HOME", PROJECT, items, no_secrets)
    assert store.queried == [
        ("delivery", 4),
        ("pull_requests", 4),
        ("reviews", 4),
        ("messages", 4),
    ]
    assert list(issues) == ["HOME-4"]
    assert [s["issueKey"] for s in sessions.values()] == ["HOME-4"]


def test_normal_session_publishes_by_default(monkeypatch):
    later = datetime(2026, 11, 2, 14, tzinfo=timezone.utc)
    Store(
        monkeypatch,
        [
            (4, "s", "code", FINISHED, "Update from private-user"),
            (4, "s", "code", FINISHED, "Opened the PR"),
            (4, "s", "revise", later, "Fixed the review finding"),
        ],
        merged_at=datetime(2026, 11, 3, tzinfo=timezone.utc),
    )
    docs = runtime.documents(None, "HOME", PROJECT, board((4, 1, [])), no_secrets)
    story, goals, issues, sessions = docs
    (session,) = sessions.values()
    assert session["id"] == public_id("s")
    assert session["title"] == "[redacted] shipped"
    assert session["turns"] == [
        dict(
            number=1,
            at="2026-11-02T12:00:00.000Z",
            role="assistant",
            withheld=False,
            text="Update from [redacted]",
            toolCalls=[],
        ),
        dict(
            number=2,
            at="2026-11-02T12:00:00.000Z",
            role="assistant",
            withheld=False,
            text="Opened the PR",
            toolCalls=[],
        ),
        dict(
            number=3,
            at="2026-11-02T14:00:00.000Z",
            role="assistant",
            withheld=False,
            text="Fixed the review finding",
            toolCalls=[],
        ),
    ]
    issue = issues["HOME-4"]
    assert issue["title"] == "[redacted] shipped"
    assert issue["description"] == "Asked by [redacted]"
    assert [(e["kind"], e.get("turn")) for e in issue["timeline"]] == [
        ("opened", None),
        ("session", 1),
        ("session", 2),
        ("session", 3),
        ("merged", None),
    ]
    assert goals["home"]["issueKeys"] == ["HOME-4"]
    assert goals["home"]["burnUp"] == [
        dict(date="2026-11-02", shipped=0, total=1),
        dict(date="2026-11-03", shipped=1, total=1),
    ]
    assert story["stats"]["mergeHours"]["value"] == 24
    assert story["recentlyShipped"][0]["state"] == "Shipped"
    assert "private-user" not in json.dumps(docs)
    assert "a@test.dev" not in json.dumps(docs)
    validate(docs)


def test_closed_tracker_column_settles_an_open_work_item(monkeypatch):
    # An activation follow-up stays in review at the connector with no PR.
    # Its tracker column decides once the issue is Done or Canceled.
    Store(monkeypatch, [(i, f"s{i}", "t", FINISHED, "Observed") for i in (4, 5, 6)])
    project = dict(
        PROJECT,
        columns=[
            dict(id=3, stateType="started"),
            dict(id=4, stateType="completed"),
            dict(id=5, stateType="canceled"),
        ],
    )
    items = board((4, 1, []), (5, 1, []), (6, 1, []))
    for item, column in zip(items, (4, 5, 3)):
        item["columnId"] = column
    docs = runtime.documents(None, "HOME", project, items, no_secrets)
    _, _, issues, sessions = docs
    assert {k: v["state"] for k, v in issues.items()} == {
        "HOME-4": "Shipped",
        "HOME-5": "Stopped",
        "HOME-6": "In review",
    }
    assert sorted(s["state"] for s in sessions.values()) == [
        "In review",
        "Shipped",
        "Stopped",
    ]
    validate(docs)


def test_secret_scan_withholds_matching_turns_and_issue_text(monkeypatch, caplog):
    Store(
        monkeypatch,
        [
            (4, "s", "code", FINISHED, "Set the key to SECRET"),
            (4, "s", "code", FINISHED, "Opened the PR"),
        ],
    )
    items = board((4, 1, []))
    items[0]["title"] = "Rotate SECRET"
    with caplog.at_level(logging.WARNING, logger=runtime.__name__):
        docs = runtime.documents(None, "HOME", PROJECT, items, secret_scan)
    _, _, issues, sessions = docs
    assert "SECRET" not in json.dumps(docs)
    (session,) = sessions.values()
    assert session["turns"] == [
        dict(number=1, at="2026-11-02T12:00:00.000Z", role="assistant", withheld=True),
        dict(
            number=2,
            at="2026-11-02T12:00:00.000Z",
            role="assistant",
            withheld=False,
            text="Opened the PR",
            toolCalls=[],
        ),
    ]
    # A matching title falls back to the issue key. The description, which
    # the scan does not match, still publishes.
    assert issues["HOME-4"]["title"] == session["title"] == "HOME-4"
    assert issues["HOME-4"]["description"] == "Asked by [redacted]"
    assert [e["kind"] for e in issues["HOME-4"]["timeline"]] == [
        "opened",
        "session",
        "session",
    ]
    assert caplog.messages == [
        "withheld issue text of HOME-4: secret scan",
        f"withheld turn 1 of {public_id('s')} in HOME-4: secret scan",
    ]
    assert "SECRET" not in caplog.text
    validate(docs)


@pytest.mark.parametrize("label", [7, 8, 9])
def test_issue_stops_publishing_once_private_or_security_labelled(monkeypatch, label):
    store = Store(monkeypatch, [(4, "s", "code", FINISHED, "Coded it")])
    items = board((4, 1, []))
    _, _, issues, sessions = runtime.documents(None, "HOME", PROJECT, items, no_secrets)
    assert list(issues) == ["HOME-4"] and len(sessions) == 1
    # The next cycle reads the new label from itsaplan before any connector read.
    store.queried.clear()
    items[0]["labelIds"] = [label]
    story, goals, issues, sessions = runtime.documents(
        None, "HOME", PROJECT, items, no_secrets
    )
    assert issues == {} and sessions == {}
    assert goals["home"]["issueKeys"] == [] and story["recentlyShipped"] == []
    assert store.queried == []


def test_session_linked_to_two_issues_stops_the_cycle(monkeypatch):
    Store(
        monkeypatch,
        [(4, "s", "a", FINISHED, "First"), (5, "s", "b", FINISHED, "Second")],
    )
    with pytest.raises(ValueError, match="multiple issues"):
        runtime.documents(
            None, "HOME", PROJECT, board((4, 1, []), (5, 1, [])), no_secrets
        )


OPENED = datetime(2026, 11, 2, 11, tzinfo=timezone.utc)
SUMMARY = (
    "Reviewed the change for private-user.\n\n### Blocking\n\n- **medium** Guard it.\n\n"
    "What each kind asks for:\n\n- **Defect**: change the code.\n\n"
    "<!-- factory-review:ticket-reply-reviewed 1 -->\n\n"
    "Reviewed 942a5759c007 by the kagent agent `ns/reviewer` as task `t`. Footer."
)


def review_store(
    monkeypatch, summary=SUMMARY, pr_title="Guard the list", rounds=(1, 2)
):
    return Store(
        monkeypatch,
        [(4, "s", "code", FINISHED, "Coded it")],
        merged_at=datetime(2026, 11, 3, tzinfo=timezone.utc),
        prs=[(4, dict(pr_number=10, title=pr_title, opened_at=OPENED))],
        verdicts=[
            (
                4,
                dict(
                    pr_number=10,
                    head_sha=head,
                    conclusion=conclusion,
                    title=title,
                    summary=text,
                    completed_at=at,
                    review_round=round,
                ),
            )
            for head, conclusion, title, text, at, round in [
                ("a", "failure", "1 blocking finding", summary, FINISHED, rounds[0]),
                (
                    "b",
                    "success",
                    "No blocking findings",
                    "Clean.",
                    datetime(2026, 11, 2, 15, tzinfo=timezone.utc),
                    rounds[1],
                ),
            ]
        ],
    )


def test_pull_request_and_review_rounds_join_the_timeline(monkeypatch):
    review_store(monkeypatch)
    docs = runtime.documents(None, "HOME", PROJECT, board((4, 1, [])), no_secrets)
    issue = docs[2]["HOME-4"]
    assert [
        (e["kind"], e["at"], e.get("round"), e.get("outcome"))
        for e in issue["timeline"]
    ] == [
        ("opened", "2026-11-02T00:00:00.000Z", None, None),
        ("pullRequest", "2026-11-02T11:00:00.000Z", None, None),
        ("session", "2026-11-02T12:00:00.000Z", None, None),
        ("review", "2026-11-02T12:00:00.000Z", 1, "Changes requested"),
        ("review", "2026-11-02T15:00:00.000Z", 2, "Approved"),
        ("merged", "2026-11-03T00:00:00.000Z", None, None),
    ]
    # Without review_detail, nothing outside the deployed site's schema
    # publishes: no PR titles and no findings.
    assert "pullRequests" not in issue
    assert not any("findings" in e for e in issue["timeline"])
    assert "Guard" not in json.dumps(docs)
    validate(docs)


def test_review_rounds_come_from_the_connector(monkeypatch):
    # The PR was in review before verdicts were recorded, and its second
    # verdict is on a rebase head: the connector keeps round 3 for both.
    review_store(monkeypatch, rounds=(3, 3))
    docs = runtime.documents(None, "HOME", PROJECT, board((4, 1, [])), no_secrets)
    reviews = [e for e in docs[2]["HOME-4"]["timeline"] if e["kind"] == "review"]
    assert [(e["round"], e["outcome"]) for e in reviews] == [
        (3, "Changes requested"),
        (3, "Approved"),
    ]
    validate(docs)


def test_review_detail_publishes_cleaned_redacted_findings(monkeypatch):
    review_store(monkeypatch)
    docs = runtime.documents(
        None, "HOME", PROJECT, board((4, 1, [])), no_secrets, review_detail=True
    )
    issue = docs[2]["HOME-4"]
    assert issue["pullRequests"] == [dict(number=10, title="Guard the list")]
    first, second = [e for e in issue["timeline"] if e["kind"] == "review"]
    assert first["findings"] == (
        "1 blocking finding\n\nReviewed the change for [redacted].\n\n"
        "### Blocking\n\n- **medium** Guard it."
    )
    assert second["findings"] == "No blocking findings\n\nClean."
    assert "private-user" not in json.dumps(docs)
    validate(docs)


def test_secret_scan_withholds_review_findings_and_pr_titles(monkeypatch, caplog):
    review_store(monkeypatch, summary="Key is SECRET", pr_title="Rotate SECRET")
    with caplog.at_level(logging.WARNING, logger=runtime.__name__):
        docs = runtime.documents(
            None, "HOME", PROJECT, board((4, 1, [])), secret_scan, review_detail=True
        )
    assert "SECRET" not in json.dumps(docs)
    issue = docs[2]["HOME-4"]
    assert issue["pullRequests"] == []
    first, second = [e for e in issue["timeline"] if e["kind"] == "review"]
    # A withheld round keeps only its header.
    assert first == dict(
        kind="review",
        at="2026-11-02T12:00:00.000Z",
        prNumber=10,
        round=1,
        outcome="Changes requested",
        text="Changes requested",
    )
    assert second["findings"] == "No blocking findings\n\nClean."
    assert caplog.messages == [
        "withheld review 1 of PR 10 in HOME-4: secret scan",
        "withheld title of PR 10 in HOME-4: secret scan",
    ]
    assert "SECRET" not in caplog.text
    validate(docs)


@pytest.mark.parametrize("label", [7, 8, 9])
def test_private_issue_reviews_are_never_read(monkeypatch, label):
    store = review_store(monkeypatch)
    items = board((4, 1, [label]))
    _, _, issues, _ = runtime.documents(
        None, "HOME", PROJECT, items, no_secrets, review_detail=True
    )
    assert issues == {} and store.queried == []


@pytest.fixture
def plan(monkeypatch):
    """An itsaplan API with project HOME. A test changes its answers."""
    api = types.SimpleNamespace(
        requests=[],
        answers={
            "/api/projects/HOME": {
                "project": {"id": 1, "key": "HOME"},
                "permissions": {"work_items": {"read": True, "write": False}},
            },
            "/api/projects/HOME/issues/board": {"issues": [{"id": 4}]},
        },
    )

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            api.requests.append((self.path, self.headers["x-api-key"]))
            answer = api.answers[self.path]
            if isinstance(answer, str):
                self.send_response(302)
                self.send_header("location", answer)
                self.end_headers()
                return
            self.send_response(200)
            self.end_headers()
            self.wfile.write(json.dumps(answer).encode())

        def log_message(self, *args):
            pass

    with HTTPServer(("127.0.0.1", 0), Handler) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        monkeypatch.setenv("ITSAPLAN_URL", f"http://127.0.0.1:{server.server_port}/api")
        monkeypatch.setenv("ITSAPLAN_KEY", "key")
        yield api
        server.shutdown()


def test_board_comes_with_its_project(plan):
    project, issues = runtime.read_board("HOME")
    assert project["project"]["id"] == 1 and issues == [{"id": 4}]
    assert plan.requests == [(path, "key") for path in plan.answers]


@pytest.mark.parametrize(
    "field, value, reason",
    [
        ("project", {"id": 1, "key": "INTSEC"}, "unexpected project"),
        ("permissions", {"work_items": {}}, "read-only"),
        ("permissions", {"work_items": {"read": True, "write": True}}, "read-only"),
    ],
)
def test_board_read_fails_on_a_wrong_project_or_right(plan, field, value, reason):
    plan.answers["/api/projects/HOME"][field] = value
    with pytest.raises(ValueError, match=reason):
        runtime.read_board("HOME")
    assert len(plan.requests) == 1


def test_itsaplan_key_does_not_follow_a_redirect(plan):
    plan.answers["/api/projects/HOME"] = "/elsewhere"
    with pytest.raises(HTTPError, match="302"):
        runtime.read_board("HOME")
    assert len(plan.requests) == 1


@pytest.fixture
def full_cycle(monkeypatch):
    """Run main with the deployed flags at a given time. Return what it wrote."""
    for name, value in {
        "ITSAPLAN_KEY": "key",
        "PUBLIC_PROJECT": "HOME",
        "DATABASE_URL": "database",
        "AWS_ENDPOINT_URL": "store",
        "BUCKET": "bucket",
        "PUBLISH_REVIEW_DETAIL": "true",
        "PUBLISH_USAGE_STATS": "false",
    }.items():
        monkeypatch.setenv(name, value)
    for name in ("STORYBOARD_AGENT_URL", "PUBLISH_ISSUE_INDEX"):
        monkeypatch.delenv(name, raising=False)

    s3 = MagicMock()
    s3.exceptions.NoSuchKey = KeyError
    s3.get_object.side_effect = KeyError
    s3.get_paginator.return_value.paginate.return_value = []
    for name in ("boto3", "psycopg", "psycopg.rows"):
        module = types.ModuleType(name)
        module.client = lambda *args, **kwargs: s3
        module.connect = MagicMock()
        module.dict_row = None
        monkeypatch.setitem(sys.modules, name, module)

    # The last scan covers every object, so it must see the notice.
    scanned = []

    def scan(bodies):
        scanned[:] = bodies
        return set()

    monkeypatch.setattr(
        runtime, "documents", partial(runtime.documents, scan=no_secrets)
    )
    monkeypatch.setattr(runtime, "publish", partial(runtime.publish, scan=scan))

    def run(at, items):
        class Clock(datetime):
            @classmethod
            def now(cls, tz=None):
                return at.astimezone(tz)

        monkeypatch.setattr(runtime, "datetime", Clock)
        monkeypatch.setattr(runtime, "read_board", lambda key: (PROJECT, items))
        runtime.main()
        written = {
            call.kwargs["Key"]: call.kwargs["Body"]
            for call in s3.put_object.call_args_list
        }
        assert sorted(scanned) == sorted(written.values())
        schema = json.loads(
            (Path(__file__).parent / "schema/v1/snapshot.schema.json").read_text()
        )
        for body in written.values():
            Draft7Validator(schema).validate(json.loads(body))
        manifest = json.loads(written["manifest.json"])
        assert datetime.fromisoformat(manifest["generatedAt"]) == at
        return json.loads(written[manifest["story"]])

    return run


def late(date):
    return (
        f"The newest work in this data is from {date}. "
        "Newer work of the factory is not published here yet."
    )


@pytest.mark.parametrize(
    "age, notice",
    [(47, ""), (48, ""), (49, late("2 November 2026"))],
)
def test_story_says_when_its_newest_event_is_old(monkeypatch, full_cycle, age, notice):
    Store(monkeypatch, [(4, "s", "t", OPENED, "Reply")], merged_at=FINISHED)
    story = full_cycle(FINISHED + timedelta(hours=age), board((4, 1, [])))
    assert story["notice"] == notice
    if notice:
        assert re.fullmatch(r"[A-Za-z0-9 .]+", notice)
        assert re.findall(r"\d+", notice) == ["2", "2026"]


@pytest.mark.parametrize(
    "age, notice",
    [(47, ""), (49, late("3 November 2026"))],
)
def test_newest_event_can_be_a_review_of_any_issue(
    monkeypatch, full_cycle, age, notice
):
    # 01:00 on 4 November in the source zone is 23:00 on 3 November in UTC.
    reviewed = datetime(2026, 11, 4, 1, tzinfo=timezone(timedelta(hours=2)))
    verdict = dict(
        pr_number=10,
        head_sha="a",
        conclusion="failure",
        title="1 blocking finding",
        summary="Guard it.",
        completed_at=reviewed,
        review_round=1,
    )
    # HOME-4 sorts first and holds the review. HOME-5 has older events only.
    Store(monkeypatch, [], merged_at=FINISHED, verdicts=[(4, verdict)])
    story = full_cycle(reviewed + timedelta(hours=age), board((4, 1, []), (5, 1, [])))
    assert story["notice"] == notice


def test_labels_can_empty_the_story(monkeypatch, full_cycle):
    store = Store(monkeypatch, [])
    story = full_cycle(FINISHED, board((4, 1, [7]), (5, 1, [8])))
    assert story["notice"] == ""
    assert written()["manifest.json"]["issues"] == {}
    assert store.queried == []


@pytest.mark.parametrize("value", [None, ""])
def test_cycle_fails_without_the_itsaplan_key(monkeypatch, full_cycle, value):
    # The CronJob can run before the factory chart's PostSync bootstrap
    # writes the key. The chart reads it as optional, so the pod starts.
    if value is None:
        monkeypatch.delenv("ITSAPLAN_KEY")
    else:
        monkeypatch.setenv("ITSAPLAN_KEY", value)
    Store(monkeypatch, [])
    with pytest.raises(RuntimeError, match="ITSAPLAN_KEY is empty"):
        full_cycle(FINISHED, board((4, 1, [])))
    assert written() == {}


@pytest.mark.parametrize("read", ["read_board", "check_views", "delivery", "reviews"])
def test_cycle_fails_when_a_read_fails(monkeypatch, full_cycle, read):
    Store(monkeypatch, [])
    monkeypatch.setattr(runtime, "read_board", lambda key: (PROJECT, board((4, 1, []))))

    def lost(*args):
        raise ConnectionError("lost")

    monkeypatch.setattr(runtime, read, lost)
    with pytest.raises(ConnectionError, match="lost"):
        runtime.main()
    assert written() == {}


@pytest.mark.parametrize(
    "items",
    [
        [],
        board((4, 2, [])),
        board((4, "1", [])),
        [dict(item, archivedAt=FINISHED.isoformat()) for item in board((4, 1, []))],
    ],
    ids=["empty", "other project", "other type of ID", "archived"],
)
def test_cycle_fails_when_the_board_has_no_issue(monkeypatch, full_cycle, items):
    store = Store(monkeypatch, [])
    with pytest.raises(RuntimeError, match="the board has no issue of project HOME"):
        full_cycle(FINISHED, items)
    assert store.queried == [] and written() == {}


def test_cycle_fails_on_a_label_that_the_board_does_not_define(monkeypatch, full_cycle):
    store = Store(monkeypatch, [])
    with pytest.raises(KeyError, match="77"):
        full_cycle(FINISHED, board((4, 1, []), (5, 1, [77])))
    assert store.queried == [] and written() == {}


def test_model_answer_cannot_set_the_notice():
    answer = dict(headline="Ready", narrative=["Done."], chapters={})
    runtime.narrative.validate(answer, {}, {})
    with pytest.raises(ValueError, match="invalid story fields"):
        runtime.narrative.validate(dict(answer, notice="Done."), {}, {})


@pytest.fixture
def narrative_cycle():
    from io import BytesIO

    class Store:
        exceptions = types.SimpleNamespace(NoSuchKey=KeyError)

        def __init__(self):
            self.data = {}

        def get_object(self, Bucket, Key):
            return {"Body": BytesIO(self.data[Key])}

        def put_object(self, Bucket, Key, Body, **kwargs):
            self.data[Key] = Body

        def get_paginator(self, name):
            return types.SimpleNamespace(paginate=lambda **kwargs: [])

    store = Store()
    state = Store()
    answer = dict(
        headline="Shipped {{stat:merged}}",
        narrative=["Delivery advanced."],
        chapters={"home": ["Work shipped."]},
    )

    def cycle(hours, value, response):
        story = dict(
            headline="Factory delivery",
            narrative=[],
            stats={"merged": {"value": value}} if value is not None else {},
            goals=[dict(goalId="home", chapter=[])],
            recentlyShipped=[],
            workInProgress=[],
        )
        goals = {"home": dict(chapter=[])}
        now = FINISHED + timedelta(hours=hours)
        runtime.narrative.refresh(
            store, "bucket", state, "private", now, story, goals, response, secret_scan
        )
        runtime.publish(store, "bucket", now, story, goals, {}, {}, scan=secret_scan)
        assert "narrative-attempt.json" not in store.data
        assert "narrative-attempt.json" in state.data
        manifest = json.loads(store.data["manifest.json"])
        assert manifest["generatedAt"] == now.isoformat(timespec="seconds").replace(
            "+00:00", "Z"
        )
        public = json.loads(store.data[manifest["story"]])
        assert public["headline"] == answer["headline"]
        assert public["narrative"] == answer["narrative"]
        assert (
            json.loads(store.data[manifest["goals"]["home"]])["chapter"]
            == public["goals"][0]["chapter"]
            == answer["chapters"]["home"]
        )

    return cycle, state, answer


@pytest.mark.parametrize("operation", ["get_object", "put_object"])
def test_state_outage_publishes_manifest(operation, monkeypatch, narrative_cycle):
    cycle, state, answer = narrative_cycle
    cycle(0, 1, lambda facts: answer)

    def unavailable(**kwargs):
        raise OSError("state store unavailable")

    monkeypatch.setattr(state, operation, unavailable)
    cycle(2, 2, lambda facts: pytest.fail("dispatched during state outage"))


@pytest.mark.parametrize(
    "bad",
    [
        "{{stat:unknown}}",
        "See HOME-999",
        "https://example.com",
        "<b>Ready</b>",
        "x" * 401,
        "Shipped 2 changes",
        "\ud800",
    ],
)
def test_generated_prose_survives_invalid_update(bad, narrative_cycle):
    cycle, _, answer = narrative_cycle
    cycle(0, 1, lambda facts: answer)
    cycle(0.5, 2, lambda facts: pytest.fail("called too soon"))
    cycle(1, 1, lambda facts: pytest.fail("called with unchanged input"))
    cycle(2, 2, lambda facts: dict(answer, chapters={"home": [bad]}))
    cycle(3, None, lambda facts: dict(answer, headline="Invalid 3"))
    cycle(3.5, None, lambda facts: pytest.fail("retried before cooldown"))
    cycle(4, None, lambda facts: pytest.fail("retried unchanged rejected input"))
    cycle(5, 3, lambda facts: dict(answer, headline="SECRET"))
    answer["headline"] = "Delivery resumed"
    cycle(6, 4, lambda facts: answer)
    cycle(7, 4, lambda facts: pytest.fail("retried published facts"))


@pytest.mark.parametrize("source", ["message", "status", "history", "artifacts"])
def test_completed_answer_envelope(source, monkeypatch):
    from io import BytesIO

    message = {
        "role": "ROLE_AGENT",
        "parts": [{"text": '{"headline":'}, {"text": '"Ready"}'}],
    }
    task = {
        "status": {"state": "TASK_STATE_COMPLETED"},
        "artifacts": [{"parts": [{"text": "invalid"}]}],
    }
    result = {"task": task}
    if source == "message":
        result = {"message": message}
    elif source == "status":
        task["status"]["message"] = message
    elif source == "history":
        task["history"] = [
            message,
            {"role": "ROLE_USER", "parts": [{"text": "invalid"}]},
        ]
    else:
        task["artifacts"] = [message]
    monkeypatch.setattr(Path, "read_text", lambda self: "fixture")
    monkeypatch.setattr(
        runtime.narrative,
        "urlopen",
        lambda req, timeout: BytesIO(json.dumps({"result": result}).encode()),
    )
    assert runtime.narrative.invoke("https://example.test", {}, "attempt") == {
        "headline": "Ready"
    }


@pytest.mark.parametrize("enabled", [True, False])
@pytest.mark.parametrize("merged_at", [FINISHED, None])
def test_issue_index(monkeypatch, enabled, merged_at):
    monkeypatch.setenv("PUBLISH_ISSUE_INDEX", str(enabled).lower())
    Store(monkeypatch, [], merged_at=merged_at)
    docs = runtime.documents(
        None, "HOME", PROJECT, board((3, 1, [7]), (4, 1, []), (5, 1, [])), no_secrets
    )
    validate(docs)
    story, _, issues, _ = docs
    assert set(issues) == {"HOME-4", "HOME-5"}
    if enabled:
        expected = []
        for issue in issues.values():
            events = {e["kind"]: e["at"] for e in issue["timeline"]}
            entry = dict(
                issueKey=issue["key"],
                goalId=issue["goalId"],
                title=issue["title"],
                state=issue["state"],
                openedAt=events["opened"],
                updatedAt=issue["timeline"][-1]["at"],
            )
            if merged_at:
                entry["mergedAt"] = events["merged"]
            expected.append(entry)
        assert story["issues"] == expected
    else:
        assert "issues" not in story


USAGE_STATS = {"usageMeasuredRuns", "usageUnmeasuredRuns", "usageUnmeasuredIssues"}
USAGE_CHARTS = {"tokensPerShippedIssue", "weeklyCacheHitRate", "tokensByModel"}


def usage_store(monkeypatch, runs):
    store = Store(monkeypatch, [], merged_at=FINISHED)

    def run_usage(cursor, project, issue_id):
        assert project == "HOME"
        store.queried.append(("usage", issue_id))
        return [
            dict(
                run_id=8675309,
                origin="connector",
                model="gpt-6.2-astra",
                arm="secret-arm",
                input_tokens=counts and counts[0],
                cached_input_tokens=counts and counts[1],
                output_tokens=counts and counts[2],
                created_at=FINISHED,
                closed_at=FINISHED,
            )
            for counts in runs[issue_id]
        ]

    monkeypatch.setattr(runtime, "run_usage", run_usage)
    return store


def test_usage_stats_join_the_story(monkeypatch):
    usage_store(monkeypatch, {4: [(1000, 750, 50)], 5: [(200, 150, 5), None]})
    docs = runtime.documents(
        None,
        "HOME",
        PROJECT,
        board((4, 1, []), (5, 1, [])),
        no_secrets,
        usage_stats=True,
    )
    validate(docs)
    story = docs[0]
    assert story["charts"]["tokensPerShippedIssue"] == [
        {"label": "HOME-4", "value": 1050}
    ]
    assert story["charts"]["weeklyCacheHitRate"] == [
        {"label": "Week of 2026-11-02", "value": 75}
    ]
    assert story["charts"]["tokensByModel"] == [
        {"label": "gpt-6.2-astra", "value": 1255}
    ]
    assert {key: story["stats"][key]["value"] for key in USAGE_STATS} == {
        "usageMeasuredRuns": 2,
        "usageUnmeasuredRuns": 1,
        "usageUnmeasuredIssues": 1,
    }
    for private in ("8675309", "secret-arm", "run_id"):
        assert private not in json.dumps(docs)


def test_usage_stats_off_reads_and_publishes_no_usage(monkeypatch):
    store = usage_store(monkeypatch, {4: [(1000, 750, 50)]})
    items = board((4, 1, []))
    on = runtime.documents(None, "HOME", PROJECT, items, no_secrets, usage_stats=True)
    store.queried.clear()
    off = runtime.documents(None, "HOME", PROJECT, items, no_secrets)
    assert ("usage", 4) not in store.queried
    # The flag adds these fields and changes nothing else.
    story = on[0]
    for key in USAGE_STATS:
        del story["stats"][key]
    for key in USAGE_CHARTS:
        del story["charts"][key]
    assert on == off


@pytest.mark.parametrize("label", [7, 8, 9])
def test_private_issue_usage_is_never_read_or_counted(monkeypatch, label):
    store = usage_store(monkeypatch, {4: [(1000, 750, 50)]})
    items = board((3, 1, [label]), (4, 1, []))
    story = runtime.documents(
        None, "HOME", PROJECT, items, no_secrets, usage_stats=True
    )[0]
    assert [query for query in store.queried if query[0] == "usage"] == [("usage", 4)]
    assert story["stats"]["usageMeasuredRuns"]["value"] == 1
    assert story["charts"]["tokensByModel"][0]["value"] == 1050


@pytest.mark.parametrize("detail, usage", [(None, "true"), ("true", None), ("1", "1")])
def test_only_true_turns_a_flag_on(monkeypatch, full_cycle, detail, usage):
    for name, value in [
        ("PUBLISH_REVIEW_DETAIL", detail),
        ("PUBLISH_USAGE_STATS", usage),
    ]:
        monkeypatch.delenv(name)
        if value:
            monkeypatch.setenv(name, value)
    statements, flags = [], []
    cursor = types.SimpleNamespace(execute=statements.append)
    db = types.SimpleNamespace(cursor=lambda: nullcontext(cursor))
    sys.modules["psycopg"].connect = lambda url, row_factory: nullcontext(db)
    Store(monkeypatch, [])
    documents = runtime.documents

    def seen(cursor, *args, **chosen):
        cursor.execute("read")
        flags.append(chosen)
        return documents(cursor, *args)

    monkeypatch.setattr(runtime, "documents", seen)
    full_cycle(FINISHED, board((4, 1, [])))
    # Every read sees one state of the database.
    assert statements == [
        "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY",
        "read",
    ]
    assert flags == [dict(review_detail=detail == "true", usage_stats=usage == "true")]


def test_pr_without_open_time_keeps_title_and_skips_timeline_event(monkeypatch):
    Store(
        monkeypatch,
        [],
        prs=[(4, dict(pr_number=10, title="Fix timing", opened_at=None))],
    )
    docs = runtime.documents(
        None, "HOME", PROJECT, board((4, 1, [])), no_secrets, review_detail=True
    )
    issue = docs[2]["HOME-4"]
    assert issue["pullRequests"] == [dict(number=10, title="Fix timing")]
    assert [(event["kind"], event["at"]) for event in issue["timeline"]] == [
        ("opened", "2026-11-02T00:00:00.000Z")
    ]
    validate(docs)


def test_v2_direct_narrative_payload(monkeypatch):
    from io import BytesIO

    payload = {
        "headline": "Factory v2 ready",
        "narrative": ["Direct ATE narrative."],
        "chapters": {"home": ["Shipped cleanly."]},
    }
    monkeypatch.setattr(Path, "read_text", lambda self: "fixture")
    monkeypatch.setattr(
        runtime.narrative,
        "urlopen",
        lambda req, timeout: BytesIO(json.dumps(payload).encode()),
    )
    assert runtime.narrative.invoke("https://example.test", {}, "attempt") == payload


def test_cycle_with_the_index_and_the_token_measures(monkeypatch, full_cycle):
    usage_store(monkeypatch, {4: [(1000, 750, 50)], 5: [(200, 150, 5), None]})
    monkeypatch.setenv("PUBLISH_ISSUE_INDEX", "true")
    monkeypatch.setenv("PUBLISH_USAGE_STATS", "true")
    # full_cycle checks each written object against the snapshot schema.
    story = full_cycle(FINISHED, board((3, 1, [7]), (4, 1, []), (5, 1, [])))
    published = written()["manifest.json"]["issues"]
    assert sorted(published) == ["HOME-4", "HOME-5"]
    assert sorted(entry["issueKey"] for entry in story["issues"]) == sorted(published)
    assert {name: len(story["charts"][name]) for name in USAGE_CHARTS} == {
        "tokensPerShippedIssue": 1,
        "weeklyCacheHitRate": 1,
        "tokensByModel": 1,
    }


VIEWS = {
    "storyboard_delivery": (
        "itsaplan_project issue_id issue_key state review_rounds pr_number "
        "merged_at reverted_at"
    ),
    "storyboard_prose_messages": (
        "itsaplan_project issue_id session_id task_id finished_at journal_attempt "
        "first_event text"
    ),
    "storyboard_pull_requests": "itsaplan_project issue_id pr_number title opened_at",
    "storyboard_reviews": (
        "itsaplan_project issue_id pr_number head_sha conclusion title summary "
        "completed_at review_round"
    ),
    "storyboard_run_usage": (
        "itsaplan_project issue_id run_id origin model arm input_tokens "
        "cached_input_tokens output_tokens created_at closed_at"
    ),
}


class ViewCursor(sqlite3.Cursor):
    """Run the publisher SQL in SQLite, which resolves the names and columns."""

    def execute(self, sql, params=()):
        if sql.startswith("SET TRANSACTION"):
            return self
        return super().execute(sql.replace("%s", "?"), params)

    def fetchone(self):
        row = super().fetchone()
        return row and self.typed(row)

    def fetchall(self):
        return [self.typed(row) for row in super().fetchall()]

    @staticmethod
    def typed(row):
        return {
            key: datetime.fromisoformat(value) if value and key[-3:] == "_at" else value
            for key, value in dict(row).items()
        }


@pytest.fixture
def views(monkeypatch, full_cycle):
    """Run the full cycle against the five views with rows of HOME-4."""
    monkeypatch.setenv("PUBLISH_USAGE_STATS", "true")
    with closing(sqlite3.connect(":memory:")) as db:
        db.row_factory = sqlite3.Row
        db.execute("ATTACH ':memory:' AS public")
        for view, columns in VIEWS.items():
            db.execute(f"CREATE TABLE public.{view} ({', '.join(columns.split())})")
        db.executescript("""
            INSERT INTO public.storyboard_delivery VALUES
                ('HOME', 4, 'HOME-4', 'done', 1, 42, '2026-11-03T00:00:00+00:00', NULL),
                ('OTHER', 5, 'OTHER-5', 'done', 0, 43, '2026-11-03T00:00:00+00:00', NULL);
            INSERT INTO public.storyboard_prose_messages VALUES
                ('HOME', 4, 's4', 't4', '2026-11-02T12:00:00+00:00', 1, 1, 'Coded it'),
                ('OTHER', 4, 's5', 't5', '2026-11-02T12:01:00+00:00', 1, 1, 'Other text');
            INSERT INTO public.storyboard_pull_requests VALUES
                ('HOME', 4, 42, 'Ship it', '2026-11-02T11:00:00+00:00'),
                ('OTHER', 4, 43, 'Other text', '2026-11-02T11:00:00+00:00');
            INSERT INTO public.storyboard_reviews VALUES
                ('HOME', 4, 42, 'a', 'success', 'Approved', 'Clean.', '2026-11-02T14:00:00+00:00', 1),
                ('OTHER', 4, 43, 'b', 'failure', 'Other text', '', '2026-11-02T14:00:00+00:00', 1);
            INSERT INTO public.storyboard_run_usage VALUES
                ('HOME', 4, 1, 'itsaplan', 'gpt-6.2-astra', 'control', 1000, 750, 50,
                 '2026-11-02T10:00:00+00:00', '2026-11-02T12:00:00+00:00'),
                ('HOME', 4, 2, 'connector', NULL, NULL, NULL, NULL, NULL,
                 '2026-11-02T13:00:00+00:00', '2026-11-02T14:00:00+00:00'),
                ('OTHER', 4, 3, 'itsaplan', 'other-model', 'control', 7000, 0, 7,
                 '2026-11-02T10:00:00+00:00', '2026-11-02T12:00:00+00:00');
        """)
        connection = types.SimpleNamespace(
            cursor=lambda: nullcontext(db.cursor(ViewCursor))
        )
        sys.modules["psycopg"].connect = lambda url, row_factory: nullcontext(
            connection
        )
        yield db


def written():
    """Each object that the cycle wrote, by its key."""
    return {
        call.kwargs["Key"]: json.loads(call.kwargs["Body"])
        for call in sys.modules["boto3"].client().put_object.call_args_list
    }


DAY_AFTER = datetime(2026, 11, 3, 12, tzinfo=timezone.utc)


def test_cycle_reads_the_story_from_the_connector_views(views, full_cycle):
    story = full_cycle(DAY_AFTER, board((4, 1, []), (5, 1, [])))
    objects = written()
    manifest = objects["manifest.json"]
    assert list(manifest["issues"]) == ["HOME-4"]
    issue = objects[manifest["issues"]["HOME-4"]]
    assert issue["state"] == "Shipped"
    assert issue["pullRequests"] == [dict(number=42, title="Ship it")]
    assert [event["kind"] for event in issue["timeline"]] == [
        "opened",
        "pullRequest",
        "session",
        "review",
        "merged",
    ]
    (session,) = manifest["sessions"].values()
    assert [turn["text"] for turn in objects[session]["turns"]] == ["Coded it"]
    assert story["stats"]["sevenDayMerges"]["value"] == 1
    assert "changeFailureRate" in story["stats"]
    assert story["charts"]["tokensByModel"] == [
        {"label": "gpt-6.2-astra", "value": 1050}
    ]
    assert story["stats"]["usageUnmeasuredRuns"]["value"] == 1
    assert "Other text" not in json.dumps(objects)


@pytest.mark.parametrize("view", VIEWS)
def test_cycle_fails_without_a_view(views, full_cycle, view):
    # The storyboard chart can roll out before the connector migration.
    views.execute(f"DROP TABLE public.{view}")
    with pytest.raises(sqlite3.OperationalError, match=view):
        full_cycle(DAY_AFTER, board((4, 1, [])))
    assert written() == {}


@pytest.mark.parametrize(
    "view, column",
    [(view, column) for view in VIEWS for column in VIEWS[view].split()],
)
def test_cycle_fails_without_a_column(views, full_cycle, view, column):
    views.execute(f"ALTER TABLE public.{view} DROP COLUMN {column}")
    with pytest.raises(sqlite3.OperationalError, match=column):
        # No issue is public, so no other read can find the fault.
        full_cycle(DAY_AFTER, board((4, 1, [7])))
    assert written() == {}


def test_cycle_without_token_metrics_needs_no_usage_view(
    monkeypatch, views, full_cycle
):
    monkeypatch.setenv("PUBLISH_USAGE_STATS", "false")
    views.execute("DROP TABLE public.storyboard_run_usage")
    story = full_cycle(DAY_AFTER, board((4, 1, [])))
    assert USAGE_STATS.isdisjoint(story["stats"])
    assert USAGE_CHARTS.isdisjoint(story["charts"])


NO_ROW = "storyboard_delivery has no row of project HOME"


@pytest.mark.parametrize(
    "rows, items",
    [
        ("1", board((4, 1, []))),
        ("itsaplan_project = 'HOME'", board((4, 1, []), (5, 1, []))),
    ],
    ids=["empty view", "other project"],
)
def test_cycle_fails_when_the_view_has_no_row_of_the_project(
    views, full_cycle, rows, items
):
    views.execute(f"DELETE FROM public.storyboard_delivery WHERE {rows}")
    with pytest.raises(RuntimeError, match=NO_ROW):
        full_cycle(DAY_AFTER, items)
    assert written() == {}


@pytest.mark.parametrize(
    "items",
    [
        board((6, 1, []), (7, 1, [])),
        board((4, 1, [7]), (6, 1, [])),
        [
            dict(item, archivedAt="2026-11-03T00:00:00Z" if item["id"] == 4 else None)
            for item in board((4, 1, []), (6, 1, []))
        ],
    ],
    ids=["no issue of the board", "labelled issue", "archived issue"],
)
def test_the_withdrawal_of_each_issue_with_a_row_takes_effect(views, full_cycle, items):
    full_cycle(DAY_AFTER, items)
    objects = written()
    assert objects["manifest.json"]["issues"] == {}
    assert objects["manifest.json"]["sessions"] == {}
    assert "HOME-4" not in json.dumps(objects)


def test_one_withdrawn_issue_leaves_the_story(views, full_cycle):
    views.execute(
        "INSERT INTO public.storyboard_delivery VALUES "
        "('HOME', 6, 'HOME-6', 'review', 0, 60, NULL, NULL)"
    )
    full_cycle(DAY_AFTER, board((4, 1, [7]), (6, 1, [])))
    objects = written()
    assert list(objects["manifest.json"]["issues"]) == ["HOME-6"]
    assert objects["manifest.json"]["sessions"] == {}
    assert "HOME-4" not in json.dumps(objects)


@pytest.mark.parametrize("state", ["done", "stopped"])
def test_the_row_of_a_closed_issue_is_enough(views, full_cycle, state):
    views.execute(f"UPDATE public.storyboard_delivery SET state = '{state}'")
    full_cycle(DAY_AFTER, board((4, 1, [])))
    assert list(written()["manifest.json"]["issues"]) == ["HOME-4"]


def test_cycle_fails_when_the_row_has_another_issue_key(views, full_cycle):
    items = board((4, 1, []))
    items[0]["identifier"] = "HOME-9"
    with pytest.raises(ValueError, match="issue key mismatch"):
        full_cycle(DAY_AFTER, items)
    assert written() == {}
