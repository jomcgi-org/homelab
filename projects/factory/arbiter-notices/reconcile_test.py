from unittest.mock import Mock
from urllib.parse import parse_qs, urlsplit

import pytest

import reconcile as worker


@pytest.mark.parametrize(
    "offset,author,reverts",
    [
        (-1, "joe", False),
        (86399, "joe", True),
        (86400, "joe", False),
        (1, "someone", False),
    ],
)
@pytest.mark.parametrize(
    "outcome",
    [
        "allow_weakening",
        "invalid",
        "self_proposal",
        "left_to_joe",
        "uphold",
        "suspended",
    ],
)
@pytest.mark.parametrize("blocked", [True, False])
def test_merge_and_veto(monkeypatch, offset, author, reverts, outcome, blocked):
    monkeypatch.setenv("JOE_USER_ID", "joe")
    monkeypatch.setenv("HOME_COLUMN_ID", "7")
    monkeypatch.setenv("ALERTS_WEBHOOK", "https://discord.invalid/alerts")
    send = Mock()
    monkeypatch.setattr(worker, "request", send)
    db = worker.journal(":memory:")
    services = worker.Services()
    head = "a" * 40
    created = "2026-01-01T00:00:00Z"
    merged = worker.timestamp(created) + 172800

    def as_iso(seconds):
        return worker.dt.datetime.fromtimestamp(seconds, worker.dt.UTC).isoformat()

    pr = {
        "state": "open",
        "merged_at": None,
        "head": {"sha": head},
        "number": 1,
        "node_id": "PR",
        "merge_commit_sha": "b" * 40,
    }
    services.pull = Mock(return_value=pr)
    services.github = Mock(
        return_value={
            "data": {"revertPullRequest": {"revertPullRequest": {"number": 9}}}
        }
    )
    services.tracker = Mock(
        side_effect=[
            {"id": 12},
            None,
            {
                "items": [
                    {
                        "kind": "comment",
                        "issueId": 12,
                        "actorUserId": author,
                        "editedAt": None,
                        "body": "/veto",
                        "createdAt": as_iso(merged + offset),
                    }
                ]
            },
        ]
    )
    worker.ingest(
        db,
        "key",
        {
            "arbiter_repository": worker.REPO,
            "arbiter_pull_request": 1,
            "arbiter_head": head,
            "arbiter_created_at": created,
            "outcome": outcome,
        },
    )

    if blocked:
        db.executemany(
            "INSERT INTO decisions(key,created,overturned,closed,notified,outcome) VALUES(?,0,1,1,1,'allow_weakening')",
            [("prior1",), ("prior2",)],
        )

    def row():
        return db.execute("SELECT * FROM decisions WHERE key='key'").fetchone()

    publish = Mock()
    worker.poll(db, services, merged - 1, publish)
    assert services.tracker.call_args_list[0].args[0].startswith("/projects/HOME/")
    services.tracker.assert_called_with(
        "/issues/12", {"assigneeUserId": "joe"}, "PATCH"
    )
    send.assert_called_once()
    assert send.call_args.args[0] == "https://discord.invalid/alerts"
    assert head in send.call_args.args[1]["content"]
    expected = "suspended" if blocked and outcome == "allow_weakening" else outcome
    title = services.tracker.call_args_list[0].args[1]["title"]
    assert title.startswith(f"Arbiter {expected} on ")
    assert send.call_args.args[1]["content"] == title
    assert row()["outcome"] == outcome
    pr.update(state="closed", merged_at=as_iso(merged))
    worker.poll(db, services, merged + 90000, publish)
    description = services.tracker.call_args_list[0].args[1]["description"]
    assert "/veto" in description
    assert bool(row()["overturned"]) == reverts
    assert row()["revert_pr"] == (9 if reverts else None)
    assert services.github.call_count == int(reverts)


def test_last_ten():
    db = worker.journal(":memory:")
    for i in range(11):
        db.execute(
            "INSERT INTO decisions(key,outcome,created,overturned) VALUES(?,?,?,?)",
            (str(i), "uphold" if i < 2 else "suspended", i * 100, int(i < 2)),
        )
        assert worker.suspended(db) == (1 <= i < 10)


def test_fixture_merge_while_observer_is_idle(tmp_path):
    import subprocess

    def git(*args):
        return subprocess.check_output(
            [
                "git",
                "-c",
                "user.name=Fixture",
                "-c",
                "user.email=fixture@example.invalid",
                *args,
            ],
            cwd=tmp_path,
            text=True,
        ).strip()

    git("init", "-q", "-b", "main")
    git("commit", "--allow-empty", "-qm", "base")
    git("checkout", "-qb", "fixture")
    git("commit", "--allow-empty", "-qm", "decision")
    head = git("rev-parse", "HEAD")
    git("checkout", "-q", "main")
    db = worker.journal(":memory:")
    worker.ingest(
        db,
        "fixture",
        {
            "arbiter_repository": worker.REPO,
            "arbiter_pull_request": 1,
            "arbiter_head": head,
            "arbiter_created_at": "2026-01-01T00:00:00Z",
            "outcome": "allow_weakening",
        },
    )
    git("merge", "--no-ff", "--no-edit", "fixture")
    assert git("rev-parse", "HEAD^2") == head
    merged = git("show", "-s", "--format=%cI", "HEAD")
    services = Mock()
    services.ticket.return_value = 12
    services.pull.return_value = {
        "state": "closed",
        "merged_at": merged,
        "head": {"sha": head},
    }
    services.veto.return_value = False
    worker.poll(
        db,
        services,
        worker.timestamp(merged) + 1,
        Mock(),
    )
    assert db.execute("SELECT closed FROM decisions").fetchone()[0] == 0
    services.revert.assert_not_called()


def test_first_notice_after_deadline():
    db = worker.journal(":memory:")
    head = "a" * 40
    merged = "2026-01-01T00:00:00Z"
    worker.ingest(
        db,
        "key",
        {
            "arbiter_repository": worker.REPO,
            "arbiter_pull_request": 1,
            "arbiter_head": head,
            "arbiter_created_at": merged,
            "outcome": "invalid",
        },
    )
    services = Mock()
    services.pull.return_value = {
        "state": "closed",
        "merged_at": merged,
        "head": {"sha": head},
    }
    services.ticket.return_value = 12
    services.veto.return_value = False
    worker.poll(
        db,
        services,
        worker.timestamp(merged) + 86400,
        Mock(),
    )
    assert "no open veto window" in services.ticket.call_args.args[2]
    assert "no open veto window" in services.notice.call_args.args[0]
    services.revert.assert_not_called()
    assert db.execute("SELECT closed FROM decisions").fetchone()[0] == 1


def test_approval_before_pending_veto():
    db = worker.journal(":memory:")
    db.executemany(
        "INSERT INTO decisions(key,pr,head,outcome,issue,notified,overturned,closed) VALUES(?,?,'abc','allow_weakening',?,?,?,?)",
        [
            ("approval", 1, None, 0, 0, 0),
            ("pending", 2, 12, 1, 0, 0),
            ("prior", 3, 13, 1, 1, 1),
        ],
    )
    services = Mock()
    merged = "2026-01-01T00:00:00Z"
    services.pull.side_effect = [
        {"head": {"sha": "abc"}, "state": "open", "merged_at": None},
        {"head": {"sha": "abc"}, "state": "closed", "merged_at": merged},
    ]
    services.veto.return_value = True
    services.revert.return_value = 19
    events = []

    def ticket(key, message, description):
        events.append(message)
        return 14

    services.ticket.side_effect = ticket
    services.notice.side_effect = events.append
    assert worker.poll(db, services, worker.timestamp(merged) + 1, events.append) == 0
    published, title, alert = events
    assert published is True
    assert title == alert
    assert title.startswith("Arbiter suspended on ")


def test_reopen_and_veto_during_discord_outage():
    db = worker.journal(":memory:")
    db.execute(
        "INSERT INTO decisions(key,pr,head,outcome) VALUES('k',1,'abc','uphold')"
    )
    services = Mock()
    services.ticket.return_value = 12
    services.notice.side_effect = RuntimeError("offline")
    services.revert.return_value = 9
    services.veto.return_value = True
    pr = {"head": {"sha": "abc"}, "state": "open", "merged_at": None}
    services.pull.return_value = pr
    for state in ("open", "closed", "open"):
        pr["state"] = state
        assert worker.poll(db, services, 0, Mock()) == 1
        assert db.execute("SELECT closed FROM decisions").fetchone()[0] == 0
    pr.update(state="closed", merged_at="2026-01-01T00:00:00Z")
    now = worker.timestamp(pr["merged_at"]) + 1
    assert worker.poll(db, services, now, Mock()) == 1
    assert tuple(
        db.execute("SELECT revert_pr, overturned FROM decisions").fetchone()
    ) == (9, 1)
    services.notice.side_effect = None
    assert worker.poll(db, services, now, Mock()) == 0
    services.ticket.assert_called_once()
    services.revert.assert_called_once_with(pr)
    assert db.execute("SELECT notified FROM decisions").fetchone()[0] == 1


def test_notice_before_head_is_restored():
    db = worker.journal(":memory:")
    db.execute(
        "INSERT INTO decisions(key,pr,head,outcome) VALUES('k',1,'abc','uphold')"
    )
    services = Mock()
    services.ticket.return_value = 12
    pr = {"head": {"sha": "other"}, "state": "open", "merged_at": None}
    services.pull.return_value = pr
    assert worker.poll(db, services, 0, Mock()) == 0
    assert "If this exact head merges" in services.notice.call_args.args[0]
    assert (
        "/veto within 24 hours after this head merges"
        in services.ticket.call_args.args[2]
    )
    pr.update(head={"sha": "abc"}, state="closed", merged_at="2026-01-01T00:00:00Z")
    services.veto.return_value = True
    services.revert.return_value = 9
    assert worker.poll(db, services, worker.timestamp(pr["merged_at"]) + 1, Mock()) == 0
    services.ticket.assert_called_once()
    services.revert.assert_called_once_with(pr)


@pytest.mark.parametrize(
    "field,value",
    [("veto_window", "48h0m0s"), ("overturn_threshold", 3), ("overturn_window", 20)],
)
def test_activation_requires_matching_reviewer_policy(field, value):
    record = dict(
        msg="arbiter enabled in observe mode",
        veto_window="24h0m0s",
        overturn_threshold=2,
        overturn_window=10,
    )
    worker.validate_policy(record)
    record[field] = value
    with pytest.raises(ValueError):
        worker.validate_policy(record)


@pytest.mark.parametrize("match", [True, False])
def test_recover_revert_bounds_full_page(monkeypatch, match):
    monkeypatch.setenv("REVERT_LOGIN", "worker")
    services = worker.Services()
    pr = {"number": 1, "merge_commit_sha": "abc", "base": {"ref": "release/next"}}
    candidate = {
        "user": {"login": "worker"},
        "head": {"repo": {"full_name": worker.REPO}},
        "base": pr["base"],
        "body": services.revert_body(pr),
        "number": 9,
    }
    page = [dict(candidate, body="unrelated")] * 100
    if match:
        page[-1] = candidate
    services.github = Mock(side_effect=[page])
    if match:
        assert services.recover_revert(pr) == 9
    else:
        with pytest.raises(RuntimeError, match="unconfirmed revert submission"):
            services.recover_revert(pr)
    services.github.assert_called_once()
    request = urlsplit(services.github.call_args.args[0])
    assert request.path == f"/repos/{worker.REPO}/pulls"
    assert parse_qs(request.query) == {
        "base": ["release/next"],
        "state": ["all"],
        "per_page": ["100"],
        "sort": ["created"],
        "direction": ["desc"],
    }


@pytest.mark.parametrize(
    "edited,body", [("2026-01-01T00:01:00Z", "/veto"), (None, "/veto please")]
)
def test_veto_requires_original_exact_comment(monkeypatch, edited, body):
    monkeypatch.setenv("JOE_USER_ID", "joe")
    created = "2026-01-01T00:00:00Z"
    comment = dict(
        kind="comment",
        issueId=12,
        actorUserId="joe",
        createdAt=created,
        editedAt=edited,
        body=body,
    )
    services = worker.Services()
    services.tracker = Mock(return_value={"items": [comment]})
    assert not services.veto(12, worker.timestamp(created))
