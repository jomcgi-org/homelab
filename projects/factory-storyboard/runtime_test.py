from datetime import datetime, timedelta, timezone

import gc
import hashlib
import json
import logging
import re
import sqlite3
from contextlib import closing, nullcontext
from functools import partial
from http.server import BaseHTTPRequestHandler, HTTPServer
from io import BytesIO
from pathlib import Path
import sys
import threading
import types
from unittest.mock import MagicMock
from urllib.error import HTTPError
import weakref

import pytest
from jsonschema import Draft7Validator

import public_schema
import runtime

FETCH = runtime.github_source.fetch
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


def set_cycle(monkeypatch, at, items):
    """Give the next cycle its time and its board."""

    class Clock(datetime):
        @classmethod
        def now(cls, tz=None):
            return at.astimezone(tz)

    monkeypatch.setattr(runtime, "datetime", Clock)
    monkeypatch.setattr(runtime, "read_board", lambda key: (PROJECT, items))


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
        set_cycle(monkeypatch, at, items)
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


def test_cycle_stops_before_its_reads_on_a_rule_that_the_check_cannot_read(
    monkeypatch, full_cycle, tmp_path
):
    schema = json.loads(public_schema._FILE.read_text())
    schema["definitions"]["text"]["maxLength"] = 10
    (tmp_path / "schema.json").write_text(json.dumps(schema))
    monkeypatch.setattr(public_schema, "_FILE", tmp_path / "schema.json")
    store = Store(monkeypatch, [])
    refresh = MagicMock()
    monkeypatch.setattr(runtime.github_source, "refresh", refresh)
    monkeypatch.setenv("GITHUB_SOURCE", "true")
    public_schema.definitions.cache_clear()
    try:
        with pytest.raises(ValueError, match="cannot read the public schema.*maxLen"):
            full_cycle(FINISHED, board((4, 1, [])))
    finally:
        public_schema.definitions.cache_clear()
    refresh.assert_not_called()
    assert store.queried == [] and written() == {}


def test_cycle_fails_when_a_document_has_an_unknown_field(
    monkeypatch, full_cycle, caplog
):
    Store(monkeypatch, [])
    documents = runtime.documents

    def changed(*args, **kwargs):
        docs = documents(*args, **kwargs)
        docs[0]["newField"] = "words that stay private"
        return docs

    monkeypatch.setattr(runtime, "documents", changed)
    with pytest.raises(ValueError, match="do not fit the public schema") as error:
        full_cycle(FINISHED, board((4, 1, [])))
    assert written() == {}
    assert "private" not in str(error.value) + caplog.text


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
def narrative_cycle(monkeypatch):
    from io import BytesIO

    # The story below has only the fields that the narrative reads.
    monkeypatch.setattr(public_schema, "refuse_misfits", lambda bodies: None)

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
    assert flags == [
        dict(
            review_detail=detail == "true",
            usage_stats=usage == "true",
            facts=None,
            t3_usage=None,
        )
    ]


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


def source(number, *closes, names=(), opened=1, merged=None, **changes):
    """One fact of the GitHub state. opened and merged are hours after NEW."""
    return {
        "number": number,
        "title": f"Pull request {number}",
        "draft": False,
        "openedAt": hour(opened),
        "mergedAt": merged and hour(merged),
        "updatedAt": hour(merged or opened),
        "author": "github-writer",
        "closes": [f"HOME-{n}" for n in closes],
        "names": [f"HOME-{n}" for n in (*closes, *names)],
        **changes,
    }


NEW = datetime(2026, 11, 20, tzinfo=timezone.utc)


def hour(count):
    return (NEW + timedelta(hours=count)).strftime("%Y-%m-%dT%H:%M:%SZ")


def told(items, facts, detail=True, columns=(), scan=no_secrets):
    project = dict(PROJECT, columns=list(columns))
    docs = runtime.documents(
        None, "HOME", project, items, scan, review_detail=detail, facts=facts
    )
    validate(docs)
    return docs


def events(issue):
    return [(e["kind"], e.get("prNumber"), e["at"]) for e in issue["timeline"]]


class Rows(Store):
    """The connector has a row of some issues only. rows gives their changes."""

    def __init__(self, monkeypatch, rows, **kwargs):
        super().__init__(monkeypatch, [], **kwargs)
        self.rows = rows

    def delivery(self, cursor, project, issue_id):
        if issue_id not in self.rows:
            return None
        row = super().delivery(cursor, project, issue_id)
        return dict(row, reverted_at=None, **self.rows[issue_id])


MERGED = dict(state="done", merged_at=FINISHED)


def test_an_issue_that_the_connector_merged_does_not_change(monkeypatch):
    Rows(monkeypatch, {4: MERGED})
    items = board((4, 1, []))
    off = told(items, None)
    assert told(items, [source(20, 4, merged=2)]) == off


@pytest.mark.parametrize(
    "state, facts, result, added",
    [
        # A merge ships the issue, whatever the connector has.
        (
            "review",
            [source(20, 4, merged=2)],
            "Shipped",
            [("pullRequest", 20, 1), ("merged", 20, 2)],
        ),
        (
            "stopped",
            [source(20, 4, merged=2), source(21, 4, opened=3)],
            "Shipped",
            [("pullRequest", 20, 1), ("merged", 20, 2), ("pullRequest", 21, 3)],
        ),
        ("active", [source(20, 4)], "In review", [("pullRequest", 20, 1)]),
        ("merging", [source(20, 4, draft=True)], "Working", [("pullRequest", 20, 1)]),
        (
            "active",
            [source(20, 4, draft=True), source(21, 4, opened=2)],
            "In review",
            [("pullRequest", 20, 1), ("pullRequest", 21, 2)],
        ),
        # An open pull request does not open a closed issue.
        ("stopped", [source(20, 4)], "Stopped", []),
        ("done", [source(20, 4)], "Shipped", []),
        ("review", [], "Stopped", []),
        # The connector has the opening of pull request 10 already.
        ("review", [source(10, 4, merged=2)], "Shipped", [("merged", 10, 2)]),
    ],
)
def test_an_issue_that_the_connector_did_not_merge(
    monkeypatch, state, facts, result, added
):
    old = (4, dict(pr_number=10, title="First", opened_at=OPENED))
    Rows(monkeypatch, {4: dict(state=state)}, prs=[old])
    items = board((4, 1, []))
    before = told(items, None)[2]["HOME-4"]
    story, _, issues, _ = told(items, facts)
    issue = issues["HOME-4"]
    assert issue["state"] == result
    assert events(issue) == events(before) + [
        (kind, number, hour(at).replace("Z", ".000Z")) for kind, number, at in added
    ]
    # The form of the connector stays.
    assert issue["title"] == before["title"] == "[redacted] shipped"
    assert issue["description"] == before["description"] != ""
    assert issue["pullRequests"] == [dict(number=10, title="First")] + [
        dict(number=f["number"], title=f["title"])
        for f in facts
        if f["number"] != 10 and any(f["number"] == number for _, number, _ in added)
    ]
    assert [s["issueKey"] for s in story["recentlyShipped"]] == (
        ["HOME-4"] if any(f["mergedAt"] for f in facts) else []
    )


def test_the_tracker_closes_an_issue_before_an_open_pull_request(monkeypatch):
    Rows(monkeypatch, {4: dict(state="review")})
    items = board((4, 1, []))
    items[0]["columnId"] = 5
    columns = [dict(id=5, stateType="canceled")]
    issue = told(items, [source(20, 4)], columns=columns)[2]["HOME-4"]
    assert issue["state"] == "Stopped"
    issue = told(items, [source(20, 4, merged=2)], columns=columns)[2]["HOME-4"]
    assert issue["state"] == "Shipped"


@pytest.mark.parametrize(
    "facts, state, title, times",
    [
        (
            [source(20, 5, merged=2)],
            "Shipped",
            "Pull request 20",
            [("pullRequest", 20, 1), ("merged", 20, 2)],
        ),
        (
            [
                source(20, 5, opened=4),
                source(21, 5, opened=2, merged=6),
                source(22, 5, opened=3, merged=5),
            ],
            "Shipped",
            "Pull request 22",
            [
                ("pullRequest", 21, 2),
                ("pullRequest", 22, 3),
                ("pullRequest", 20, 4),
                ("merged", 22, 5),
                ("merged", 21, 6),
            ],
        ),
        (
            [source(20, 5, opened=1), source(21, 5, opened=2, draft=True)],
            "In review",
            "Pull request 21",
            [("pullRequest", 20, 1), ("pullRequest", 21, 2)],
        ),
        (
            [source(20, 5, draft=True)],
            "Working",
            "Pull request 20",
            [("pullRequest", 20, 1)],
        ),
    ],
)
def test_an_issue_that_only_github_has(monkeypatch, facts, state, title, times):
    monkeypatch.setenv("PUBLISH_ISSUE_INDEX", "true")
    Rows(monkeypatch, {4: MERGED})
    items = board((4, 1, []), (5, 1, []), (6, 1, []))
    items[1].update(title="Tracker words", description="Tracker words", columnId=9)
    story, goals, issues, sessions = docs = told(items, facts)
    # HOME-6 has no source at all.
    assert list(issues) == goals["home"]["issueKeys"] == ["HOME-4", "HOME-5"]
    at = [(kind, n, hour(h).replace("Z", ".000Z")) for kind, n, h in times]
    pulls = [dict(number=f["number"], title=f["title"]) for f in facts]
    assert issues["HOME-5"] == dict(
        version=1,
        kind="issue",
        key="HOME-5",
        goalId="home",
        title=title,
        state=state,
        description="",
        pullRequests=pulls,
        timeline=[
            dict(
                kind=kind,
                prNumber=number,
                at=when,
                text="Pull request opened"
                if kind == "pullRequest"
                else "Pull request merged",
            )
            for kind, number, when in at
        ],
    )
    assert sessions == {}
    entry = dict(
        issueKey="HOME-5", goalId="home", title=title, state=state, updatedAt=at[-1][2]
    )
    if state == "Shipped":
        entry["mergedAt"] = next(when for kind, _, when in at if kind == "merged")
    assert story["issues"][1] == entry
    assert ("HOME-5" in [s["issueKey"] for s in story["workInProgress"]]) == (
        state != "Shipped"
    )
    text = json.dumps(docs)
    for private in ("Tracker words", "github-writer", "2026-11-02T00", '"names"'):
        assert private not in json.dumps(issues["HOME-5"])
    for private in ("Tracker words", "github-writer", '"names"', '"closes"'):
        assert private not in text
    assert "pullRequests" not in told(items, facts, detail=False)[2]["HOME-5"]


def test_the_scan_withholds_the_title_of_a_pull_request(monkeypatch):
    Rows(monkeypatch, {4: MERGED})
    items = board((4, 1, []), (5, 1, []), (6, 1, []))
    facts = [
        source(20, 5, merged=2, title="A SECRET"),
        source(21, 6, title="Asked by a@test.dev and private-user"),
    ]
    docs = told(items, facts, scan=secret_scan)
    assert docs[2]["HOME-5"]["title"] == "HOME-5"
    assert docs[2]["HOME-5"]["pullRequests"] == []
    assert docs[2]["HOME-6"]["title"] == "Asked by [redacted] and [redacted]"
    assert "SECRET" not in json.dumps(docs)


# invariant: HOME-2722-2
@pytest.mark.parametrize(
    "third",
    [
        dict(labelIds=[7]),
        dict(labelIds=[8]),
        dict(archivedAt="2026-11-03T00:00:00Z"),
        dict(projectId=2),
        None,
    ],
    ids=["private", "security", "archived", "other project", "not on the board"],
)
def test_a_pull_request_that_names_a_withheld_issue_gives_nothing(monkeypatch, third):
    Rows(monkeypatch, {4: MERGED, 6: dict(state="review")})
    items = board((4, 1, []), (5, 1, []), (6, 1, []), (7, 1, []))
    facts = [
        source(20, 5, names=[7], merged=2),
        source(21, 6, 7, merged=2),
        source(22, 5, opened=3),
    ]
    # The next cycle reads the change of HOME-7 from the board.
    assert told(items, facts)[2]["HOME-5"]["state"] == "Shipped"
    if third:
        items[3].update(third)
    else:
        items.pop()
    docs = told(items, facts)
    assert list(docs[2]) == ["HOME-4", "HOME-5", "HOME-6"]
    assert docs[2]["HOME-5"]["title"] == "Pull request 22"
    assert docs[2]["HOME-5"]["state"] == "In review"
    assert docs[2]["HOME-6"]["state"] == "Stopped"
    for private in ("Pull request 20", "Pull request 21", "HOME-7"):
        assert private not in json.dumps(docs)


CONNECTOR_STATS = {
    "changeFailureRate",
    "restoreHours",
    "mergeHours",
    "reviewRounds",
    "firstPass",
} | USAGE_STATS
CONNECTOR_CHARTS = {
    "issueToMergeHours",
    "reviewRounds",
    "firstPassReviewRate",
} | USAGE_CHARTS


# invariant: HOME-2722-6
@pytest.mark.parametrize("recent", [True, False])
def test_github_changes_only_the_counts(monkeypatch, recent):
    at = datetime.now(timezone.utc)
    merged = at - timedelta(days=3 if recent else 30)
    done = dict(state="done", merged_at=merged)
    rows = {
        1: dict(done, reverted_at=merged + timedelta(hours=5)),
        2: dict(done, review_rounds=2),
        3: dict(state="review", review_rounds=1),
        4: dict(state="active"),
    }
    usage_store(monkeypatch, {n: [(1000, 750, 50), None] for n in rows})
    usage = runtime.run_usage
    Rows(monkeypatch, {})
    monkeypatch.setattr(
        runtime,
        "delivery",
        lambda cursor, project, n: (
            rows.get(n)
            and dict(
                dict(
                    issue_key=f"HOME-{n}",
                    pr_number=n,
                    merged_at=None,
                    reverted_at=None,
                    review_rounds=0,
                ),
                **rows[n],
            )
        ),
    )
    monkeypatch.setattr(runtime, "run_usage", usage)
    items = board(*((n, 1, []) for n in range(1, 8)))

    def when(hours):
        return (at - timedelta(hours=hours)).strftime("%Y-%m-%dT%H:%M:%SZ")

    facts = [
        source(20, 1, openedAt=when(9), mergedAt=when(8)),
        source(21, 3, openedAt=when(9), mergedAt=when(7)),
        source(22, 5, openedAt=when(80), mergedAt=when(6)),
        source(23, 6, openedAt=when(5)),
    ]

    def run(facts):
        docs = runtime.documents(
            None, "HOME", PROJECT, items, no_secrets, usage_stats=True, facts=facts
        )
        validate(docs)
        return docs

    (off, off_goals, _, _), (on, on_goals, _, _) = run(None), run(facts)
    assert {k: on["stats"].get(k) for k in CONNECTOR_STATS} == {
        k: off["stats"].get(k) for k in CONNECTOR_STATS
    }
    assert ("changeFailureRate" in on["stats"]) is recent
    assert {k: on["charts"][k] for k in CONNECTOR_CHARTS} == {
        k: off["charts"][k] for k in CONNECTOR_CHARTS
    }
    # No other series exists, so each one has its rule.
    assert set(on["charts"]) == CONNECTOR_CHARTS | {"shippedPerWeek"}
    assert set(on["stats"]) <= CONNECTOR_STATS | {"shipped", "active", "sevenDayMerges"}

    def counts(story, goals):
        return (
            story["stats"]["shipped"]["value"],
            story["stats"]["active"]["value"],
            story["stats"].get("sevenDayMerges", {}).get("value", 0),
            sum(p["value"] for p in story["charts"]["shippedPerWeek"]),
            story["goals"][0]["shipped"],
            story["goals"][0]["total"],
            len(story["recentlyShipped"]),
            len(story["workInProgress"]),
            goals["home"]["burnUp"][-1]["shipped"],
            goals["home"]["burnUp"][-1]["total"],
        )

    seven = 2 if recent else 0
    assert counts(off, off_goals) == (2, 2, seven, 2, 2, 4, 2, 2, 2, 4)
    # HOME-3 and HOME-5 shipped, HOME-4 stopped, and HOME-6 is in review.
    assert counts(on, on_goals) == (4, 1, seven + 2, 4, 4, 6, 4, 1, 4, 6)
    # HOME-5 counts from the day of its pull request.
    days = {p["date"]: p["total"] for p in on_goals["home"]["burnUp"]}
    assert days[when(80)[:10]] == 5


class PrivateBucket:
    exceptions = types.SimpleNamespace(NoSuchKey=KeyError)

    def __init__(self):
        self.data = {}

    def get_object(self, Bucket, Key):
        return {"Body": BytesIO(self.data[Bucket, Key])}

    def put_object(self, Bucket, Key, Body, ContentType):
        self.data[Bucket, Key] = Body


@pytest.fixture
def github(monkeypatch, full_cycle):
    """Turn the source on with an own private store and a simulated answer."""
    for name, value in {
        "GITHUB_SOURCE": "true",
        "GITHUB_REPOSITORY": "example/repo",
        "GITHUB_AUTHORS": "github-writer",
        "GITHUB_SINCE": "2026-11-01",
        "STATE_BUCKET": "private",
        "STATE_AWS_ENDPOINT_URL": "private-store",
        "STATE_AWS_REGION": "region",
        "STATE_AWS_ACCESS_KEY_ID": "id",
        "STATE_AWS_SECRET_ACCESS_KEY": "key",
    }.items():
        monkeypatch.setenv(name, value)
    private = PrivateBucket()
    boto3 = sys.modules["boto3"]
    public = boto3.client
    boto3.client = lambda *args, **options: (
        private
        if options.get("endpoint_url") == "private-store"
        else public(*args, **options)
    )
    pages = []

    def fetch(chosen, page, now, deadline):
        assert chosen.project == "HOME"
        pages.append(page)
        if not api.answers:
            raise runtime.github_source.Unavailable("no answer")
        return api.answers.pop(0)

    api = types.SimpleNamespace(answers=[], pages=pages, private=private)
    monkeypatch.setattr(runtime.github_source, "fetch", fetch)
    return api


def answer(*facts):
    return [
        (f["number"], f["updatedAt"], {k: v for k, v in f.items() if k != "number"})
        for f in facts
    ]


# invariant: HOME-2722-4
# invariant: HOME-2722-5
def test_the_state_stays_private_and_waits_for_the_first_fill(
    monkeypatch, full_cycle, github
):
    Rows(monkeypatch, {4: MERGED})
    items = board((4, 1, []), (5, 1, []))
    at = NEW + timedelta(hours=10)
    monkeypatch.setenv("GITHUB_SOURCE", "false")
    base = full_cycle(at, items)
    off = written()
    assert github.pages == [] and github.private.data == {}
    monkeypatch.setenv("GITHUB_SOURCE", "true")
    public = sys.modules["boto3"].client()
    # The first read stops after one page, so the story is the one of before.
    github.answers = [answer(source(20, 5, merged=2))]
    public.put_object.reset_mock()
    assert full_cycle(at, items) == base and written() == off
    ((bucket, key),) = github.private.data
    assert (bucket, key) == ("private", "github-pulls.json")
    # The second read ends the fill.
    github.answers = [[]]
    public.put_object.reset_mock()
    at += timedelta(minutes=15)
    story = full_cycle(at, items)
    assert [s["issueKey"] for s in story["recentlyShipped"]] == ["HOME-5", "HOME-4"]
    assert github.pages == [1, 2, 2]
    # Then GitHub does not answer, and the facts stay.
    public.put_object.reset_mock()
    at += timedelta(minutes=15)
    assert full_cycle(at, items) == story
    assert github.pages == [1, 2, 2, 1]
    # A label withdraws the issue at once.
    public.put_object.reset_mock()
    items[1]["labelIds"] = [7]
    full_cycle(at + timedelta(minutes=5), items)
    assert list(written()["manifest.json"]["issues"]) == ["HOME-4"]
    assert "Pull request 20" not in json.dumps(written())
    for call in public.put_object.call_args_list:
        assert call.kwargs["Bucket"] == "bucket"
        assert "github" not in call.kwargs["Key"]
        assert b"github-writer" not in call.kwargs["Body"]
    # The mock keeps each call of every cycle, whatever its method.
    calls = repr(public.mock_calls)
    assert "Pull request 20" in calls
    for private in ("github-pulls", "github-writer", "nextRead"):
        assert private not in calls
    assert list(github.private.data) == [("private", "github-pulls.json")]


def pull(number, key, **changes):
    """One merged pull request in the form of the GitHub API."""
    return {
        "number": number,
        "state": "closed",
        "title": f"Pull request {number}",
        "body": f"Marker words.\n\nCloses HOME-{key}\n",
        "draft": False,
        "user": {"login": "github-writer"},
        "created_at": hour(1),
        "updated_at": hour(2),
        "merged_at": hour(2),
        "base": {"ref": "main", "repo": {"id": 5}},
        "head": {"ref": "topic", "repo": {"id": 5}},
        **changes,
    }


@pytest.fixture
def github_items(monkeypatch, github):
    """The pull requests that the simulated API sends to the real reader."""
    items = []

    def answer(request, timeout):
        page = items if request.full_url.endswith("&page=1") else []
        response = BytesIO(json.dumps(page).encode())
        response.status = 200
        return response

    opener = types.SimpleNamespace(open=answer)
    monkeypatch.setattr(runtime.github_source, "fetch", FETCH)
    monkeypatch.setattr(runtime.github_source, "build_opener", lambda *_: opener)
    return items


# invariant: HOME-2722-1
# invariant: HOME-2722-3
def test_the_story_takes_only_sources_and_no_text(
    monkeypatch, full_cycle, github, github_items
):
    Rows(monkeypatch, {4: MERGED})
    github_items += [
        pull(20, 5),
        pull(21, 6, head={"ref": "topic", "repo": {"id": 6}}),
        pull(22, 7, user={"login": "stranger"}),
        pull(23, 8, base={"ref": "release", "repo": {"id": 5}}),
    ]
    items = board(*((n, 1, []) for n in range(4, 9)))
    full_cycle(NEW + timedelta(hours=10), items)
    assert list(written()["manifest.json"]["issues"]) == ["HOME-4", "HOME-5"]
    (state,) = github.private.data.values()
    assert list(json.loads(state)["pulls"]) == ["20"]
    for place in (json.dumps(written()), state.decode()):
        assert "Pull request 20" in place
        for absent in ("Marker", "Pull request 21", "Pull request 22", "request 23"):
            assert absent not in place


def test_a_merge_before_the_start_gives_no_fact(monkeypatch, full_cycle, github_items):
    """The two old pull requests have a change after the start."""
    Rows(monkeypatch, {4: MERGED})
    old = {"created_at": "2026-10-01T10:00:00Z", "merged_at": "2026-10-02T10:00:00Z"}
    github_items.append(pull(20, 5))
    items = board((4, 1, []), (5, 1, []), (6, 1, []))
    at = NEW + timedelta(hours=10)
    before = full_cycle(at, items)
    assert [s["issueKey"] for s in before["recentlyShipped"]] == ["HOME-5", "HOME-4"]
    github_items += [
        pull(10, 5, updated_at=hour(3), **old),
        pull(11, 6, updated_at=hour(3), **old),
    ]
    sys.modules["boto3"].client().put_object.reset_mock()
    assert full_cycle(at + timedelta(minutes=15), items) == before
    assert list(written()["manifest.json"]["issues"]) == ["HOME-4", "HOME-5"]
    assert "Pull request 1" not in json.dumps(written())


def test_the_index_and_the_weeks_use_the_first_merge(monkeypatch):
    monkeypatch.setenv("PUBLISH_ISSUE_INDEX", "true")
    Rows(monkeypatch, {4: MERGED})
    first = datetime.now(timezone.utc) - timedelta(days=15)
    merges = [
        (first + timedelta(days=d)).strftime("%Y-%m-%dT%H:%M:%SZ") for d in (0, 8)
    ]
    facts = [
        source(20 + n, 5, openedAt=merges[0], mergedAt=merge, updatedAt=merge)
        for n, merge in enumerate(merges)
    ]
    items = board((4, 1, []), (5, 1, []))
    story, goals, issues, _ = told(items, facts)
    alone, alone_goals, _, _ = told(items, facts[:1])
    entry = story["issues"][1]
    assert entry["mergedAt"] == merges[0].replace("Z", ".000Z")
    assert entry["updatedAt"] == merges[1].replace("Z", ".000Z")
    assert story["charts"]["shippedPerWeek"] == alone["charts"]["shippedPerWeek"]
    assert goals["home"]["burnUp"] == alone_goals["home"]["burnUp"]
    assert [e["kind"] for e in issues["HOME-5"]["timeline"]].count("merged") == 2


def test_a_cycle_writes_one_line_of_the_reader(
    monkeypatch, full_cycle, github_items, caplog
):
    Rows(monkeypatch, {4: MERGED})
    github_items.append(pull(20, 5))
    items = board((4, 1, []), (5, 1, []))
    at = NEW + timedelta(hours=10)
    line = "GitHub pull requests: %d pages read, 1 in the state, complete true"
    # The second cycle sends no request, and the third has the source off.
    for minutes, value, lines in [
        (0, "true", [line % 2]),
        (5, "true", [line % 0]),
        (10, "false", []),
    ]:
        caplog.clear()
        sys.modules["boto3"].client().put_object.reset_mock()
        monkeypatch.setenv("GITHUB_SOURCE", value)
        full_cycle(at + timedelta(minutes=minutes), items)
        # The publisher writes lines of its own.
        reader = [r.getMessage() for r in caplog.records if r.name == "github_source"]
        assert reader == lines


# invariant: HOME-2722-2
@pytest.mark.parametrize(
    "changes",
    [
        {"title": "Pull request 20 for HOME-7"},
        {"body": "Closes HOME-5\nRefs HOME-7"},
        {"body": "Closes HOME-5\n```\nHOME-7\n```"},
        {"body": "Closes HOME-5\n\nAs in home-7."},
    ],
    ids=["title", "refs", "code", "lower case"],
)
def test_a_later_label_withdraws_the_facts_of_a_pull_request(
    monkeypatch, full_cycle, github_items, changes
):
    Rows(monkeypatch, {4: MERGED})
    github_items.append(pull(20, 5, **changes))
    items = board((4, 1, []), (5, 1, []), (7, 1, []))
    at = NEW + timedelta(hours=10)
    full_cycle(at, items)
    assert list(written()["manifest.json"]["issues"]) == ["HOME-4", "HOME-5"]
    sys.modules["boto3"].client().put_object.reset_mock()
    items[2]["labelIds"] = [7]
    full_cycle(at + timedelta(minutes=5), items)
    assert list(written()["manifest.json"]["issues"]) == ["HOME-4"]
    assert "Pull request 20" not in json.dumps(written())


# invariant: HOME-2722-5
@pytest.mark.parametrize(
    "name, value, reason",
    [
        ("GITHUB_REPOSITORY", None, "GITHUB_REPOSITORY is not set"),
        ("GITHUB_AUTHORS", None, "GITHUB_AUTHORS is not set"),
        ("GITHUB_SINCE", "", "GITHUB_SINCE is not set"),
        ("STATE_BUCKET", None, "STATE_BUCKET is not set"),
        ("STATE_BUCKET", "bucket", "STATE_BUCKET is the public bucket"),
        ("STATE_AWS_ENDPOINT_URL", "", "STATE_AWS_ENDPOINT_URL is not set"),
        ("STATE_AWS_SECRET_ACCESS_KEY", None, "STATE_AWS_SECRET_ACCESS_KEY is not set"),
    ],
)
def test_cycle_fails_without_a_setting_of_the_source(
    monkeypatch, full_cycle, github, name, value, reason
):
    Rows(monkeypatch, {4: MERGED})
    if value is None:
        monkeypatch.delenv(name)
    else:
        monkeypatch.setenv(name, value)
    with pytest.raises(RuntimeError, match=reason):
        full_cycle(FINISHED, board((4, 1, [])))
    assert written() == {} and github.private.data == {} and github.pages == []


@pytest.mark.parametrize(
    "change",
    [
        dict(labelIds=[7]),
        dict(labelIds=[8]),
        dict(archivedAt="2026-11-03T00:00:00Z"),
    ],
    ids=["private", "security", "archived"],
)
def test_an_issue_of_github_stays_when_each_recorded_issue_is_withdrawn(
    views, full_cycle, github, change
):
    items = board((4, 1, []), (6, 1, []))
    items[0].update(change)
    facts = [source(20, 6, merged=2), source(21, 4, merged=3)]
    github.answers = [answer(*facts), []]
    story = full_cycle(NEW + timedelta(hours=10), items)
    objects = written()
    assert list(objects["manifest.json"]["issues"]) == ["HOME-6"]
    assert objects["manifest.json"]["sessions"] == {}
    assert [s["issueKey"] for s in story["recentlyShipped"]] == ["HOME-6"]
    for private in ("HOME-4", "Ship it", "Coded it", "Pull request 21"):
        assert private not in json.dumps(objects)


def test_cycle_fails_on_a_damaged_state(monkeypatch, full_cycle, github):
    Rows(monkeypatch, {4: MERGED})
    github.private.data["private", "github-pulls.json"] = b"{}"
    with pytest.raises(runtime.github_source.StateError, match="is not valid"):
        full_cycle(FINISHED, board((4, 1, [])))
    assert written() == {}


@pytest.mark.parametrize("value", [None, "", "True", "1", "false"])
def test_only_true_turns_the_source_on(monkeypatch, full_cycle, github, value):
    Rows(monkeypatch, {4: MERGED})
    for name in list(runtime.os.environ):
        if name.startswith(("GITHUB_", "STATE_")):
            monkeypatch.delenv(name)
    if value is not None:
        monkeypatch.setenv("GITHUB_SOURCE", value)
    full_cycle(FINISHED, board((4, 1, [])))
    assert github.pages == [] and github.private.data == {}


@pytest.mark.parametrize(
    "hours, notice",
    [
        # The merge of the connector is not old yet.
        (47, ""),
        (
            50,
            "The review, speed and token charts count only the factory's own coders. "
            "Their newest data is from 2 November 2026.",
        ),
        # The newest event of all is old too, so only that notice shows.
        (30 + 49, late("3 November 2026")),
    ],
)
def test_a_story_has_one_notice(monkeypatch, full_cycle, github, hours, notice):
    # The merge on GitHub is 30 hours after the merge of the connector.
    Rows(monkeypatch, {4: MERGED})
    merge = FINISHED + timedelta(hours=30)
    pull = source(
        20,
        5,
        openedAt="2026-11-03T10:00:00Z",
        mergedAt=merge.strftime("%Y-%m-%dT%H:%M:%SZ"),
        updatedAt=merge.strftime("%Y-%m-%dT%H:%M:%SZ"),
    )
    github.answers = [answer(pull), []]
    story = full_cycle(FINISHED + timedelta(hours=hours), board((4, 1, []), (5, 1, [])))
    assert story["notice"] == notice


def test_a_story_without_a_merge_of_the_connector_has_no_notice(
    monkeypatch, full_cycle, github
):
    Rows(monkeypatch, {4: dict(state="review")})
    github.answers = [answer(source(20, 5, merged=2)), []]
    story = full_cycle(NEW + timedelta(hours=3), board((4, 1, []), (5, 1, [])))
    assert story["notice"] == ""


T3_USAGE = {
    "version": 1,
    "updatedAt": "2026-11-05T09:00:00Z",
    "buckets": [
        dict(
            day=day,
            model=model,
            input_tokens=read,
            cached_input_tokens=cached,
            output_tokens=output,
            sessions=77,
        )
        for day, model, read, cached, output in [
            # The day before the start does not count.
            ("2026-11-02", "gpt-6.2-astra", 5000, 0, 5),
            ("2026-11-03", "gpt-6.2-astra", 1000, 250, 10),
            ("2026-11-04", "claude-opus-5-6", 400, 300, 20),
        ]
    ],
}


@pytest.fixture
def t3_usage(monkeypatch, github):
    """Turn the T3 usage on, with an upload in the private store."""
    monkeypatch.setenv("PUBLISH_USAGE_STATS", "true")
    monkeypatch.setenv("T3_USAGE_SOURCE", "true")
    monkeypatch.setenv("T3_USAGE_SINCE", "2026-11-03")
    for name in ("AWS_ENDPOINT_URL", "AWS_REGION"):
        monkeypatch.setenv(f"T3_USAGE_{name}", "private-store")
    for name in ("AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"):
        monkeypatch.setenv(f"T3_USAGE_{name}", "t3")
    monkeypatch.setenv("T3_USAGE_BUCKET", "t3-private")
    data = github.private.data
    data["t3-private", "t3-usage.json"] = runtime.t3_usage_source.encode(T3_USAGE)
    return data


T3_NOTICE = (
    "The cache hit rate and the tokens by model also count T3 Code sessions on a "
    "workstation, to 4 November 2026."
)


# invariant: HOME-2750-1
def test_the_t3_usage_joins_two_token_charts(monkeypatch, full_cycle, github, t3_usage):
    usage_store(monkeypatch, {4: [(1000, 750, 50)]})
    items = board((4, 1, []))
    monkeypatch.setenv("T3_USAGE_SOURCE", "false")
    off = full_cycle(DAY_AFTER, items)
    monkeypatch.setenv("T3_USAGE_SOURCE", "true")
    sys.modules["boto3"].client().put_object.reset_mock()
    # full_cycle checks each written object against the snapshot schema.
    on = full_cycle(DAY_AFTER, items)
    assert on["charts"].pop("weeklyCacheHitRate") == [
        {"label": "Week of 2026-11-02", "value": 100 * 1300 / 2400}
    ]
    assert on["charts"].pop("tokensByModel") == [
        {"label": "gpt-6.2-astra", "value": 2060},
        {"label": "claude-opus-5-6", "value": 420},
    ]
    assert on["stats"].pop("t3Tokens")["value"] == 1430
    assert (off.pop("notice"), on.pop("notice")) == ("", T3_NOTICE)
    del off["charts"]["weeklyCacheHitRate"], off["charts"]["tokensByModel"]
    assert on == off
    # The document stays private, with its days and its count of sessions.
    assert ("private", "t3-usage.json") not in t3_usage
    public = json.dumps(written())
    for private in ("t3-usage", 'sessions": 77', "2026-11-04", "input_tokens"):
        assert private not in public


def test_the_t3_usage_waits_for_the_first_upload(monkeypatch, full_cycle, t3_usage):
    usage_store(monkeypatch, {4: [(1000, 750, 50)]})
    del t3_usage["t3-private", "t3-usage.json"]
    story = full_cycle(DAY_AFTER, board((4, 1, [])))
    assert story["notice"] == ""
    assert "t3Tokens" not in story["stats"]
    assert story["charts"]["tokensByModel"] == [
        {"label": "gpt-6.2-astra", "value": 1050}
    ]


def test_cycle_fails_on_a_damaged_t3_usage(monkeypatch, full_cycle, t3_usage):
    usage_store(monkeypatch, {4: []})
    t3_usage["t3-private", "t3-usage.json"] = b'{"version": 1, "title": "x"}'
    with pytest.raises(runtime.t3_usage_source.StateError, match="is not valid"):
        full_cycle(DAY_AFTER, board((4, 1, [])))
    assert written() == {}
    # Without the token metrics no part of the cycle needs the document.
    monkeypatch.setenv("PUBLISH_USAGE_STATS", "false")
    assert "t3Tokens" not in full_cycle(DAY_AFTER, board((4, 1, [])))["stats"]


def test_the_notice_gives_the_date_of_each_token_source(
    monkeypatch, full_cycle, github, t3_usage
):
    usage_store(monkeypatch, {4: [(1000, 750, 50)]})
    delivery = runtime.delivery
    monkeypatch.setattr(
        runtime,
        "delivery",
        lambda cursor, project, issue: (
            delivery(cursor, project, issue) if issue == 4 else None
        ),
    )
    github.answers = [
        answer(
            source(
                20,
                5,
                openedAt="2026-11-05T10:00:00Z",
                mergedAt="2026-11-05T12:00:00Z",
                updatedAt="2026-11-05T12:00:00Z",
            )
        ),
        [],
    ]
    at = datetime(2026, 11, 5, 13, tzinfo=timezone.utc)
    story = full_cycle(at, board((4, 1, []), (5, 1, [])))
    assert story["notice"] == (
        "The review and speed charts and the tokens of each merged issue count only "
        "the factory's own coders. Their newest data is from 2 November 2026. The "
        "cache hit rate and the tokens by model also count T3 Code sessions on a "
        "workstation, to 4 November 2026."
    )


@pytest.mark.parametrize("source", ["true", "false"])
def test_a_late_story_still_names_the_t3_usage(
    monkeypatch, full_cycle, github, t3_usage, source
):
    monkeypatch.setenv("GITHUB_SOURCE", source)
    usage_store(monkeypatch, {4: [(1000, 750, 50)]})
    at = datetime(2026, 11, 20, tzinfo=timezone.utc)
    story = full_cycle(at, board((4, 1, [])))
    late = runtime.LATE_NOTICE.format(date="2 November 2026")
    assert story["notice"] == f"{late} {T3_NOTICE}"


def test_the_t3_usage_has_a_notice_without_the_github_source(
    monkeypatch, full_cycle, github, t3_usage
):
    monkeypatch.setenv("GITHUB_SOURCE", "false")
    usage_store(monkeypatch, {4: [(1000, 750, 50)]})
    assert full_cycle(DAY_AFTER, board((4, 1, [])))["notice"] == T3_NOTICE


@pytest.mark.parametrize(
    "value, reason",
    [(None, "is not set"), ("bucket", "is the public bucket")],
)
def test_the_t3_usage_needs_its_own_private_bucket(
    monkeypatch, full_cycle, t3_usage, value, reason
):
    usage_store(monkeypatch, {4: []})
    if value:
        monkeypatch.setenv("T3_USAGE_BUCKET", value)
    else:
        monkeypatch.delenv("T3_USAGE_BUCKET")
    with pytest.raises(RuntimeError, match=f"T3_USAGE_BUCKET {reason}"):
        full_cycle(DAY_AFTER, board((4, 1, [])))
    assert written() == {}


LATER = NEW + timedelta(hours=10)


@pytest.fixture
def public_bucket(full_cycle):
    """Keep the published objects across cycles."""
    s3 = sys.modules["boto3"].client()
    data = {}
    s3.get_object.side_effect = lambda Bucket, Key: {"Body": BytesIO(data[Key])}
    s3.put_object.side_effect = lambda Bucket, Key, Body, ContentType: data.update(
        {Key: Body}
    )

    def live():
        """Return the manifest and each document that it names, by its key."""
        manifest = json.loads(data["manifest.json"])
        documents = {"story": json.loads(data[manifest["story"]])}
        for name in ("goals", "issues", "sessions"):
            for key, path in manifest[name].items():
                documents[key] = json.loads(data[path])
        return manifest, documents

    return types.SimpleNamespace(s3=s3, data=data, live=live)


def test_a_session_id_that_names_a_withdrawn_issue_leaves(
    monkeypatch, views, full_cycle, public_bucket
):
    views.executescript("""
        INSERT INTO public.storyboard_delivery VALUES
            ('HOME', 5, 'HOME-5', 'review', 0, NULL, NULL, NULL);
        UPDATE public.storyboard_prose_messages SET issue_id = 5
            WHERE itsaplan_project = 'HOME';
    """)
    publish = runtime.publish

    def synthetic_session(s3, bucket, now, story, goals, issues, sessions):
        session = sessions.pop(public_id("s4"))
        session["id"] = "home-004"
        sessions["home-004"] = session
        for event in issues["HOME-5"]["timeline"]:
            if event["kind"] == "session":
                event["sessionId"] = "home-004"
        publish(s3, bucket, now, story, goals, issues, sessions)

    monkeypatch.setattr(runtime, "publish", synthetic_session)
    full_cycle(LATER, board((4, 1, []), (5, 1, [])))
    manifest, documents = public_bucket.live()
    assert documents["home-004"]["issueKey"] == "HOME-5"
    assert runtime.withdrawal.session_ids(documents["HOME-5"]) == {"home-004"}

    assert runtime.withdrawal.withdraw(
        public_bucket.s3, "bucket", LATER, {"HOME-5"}, lambda: [], publish
    ) == (1, 1)
    manifest, documents = public_bucket.live()
    assert manifest["sessions"] == {}
    assert "home-004" not in documents
    assert not runtime.withdrawal.session_ids(documents["HOME-5"])


@pytest.mark.parametrize(
    "detail, second_pull", [("true", True), ("true", False), ("false", False)]
)
def test_a_published_title_outlives_an_edit_on_github(
    monkeypatch, full_cycle, public_bucket, github_items, detail, second_pull
):
    monkeypatch.setenv("PUBLISH_REVIEW_DETAIL", detail)
    Rows(monkeypatch, {4: MERGED})
    title = "Follow-up for HOME-4"
    github_items.append(pull(20, 5, title=title))
    if second_pull:
        github_items.append(pull(19, 5))
    items = board((4, 1, []), (5, 1, []))
    full_cycle(LATER, items)
    before, documents = public_bucket.live()
    assert list(before["issues"]) == ["HOME-4", "HOME-5"]
    issue = documents["HOME-5"]
    if second_pull:
        assert issue["pullRequests"] == [
            {"number": 19, "title": "Pull request 19"},
            {"number": 20, "title": title},
        ]
    else:
        assert issue["title"] == title
        assert ("pullRequests" in issue) == (detail == "true")

    github_items[0].update(title="Follow-up", updated_at=hour(10))
    monkeypatch.setattr(sys.modules["psycopg"], "connect", raises)
    with pytest.raises(ConnectionError):
        full_cycle(LATER + timedelta(minutes=15), items)
    facts = runtime.last_facts(sys.modules["boto3"])
    assert next(f for f in facts if f["number"] == 20)["names"] == ["HOME-5"]
    assert public_bucket.live() == (before, documents)

    items[0]["labelIds"] = [7]
    with pytest.raises(ConnectionError):
        full_cycle(LATER + timedelta(minutes=20), items)
    manifest, remaining = public_bucket.live()
    assert manifest["issues"] == {}
    assert title not in json.dumps(remaining)


@pytest.fixture
def last_story(
    monkeypatch, views, full_cycle, github, t3_usage, request, public_bucket
):
    """Publish a story of three issues to a bucket that keeps its objects.

    The connector merged HOME-4. HOME-5 and HOME-6 come from GitHub, and the
    pull request of HOME-5 names HOME-4. next(items) runs a cycle five minutes
    later, on another board.
    """
    monkeypatch.setenv("PUBLISH_ISSUE_INDEX", "true")
    s3, data, live = public_bucket.s3, public_bucket.data, public_bucket.live
    number = getattr(request, "param", 20)
    facts = [source(number, 5, names=[4], merged=2), source(21, 6, merged=3)]
    github.answers = [answer(*facts), []]
    full_cycle(LATER, board((4, 1, []), (5, 1, []), (6, 1, [])))

    def run(items):
        s3.reset_mock()
        set_cycle(monkeypatch, LATER + timedelta(minutes=5), items)
        runtime.main()

    manifest, documents = live()
    assert list(manifest["issues"]) == ["HOME-4", "HOME-5", "HOME-6"]
    assert len(manifest["sessions"]) == 1
    assert "Coded it" in json.dumps(documents)
    return types.SimpleNamespace(s3=s3, data=data, live=live, next=run, views=views)


WITHDRAWN = board((4, 1, [7]), (5, 1, []), (6, 1, []))


def raises(*args, **kwargs):
    raise ConnectionError("HOME-4 Ship it")


def stop_at(monkeypatch, last_story, github, t3_usage, place):
    """Give the usual cycle a fault. The withdraw-only step comes before it."""
    documents, publish = runtime.documents, runtime.publish
    if place == "GitHub setting":
        monkeypatch.delenv("STATE_BUCKET")
    elif place == "GitHub store":
        monkeypatch.setattr(github.private, "get_object", raises)
    elif place == "GitHub state":
        github.private.data["private", "github-pulls.json"] = b"{}"
    elif place == "T3 state":
        t3_usage["t3-private", "t3-usage.json"] = b"{}"
    elif place == "database":
        monkeypatch.setattr(sys.modules["psycopg"], "connect", raises)
    elif place == "view":
        last_story.views.execute("DROP TABLE public.storyboard_reviews")
    elif place == "text scan":
        monkeypatch.setattr(runtime, "documents", partial(documents, scan=raises))
    elif place == "schema":
        monkeypatch.setattr(
            runtime,
            "documents",
            lambda *args, **options: (
                {"newField": "HOME-4"},
                *documents(*args, **options)[1:],
            ),
        )
        monkeypatch.setattr(runtime, "notice", lambda *args: "")
    else:
        assert place == "last scan"

        def scan_fails(*args, withdraw_from=None):
            if withdraw_from:
                return publish(*args, withdraw_from=withdraw_from)
            return publish(*args, scan=raises)

        monkeypatch.setattr(runtime, "publish", scan_fails)


STEP = "withdrew 2 issues and 1 sessions"
PRIVATE_TEXTS = ("HOME-", "Ship it", "Coded it", "Pull request 2", "session-")


# invariant: HOME-2761-1
# invariant: HOME-2722-2
@pytest.mark.parametrize(
    "place, facts",
    [
        ("GitHub setting", False),
        ("GitHub store", False),
        ("GitHub state", False),
        ("T3 state", True),
        ("database", True),
        ("view", True),
        ("text scan", True),
        ("schema", True),
        ("last scan", True),
    ],
)
def test_an_issue_leaves_the_story_when_the_cycle_fails(
    monkeypatch, last_story, github, t3_usage, caplog, place, facts
):
    before, _ = last_story.live()
    stop_at(monkeypatch, last_story, github, t3_usage, place)
    caplog.clear()
    # The error leaves main, so the Job fails.
    with pytest.raises(Exception):
        last_story.next(WITHDRAWN)
    manifest, documents = last_story.live()
    # Without the facts, no issue with a pull request of GitHub can stay.
    assert list(manifest["issues"]) == (["HOME-6"] if facts else [])
    assert manifest["sessions"] == {}
    for private in ("HOME-4", "HOME-5", "Ship it", "Coded it", "PR #42", "request 20"):
        assert private not in json.dumps([manifest, documents])
    assert manifest["generatedAt"] == before["generatedAt"]
    lines = [r.getMessage() for r in caplog.records if r.name == "runtime"]
    assert lines == [STEP if facts else "withdrew 3 issues and 1 sessions"]
    assert not any(text in caplog.text for text in PRIVATE_TEXTS)


@pytest.mark.parametrize(
    "last_story", [20, 42], indirect=True, ids=["own PR", "shared PR"]
)
@pytest.mark.parametrize("facts", [True, False])
def test_a_github_merge_with_an_issue_duration_still_leaves(
    monkeypatch, last_story, facts
):
    manifest, documents = last_story.live()
    story = documents["story"]
    # Even when HOME-5 shows PR #42, the review belongs to HOME-4.
    assert [p["label"] for p in story["charts"]["reviewRounds"]] == ["PR #42"]
    story["charts"]["issueToMergeHours"].append({"label": "HOME-5", "value": 1})
    body = json.dumps(story).encode()
    manifest["story"] = f"objects/{hashlib.sha256(body).hexdigest()}.json"
    last_story.data[manifest["story"]] = body
    last_story.data["manifest.json"] = json.dumps(manifest).encode()
    if not facts:
        monkeypatch.setattr(runtime, "last_facts", lambda _: None)
    set_cycle(monkeypatch, LATER, WITHDRAWN)
    runtime.withdraw(sys.modules["boto3"], last_story.s3)
    manifest, documents = last_story.live()
    assert list(manifest["issues"]) == (["HOME-6"] if facts else [])
    assert "HOME-5" not in json.dumps(documents)
    assert documents["story"]["charts"]["reviewRounds"] == []


@pytest.mark.parametrize(
    "change",
    [
        dict(labelIds=[8]),
        dict(labelIds=[10, 9]),
        dict(archivedAt="2026-11-20T00:00:00Z"),
        dict(projectId=2),
        None,
    ],
    ids=["security", "intsec", "archived", "other project", "not on the board"],
)
def test_each_way_out_of_the_allowed_issues_withdraws(monkeypatch, last_story, change):
    items = board((4, 1, []), (5, 1, []), (6, 1, []))
    if change:
        items[0].update(change)
    else:
        del items[0]
    monkeypatch.setattr(sys.modules["psycopg"], "connect", raises)
    with pytest.raises(ConnectionError):
        last_story.next(items)
    assert list(last_story.live()[0]["issues"]) == ["HOME-6"]


@pytest.mark.parametrize(
    "items, error",
    [
        (None, ConnectionError),
        ([], RuntimeError),
        (board((4, 1, [77]), (5, 1, []), (6, 1, [])), KeyError),
    ],
    ids=["no answer", "empty board", "unknown label"],
)
def test_without_a_complete_board_the_last_story_stays(
    monkeypatch, last_story, caplog, items, error
):
    before = dict(last_story.data)
    caplog.clear()
    if items is None:
        last_story.s3.reset_mock()
        monkeypatch.setattr(runtime, "read_board", raises)
    with pytest.raises(error):
        runtime.main() if items is None else last_story.next(items)
    # The step ends before its first request to the bucket.
    assert last_story.s3.mock_calls == [] and last_story.data == before
    lines = [r.getMessage() for r in caplog.records if r.name == "runtime"]
    assert lines == [f"the withdrawal step failed: {error.__name__}"]


def test_the_step_reads_only_the_manifest_when_no_issue_leaves(
    monkeypatch, last_story, github, caplog
):
    items = board((4, 1, []), (5, 1, []), (6, 1, []), (7, 1, [7]))
    monkeypatch.setattr(runtime.github_source, "refresh", raises)
    monkeypatch.setattr(github.private, "get_object", raises)
    before = dict(last_story.data)
    caplog.clear()
    # The cycle stops at its first source, so each request is of the step.
    with pytest.raises(ConnectionError):
        last_story.next(items)
    ((name, _, options),) = last_story.s3.mock_calls
    assert name == "get_object"
    assert options == {"Bucket": "bucket", "Key": "manifest.json"}
    assert last_story.data == before and caplog.messages == []


@pytest.mark.parametrize("fault", ["error", "damaged story", "commit"])
def test_a_fault_of_the_step_does_not_stop_the_cycle(
    monkeypatch, last_story, caplog, fault
):
    publish = runtime.publish
    if fault == "error":
        monkeypatch.setattr(runtime.withdrawal, "withdraw", raises)
    elif fault == "damaged story":
        last_story.data[last_story.live()[0]["story"]] += b" "
    else:

        def commit_fails(*args, withdraw_from=None):
            return raises() if withdraw_from else publish(*args)

        monkeypatch.setattr(runtime, "publish", commit_fails)
    caplog.clear()
    last_story.next(WITHDRAWN)
    manifest, documents = last_story.live()
    assert list(manifest["issues"]) == ["HOME-6"] and manifest["sessions"] == {}
    assert "HOME-4" not in json.dumps([manifest, documents])
    assert manifest["generatedAt"] == "2026-11-20T10:05:00Z"
    lines = [r.getMessage() for r in caplog.records if r.name == "runtime"]
    error = "ValueError" if fault == "damaged story" else "ConnectionError"
    assert lines == [f"the withdrawal step failed: {error}"]
    assert not any(text in caplog.text for text in PRIVATE_TEXTS)


def test_a_good_cycle_follows_the_step_with_new_numbers(last_story, caplog):
    shipped = last_story.live()[1]["story"]["stats"]["shipped"]["value"]
    caplog.clear()
    last_story.next(WITHDRAWN)
    manifest, documents = last_story.live()
    commits = [
        json.loads(call.kwargs["Body"])
        for call in last_story.s3.put_object.call_args_list
        if call.kwargs["Key"] == "manifest.json"
    ]
    assert [c["generatedAt"] for c in commits] == [
        "2026-11-20T10:00:00Z",
        "2026-11-20T10:05:00Z",
    ]
    assert [list(c["issues"]) for c in commits] == [["HOME-6"], ["HOME-6"]]
    first = json.loads(last_story.data[commits[0]["story"]])
    # The step keeps the numbers, and the cycle computes them again.
    assert first["stats"]["shipped"]["value"] == shipped == 3
    assert documents["story"]["stats"]["shipped"]["value"] == 1
    lines = [r.getMessage() for r in caplog.records if r.name == "runtime"]
    assert lines == [STEP]


@pytest.mark.parametrize("fault", [False, True])
def test_the_cycle_holds_no_object_of_the_step(monkeypatch, last_story, fault):
    documents, publish = runtime.documents, runtime.publish
    tracked = []

    class Marker(str):
        """A string that can take a weak reference without changing the JSON."""

    def track(record, key):
        record[key] = Marker(record[key])
        tracked.append(weakref.ref(record[key]))

    def step_publish(*args, withdraw_from=None):
        if not withdraw_from:
            return publish(*args)
        story, goals, issues, sessions = args[3:]
        for document in (story, *goals.values(), *issues.values(), *sessions.values()):
            track(document, "kind")
        # A retained chart can outlive its story.
        for points in story["charts"].values():
            for point in points:
                track(point, "label")
        return raises() if fault else publish(*args, withdraw_from=withdraw_from)

    def usual_documents(*args, **options):
        gc.collect()
        assert tracked and all(ref() is None for ref in tracked)
        return documents(*args, **options)

    monkeypatch.setattr(runtime, "publish", step_publish)
    monkeypatch.setattr(runtime, "documents", usual_documents)
    last_story.next(WITHDRAWN)


def test_ingest_uses_only_the_settings_of_its_bucket(monkeypatch, full_cycle):
    for name in list(runtime.os.environ):
        if name.startswith(("AWS_", "STATE_")) or name in ("BUCKET", "DATABASE_URL"):
            monkeypatch.delenv(name)
    settings = {
        "T3_USAGE_BUCKET": "private",
        "T3_USAGE_AWS_ENDPOINT_URL": "private-store",
        "T3_USAGE_AWS_REGION": "region",
        "T3_USAGE_AWS_ACCESS_KEY_ID": "id",
        "T3_USAGE_AWS_SECRET_ACCESS_KEY": "key",
    }
    for name, value in settings.items():
        monkeypatch.setenv(name, value)
    sys.modules["boto3"].client = lambda service, **options: options
    served = []
    monkeypatch.setattr(
        runtime.t3_usage_ingest, "serve", lambda *chosen: served.append(chosen)
    )
    runtime.ingest()
    ((client, bucket),) = served
    assert bucket == "private"
    assert client == dict(
        endpoint_url="private-store",
        region_name="region",
        aws_access_key_id="id",
        aws_secret_access_key="key",
    )
    monkeypatch.delenv("T3_USAGE_BUCKET")
    with pytest.raises(RuntimeError, match="T3_USAGE_BUCKET is not set"):
        runtime.ingest()


def test_experiments_use_the_live_board_and_a_separate_write(monkeypatch, full_cycle):
    Store(monkeypatch, [(4, "s", "t", OPENED, "Reply")], merged_at=FINISHED)
    monkeypatch.setenv("EXPERIMENTS_API_URL", "http://artifacts")
    monkeypatch.setenv("GITHUB_SOURCE", "true")
    monkeypatch.setattr(runtime.github_source, "settings", lambda env: None)
    monkeypatch.setattr(
        runtime.github_source, "refresh", lambda *args, **kwargs: ([], [])
    )
    monkeypatch.setattr(runtime, "private_store", lambda *args: (None, "private"))
    calls = []

    def reader(url):
        assert url == "http://artifacts"

        def get(path):
            calls.append(path)
            if path == "":
                return (
                    b'{"experiments":["HOME-4-a","HOME-5-a","HOME-6-a","OTHER-1-abc"]}'
                )
            return None

        return get

    monkeypatch.setattr(runtime.experiments_source, "reader", reader)
    written = []
    monkeypatch.setattr(
        runtime,
        "publish_experiments",
        lambda s3, bucket, doc: written.append((bucket, doc)),
    )
    full_cycle(FINISHED, board((4, 1, []), (5, 1, [7])))
    assert calls == ["", "/HOME-4-a/contract.yaml"]
    assert written == [
        (
            "private",
            {
                "version": 1,
                "kind": "experiments",
                "generatedAt": "2026-11-02T12:00:00Z",
                "runs": [],
            },
        )
    ]


def test_experiment_withdrawal_only_drops_rows(monkeypatch):
    s3 = MagicMock()
    old = json.loads((Path(__file__).parent / "fixtures/experiments.json").read_text())
    s3.get_object.return_value = {"Body": BytesIO(json.dumps(old).encode())}
    writes = []
    monkeypatch.setattr(
        runtime, "publish_experiments", lambda s3, bucket, doc: writes.append(doc)
    )
    # One issue leaves. No PR can be confirmed while GitHub is unavailable.
    runtime.withdraw_experiments(
        s3, "bucket", {r["issueKey"] for r in old["runs"][:-1]}, None
    )
    assert writes == [dict(old, runs=old["runs"][3:-1])]
