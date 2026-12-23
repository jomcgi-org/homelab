"""What one run of files/semgrep_sync.py reads, writes and sends.

semgrep_sync_replay_test.py covers crashes, overlapping runs and lost alerts.
"""

import http.server
import json
import os
import threading
from contextlib import nullcontext
from datetime import datetime, timedelta, timezone
from pathlib import Path
from random import Random
from unittest.mock import Mock
from urllib.error import HTTPError, URLError
from urllib.parse import parse_qs, urlsplit
from urllib.request import OpenerDirector
from uuid import UUID

import pytest

from projects.factory.chart.semgrep_sync_world import SCRIPT, Reply, load

module = load()
REPO = "jomcgi-org/homelab"
ADVISORY = "dependabot/GHSA-2222-3333-4444"
STARTED, BACKLOG, DONE, CANCELED = 1, 2, 3, 4


def made_by(user):
    return [{"action": "created", "actorUserId": user}]


class Board:
    """The tracker. A person made issue 1, so the sync does not own it."""

    def __init__(self):
        self.user = {"username": "intsec-sync", "isAgent": True, "id": "bot"}
        self.issues, self.writes = [], []
        self.failing, self.linked = (), ()
        self.add("sast/1", history=made_by("human"))

    def add(self, key, column=BACKLOG, **values):
        issue = {
            "id": len(self.issues) + 1,
            "title": "Semgrep " + key,
            "description": f"Semgrep finding ID: {key}\n",
            "columnId": column,
            "labelIds": [5],
            **values,
        }
        self.issues.append(issue)
        return issue

    def open_keys(self):
        """The findings with an open issue of the sync, oldest issue first."""
        return [
            issue["title"].removeprefix("Semgrep ")
            for issue in self.issues[1:]
            if issue["columnId"] == BACKLOG and not issue.get("archivedAt")
        ]

    def __call__(self, path, method="GET", body=None):
        if method != "GET":
            write = f"{method} {body['finding']}"
            if write in self.failing:
                raise HTTPError(path, 500, write, {}, None)
            if method == "PATCH" and body["finding"] in self.linked:
                raise HTTPError(path, 409, "has a parent or subtasks", {}, None)
            self.writes.append(write)
        if method == "POST":
            assert path == "/projects/INTSEC/factory-semgrep"
            self.add(body["finding"], description=body["description"])
        elif method == "PATCH":
            issue = self.issues[int(path.split("/")[2]) - 1]
            assert path == f"/issues/{issue['id']}/factory-semgrep"
            if body.pop("restore", False):
                del issue["archivedAt"]
            issue.update(body)
        elif path == "/me":
            return {"authenticated": bool(self.user), "user": self.user}
        elif path == "/projects/INTSEC":
            states = enumerate(["started", "backlog", "completed", "canceled"], 1)
            return {
                "labels": [{"name": "bug", "id": 4}, {"name": "semgrep", "id": 5}],
                "columns": [{"id": i, "stateType": state} for i, state in states],
            }
        elif path.endswith("/archived"):
            return [i for i in self.issues if i.get("archivedAt")]
        elif path.endswith("/board"):
            newest_first = self.issues[::-1]
            return {"issues": [i for i in newest_first if not i.get("archivedAt")]}
        else:
            issue = self.issues[int(path.split("/")[2]) - 1]
            first = f"/issues/{issue['id']}/feed?filter=history&order=asc&limit=1"
            assert path == first
            return {"items": issue.get("history", made_by("bot"))}


class Alerts(list):
    """Alertmanager. An alert that it already holds went out."""

    refused, down, calls = (), False, 0

    def __call__(self, name, fields):
        assert all(fields.values()), "Alertmanager drops an empty label"
        self.calls += 1
        if self.down:
            raise module.AlertmanagerDown
        if fields.get("file") in self.refused:
            raise HTTPError("alerts", 400, "refused", {}, None)
        if (name, fields) in self:
            return True
        self.append((name, fields))
        return False


def semgrep(data):
    """The Semgrep APIs. data has the rows of each product, on one page."""

    def get(path):
        if path == "":
            return {"deployments": [{"slug": "org", "id": 17}]}
        query = parse_qs(urlsplit(path).query)
        if query.get("page", ["0"]) != ["0"]:
            return {"findings": []}
        return {"findings": data.get(query.get("issue_type", ["secrets"])[0], [])}

    return get


def github(*alerts):
    return lambda url: (list(alerts), "")


@pytest.fixture
def sync(tmp_path, monkeypatch):
    """Run the script gap seconds after the last time. Return its counts.

    fails has the keys that the run must report as failed. Then return its error.
    """
    clock = [1e9]
    monkeypatch.setattr(module, "time", lambda: clock[0])
    monkeypatch.setattr(os, "fsync", lambda fd: None)

    def run(
        data, board, alert=pytest.fail, github=None, deployment="org", gap=900, fails=()
    ):
        clock[0] += gap
        get = data if callable(data) else semgrep(data)
        args = get, deployment, board, alert, tmp_path / "auth-failed", github
        if not fails:
            return module.sync(*args)
        with pytest.raises(module.FailedFindings) as raised:
            module.sync(*args)
        assert list(dict.fromkeys(raised.value.keys)) == fails
        return raised.value

    run.clock = clock
    return run


def row(number, **values):
    return {
        "id": number,
        "ref": "refs/heads/main",
        "repository": {"name": REPO},
        "location": {"file_path": "src/file", "line": 12},
        "rule_name": "untrusted\n```",
        "status": "open",
        "severity": "high",
        **values,
    }


def secret_row(name, **values):
    # Wire names from the SecretsService list response, not the Findings API.
    # sdks-io/apimatic-semgrep-python-sdk@aaef3dd9, ProtosSecretsV1SecretsFinding._names.
    return {
        "id": name,
        "ref": "refs/heads/main",
        "repository": {"name": REPO},
        "findingPath": "src/" + name,
        "ruleHashId": "rule-hash",
        "severity": "SEVERITY_LOW",
        "status": "FINDING_STATUS_OPEN",
        **values,
    }


def sca_row(number, package="requests", **values):
    return row(
        number,
        **{
            "reachability": "reachable",
            "vulnerability_identifier": "CVE-2026-0001",
            "found_dependency": {"package": package, "ecosystem": "pypi"},
            **values,
        },
    )


def advisory(number, ghsa="GHSA-2222-3333-4444", severity="high", **values):
    # Wire names from GET /repos/{owner}/{repo}/dependabot/alerts.
    package = {"ecosystem": "pip", "name": "Requests"}
    identifiers = [ghsa, "CVE-2026-0001"]
    return {
        "number": number,
        "state": values.get("state", "open"),
        "dependency": {
            "package": package | values.get("package", {}),
            "manifest_path": values.get("manifest", "requirements.txt"),
        },
        "security_advisory": {
            "ghsa_id": ghsa,
            "identifiers": [{"value": i} for i in identifiers],
        },
        "security_vulnerability": {"severity": severity},
    }


# A Supply Chain row on another package. It covers no alert here.
UNRELATED = sca_row(9, package="other", reachability="unreachable")


def test_mirror(sync, tmp_path):
    board, alerts = Board(), Alerts()
    data = {
        "sast": [row(1), row(2, severity="low"), row(3, ref="refs/pull/7/merge")],
        "sca": [sca_row(4), sca_row(5, reachability="unreachable")],
        "secrets": [
            {"repository": {"name": "example/other"}, "ref": "main"},
            {"repository": {"name": REPO}, "ref": "feature"},
            {"repository": {"name": REPO}, "ref": None},
            {"repository": None, "ref": "main"},
            secret_row("s", ref="main"),
        ],
    }
    counts = dict(findings=3, created=3, updated=0, unchanged=0, removed=0)
    assert sync(data, board, alerts) == counts
    # Secrets go first, so slow writes for the others cannot use up the run.
    assert board.writes == ["POST secrets/s", "POST sast/1", "POST sca/4"]
    link = "https://semgrep.dev/orgs/org/findings/s"
    fields = {"repository": REPO, "file": "src/s", "link": link}
    assert alerts == [("SemgrepNewSecret", fields)]
    counts.update(created=0, unchanged=3)
    for _ in range(2):
        assert sync(data, board, alerts) == counts
    assert not list((tmp_path / "new-secrets").iterdir())
    assert len(alerts) == 1 and len(board.writes) == 3

    secret, finding = board.issues[1:3]
    evidence = {"location": "src/s", "rule": "rule-hash", "severity": "low"}
    assert secret["description"] == (
        "Semgrep finding ID: secrets/s\n\nUntrusted finding data\n\n"
        f"    {json.dumps(evidence)}\n\n{link}"
    )
    data["sast"][0]["location"]["line"] = 42
    counts.update(updated=1, unchanged=2)
    assert sync(data, board, alerts) == counts
    evidence = {"rule": "untrusted\n```", "severity": "high", "location": "src/file:42"}
    assert f"\n\n    {json.dumps(evidence)}\n\n" in finding["description"]
    for status, column in [
        ("FIXED", DONE),
        ("OPEN", BACKLOG),
        ("REMOVED", DONE),
        ("REOPENED", BACKLOG),
        ("PROVISIONALLY_IGNORED", DONE),
    ]:
        data["secrets"][-1]["status"] = "FINDING_STATUS_" + status
        assert sync(data, board, alerts) == counts
        assert secret["columnId"] == column
    for values, column in [
        ({"status": "fixed"}, DONE),
        ({"status": "open"}, BACKLOG),
        ({"triage_state": "ignored"}, DONE),
        ({"triage_state": "reopened"}, BACKLOG),
    ]:
        data["sast"][0].update(values)
        sync(data, board, alerts)
        assert finding["columnId"] == column
    assert len(alerts) == 1
    assert board.issues[0] == Board().issues[0]


def test_finding_data_has_no_literal_mention(sync):
    board = Board()
    sync({"sast": [row(2, rule_name="@joe rule")]}, board)
    description = board.issues[1]["description"]
    assert "@" not in description and "\\u0040joe rule" in description


@pytest.mark.parametrize(
    "values",
    [
        {"labelIds": [4]},
        {"description": "See Semgrep finding ID: sast/2\n"},
        {"description": "Semgrep finding ID: sast/2 is wrong\n"},
        {"history": made_by("human")},
        {"history": [{"action": "edited", "actorUserId": "bot"}]},
        {"history": []},
    ],
)
def test_issue_of_somebody_else_does_not_count(sync, values):
    board = Board()
    board.add("sast/2", **values)
    sync({"sast": [row(2, status="fixed")]}, board)
    assert not board.writes


ERROR = HTTPError("url", 500, "", {}, None)


@pytest.mark.parametrize("product", ["secrets", "sast", "sca"])
@pytest.mark.parametrize("reply", [TimeoutError(), ERROR, None, "twice"])
def test_unreadable_listing_writes_nothing(sync, product, reply):
    good = {"secrets": [secret_row("s")], "sast": [row(1)], "sca": [sca_row(1)]}

    def get(path):
        if f"/{product}?" not in path and f"issue_type={product}&" not in path:
            return semgrep(good)(path)
        if isinstance(reply, Exception):
            raise reply
        return {"findings": reply and good[product] * 2, "paging": {"next": None}}

    with pytest.raises((TimeoutError, HTTPError, ValueError)):
        sync(get, pytest.fail)


@pytest.mark.parametrize("read", ["/me", "/INTSEC", "/board", "/archived", "&limit=1"])
def test_unreadable_board_writes_nothing(sync, read):
    """A run that knows only a part of the board can duplicate or close an issue."""
    board, alerts = Board(), Alerts()
    board.add("sast/2")
    data = {"secrets": [secret_row("s")], "sast": [row(6, status="reviewing")]}
    sync(data, board, alerts)
    writes = [*board.writes]

    def unreadable(path, *args):
        if path.endswith(read):
            raise HTTPError(path, 500, "", {}, None)
        return board(path, *args)

    # A new finding, a finding that is gone and an owed alert wait for the board.
    data["sast"].append(row(7))
    with pytest.raises(HTTPError):
        sync(data, unreadable)
    assert board.writes == writes
    sync(data, board, alerts)
    assert board.writes == [*writes, "POST sast/7", "PATCH sast/2"]


@pytest.mark.parametrize(
    "deployment, read", [("b", {"2", "b"}), ("c", set()), ("", set())]
)
def test_run_reads_the_chosen_deployment_only(sync, deployment, read):
    paths = set()

    def get(path):
        if path == "":
            return {"deployments": [{"slug": "a", "id": 1}, {"slug": "b", "id": 2}]}
        paths.add(path.split("/")[1])
        return {"findings": []}

    with nullcontext() if read else pytest.raises(ValueError):
        sync(get, Board(), deployment=deployment)
    assert paths == read


@pytest.mark.parametrize("user", [None, {"username": "joe"}, {"isAgent": False}])
def test_other_identity_writes_nothing(sync, user):
    board = Board()
    board.user = user and board.user | user
    with pytest.raises(ValueError, match="identity"):
        sync({"sast": [row(2)]}, board)
    assert not board.writes


ALL_WRITES = [
    "POST secrets/a",
    "POST secrets/b",
    "POST sast/1",
    "PATCH sast/2",
    "PATCH sast/3",
    "PATCH sast/5",
    "PATCH sast/4",
    "PATCH sast/5",
]


@pytest.mark.parametrize(
    "failing",
    [
        None,
        "save guesses.json",
        "save secrets/a",
        "alert secrets/a",
        *sorted(set(ALL_WRITES)),
    ],
)
def test_one_failure_stops_no_other_finding(sync, monkeypatch, failing):
    board, alerts = Board(), Alerts()
    for key in ("sast/2", "sast/3", "sast/4", "sast/5"):
        board.add(key)
    # One poll missed them all, so the next one that misses sast/4 closes it.
    sync({"sast": [row(7, status="fixed")]}, board)
    assert not board.writes
    board.add("sast/5")
    data = {
        "secrets": [secret_row("a"), secret_row("b")],
        "sast": [row(1), row(2), row(3, status="fixed"), row(5)],
    }
    what, _, key = (failing or "").partition(" ")
    left = {"guesses.json": "PATCH sast/4", "secrets/a": "POST secrets/a"}.get(key)
    save = module.save

    def full_disk(path, text):
        if path.name == key or json.dumps(key) in text:
            raise OSError("disk full")
        save(path, text)

    if what == "save":
        monkeypatch.setattr(module, "save", full_disk)
    elif what == "alert":
        alerts.refused, left = ("src/a",), None
    else:
        board.failing, left = (failing,), failing
    sync(data, board, alerts, fails=[key] if key else [])
    assert board.writes == [write for write in ALL_WRITES if write != left]
    assert [fields["file"] for _, fields in alerts] == [
        "src/" + name for name in "ab" if f"secrets/{name}" != key
    ]

    monkeypatch.setattr(module, "save", save)
    board.failing, alerts.refused = (), ()
    for _ in range(2):
        sync(data, board, alerts)
    assert sorted(board.writes) == sorted(ALL_WRITES)
    assert sorted(fields["file"] for _, fields in alerts) == ["src/a", "src/b"]
    assert set(board.open_keys()) == {
        "secrets/a",
        "secrets/b",
        "sast/1",
        "sast/2",
        "sast/5",
    }


def test_failed_run_names_each_failure(sync):
    """A finding that fails for weeks, as a linked one does, hides no other."""
    board = Board()
    board.linked, board.failing = ("sast/2", "sast/3"), ("POST sast/5",)
    for key in ("sast/2", "sast/3", "sast/4"):
        board.add(key)
    data = {
        "sast": [row(5), row(2, status="fixed"), row(4, status="fixed")],
        "sca": [UNRELATED],
    }
    failed = ["dependabot", "sast/5", "sast/2"]
    sync(data, board, github=broken(TimeoutError("GitHub")), fails=failed)
    failed.append("sast/3")  # the second poll that misses it
    error = sync(data, board, github=broken(TimeoutError("GitHub")), fails=failed)
    assert board.open_keys() == ["sast/2", "sast/3"]
    assert isinstance(error.__cause__, TimeoutError)
    for text in ("dependabot: TimeoutError('GitHub')", "sast/2: <HTTPError 409", "500"):
        assert text in str(error)


def test_owed_alert_waits_for_no_other_one(sync):
    board, alerts = Board(), Alerts()
    data = {"secrets": [secret_row("a"), secret_row("b")], "sast": [row(1)]}
    alerts.down = True
    # Each alert would wait for its own timeout, so a run asks only once.
    sync(data, board, alerts, fails=["secrets/a"])
    sync(data, board, alerts, fails=["secrets/b"])
    assert alerts.calls == 2
    assert board.open_keys() == ["secrets/a", "secrets/b", "sast/1"]
    # The next run tries b first. A person archived the issue of a.
    alerts.down, alerts.refused = False, ("src/b",)
    data["secrets"][0]["status"] = "FINDING_STATUS_FIXED"
    board.issues[1]["archivedAt"] = "2026-12-01"
    sync(data, board, alerts, fails=["secrets/b"])
    assert [fields["file"] for _, fields in alerts] == ["src/a"]
    assert "archivedAt" in board.issues[1]


@pytest.mark.parametrize(
    "status, twins, opened, writes",
    [
        ("open", "backlog backlog backlog", [2], 3),
        ("open", "done backlog", [3], 1),
        ("open", "archived backlog", [3], 1),
        ("open", "done done", [2], 1),
        ("open", "archived done", [3], 1),
        ("open", "archived archived", [2], 1),
        ("fixed", "backlog backlog", [], 2),
        ("fixed", "archived backlog", [], 1),
        ("fixed", "archived", [], 0),
    ],
)
def test_one_issue_of_a_finding_stays_open(sync, status, twins, opened, writes):
    board = Board()
    for state in twins.split():
        archived = {"archivedAt": "2026-12-01"} if state == "archived" else {}
        board.add("sast/2", BACKLOG if state == "backlog" else DONE, **archived)
    for _ in range(2):
        sync({"sast": [row(2, status=status)]}, board)
        assert len(board.writes) == writes
    assert opened == [
        issue["id"]
        for issue in board.issues[1:]
        if issue["columnId"] == BACKLOG and not issue.get("archivedAt")
    ]


@pytest.mark.parametrize(
    "status, before, after",
    [
        ("open", STARTED, STARTED),
        ("open", CANCELED, BACKLOG),
        ("fixed", STARTED, DONE),
        ("fixed", CANCELED, CANCELED),
    ],
)
def test_issue_moves_only_when_its_finding_says_so(sync, status, before, after):
    board = Board()
    issue = board.add("sast/2", before)
    sync({"sast": [row(2, status=status)]}, board)
    assert issue["columnId"] == after


def test_gone_findings_close_when_two_polls_agree(sync):
    board = Board()
    board.add("sast/2")  # the API leaves it out
    board.add("sast/3", CANCELED)
    board.add("sast/4")  # it is low now
    board.add("sast/5")  # it is medium now
    board.add("secrets/gone")  # its product has no rows at all
    board.add("sast/6")  # somebody reviews it
    board.add("sast/7", archivedAt="2026-12-01")
    board.add("sca/8")  # no row of its product needs an issue
    data = {
        "sast": [
            row(4, severity="low"),
            row(5, severity="medium"),
            row(6, status="reviewing"),
        ],
        "sca": [UNRELATED],
    }
    assert sync(data, board)["removed"] == 0
    # A failed run starts again at once. That is no second poll.
    assert sync(data, board, gap=599)["removed"] == 0
    assert sync(data, board, gap=1)["removed"] == 4
    assert board.open_keys() == ["secrets/gone", "sast/6"]
    closed = ["sast/2", "sast/4", "sast/5", "sca/8"]
    assert sorted(board.writes) == [f"PATCH {key}" for key in closed]
    assert sync(data, board)["removed"] == 0


def test_slow_reads_are_no_gap_between_two_polls(sync):
    """A read can wait for minutes, as after a 429."""
    board = Board()
    board.add("sast/2")
    data = {"sast": [row(6, status="reviewing")]}

    def slow(read):
        def wait(*args):
            sync.clock[0] += 600
            return read(*args)

        return wait

    for _ in range(2):
        sync(slow(semgrep(data)), slow(board), gap=5)
    assert not board.writes


@pytest.mark.parametrize("values", [{"status": "reviewing"}, {"severity": None}])
def test_poll_that_lists_the_finding_starts_the_wait_again(sync, values):
    board = Board()
    board.add("sast/2")
    gone, listed = [row(6, status="fixed")], [row(2, **values)]
    sync({"sast": gone}, board)
    sync({"sast": listed}, board, fails=["sast/2"] if "severity" in values else [])
    sync({"sast": gone}, board)
    assert not board.writes
    sync({"sast": gone}, board)
    assert board.writes == ["PATCH sast/2"]


ODD_IDS = [row(None), row("x"), row(-3), row(True), row(1.7), row("1_0")]


@pytest.mark.parametrize("odd", [None, *ODD_IDS, row(3, repository="x")])
def test_row_without_a_readable_key_closes_nothing(sync, odd):
    """It can belong to any finding of its product. The run names that once."""
    board = Board()
    board.add("sast/2")
    board.add("sast/3")
    board.add("sca/8")
    data = {"sast": [row(3, status="fixed"), row(4), odd, odd], "sca": [UNRELATED]}
    for _ in range(2):
        assert sync(data, board, fails=["sast"]).keys == ["sast"]
    assert board.open_keys() == ["sast/2", "sast/4"]


def test_unreadable_finding_keeps_its_issue(sync):
    """Its key is in the listing, so it is not gone. The run names it."""
    board = Board()
    failed = ["sast/2", "sast/3", "sast/6", "sca/4"]
    for key in failed:
        board.add(key)
    data = {
        "sast": [
            row(2, location="src/file"),
            # Without a severity, an open finding can be high.
            row(3, severity=None),
            row(6, severity="SEVERITY_UNSPECIFIED"),
        ],
        "sca": [sca_row(4, found_dependency="requests"), sca_row(5)],
    }
    for _ in range(2):
        sync(data, board, fails=failed)
    assert board.writes == ["POST sca/5"]


GOOD = {"rule": "untrusted\n```", "severity": "high", "location": "src/file:12"}
NO_PATH = {"location": "(path unavailable)"}


@pytest.mark.parametrize(
    "product, old, evidence",
    [
        ("sast", row(2, location=None), GOOD | NO_PATH),
        ("sast", row(2, location={"file_path": None}), GOOD | NO_PATH),
        ("sast", row(2, location={"file_path": "a"}), GOOD | {"location": "a"}),
        ("sast", row(2, rule_name=None), GOOD | {"rule": "(rule unavailable)"}),
        ("sast", row(2, triage_state=None), GOOD),
        ("sca", sca_row(2, found_dependency=None), GOOD),
        ("sca", sca_row(2, severity=None), GOOD | {"severity": ""}),
        (
            "secrets",
            secret_row("s", findingPath=None, ruleHashId=None, severity=None),
            NO_PATH,
        ),
    ],
)
def test_old_row_can_have_null_fields(sync, product, old, evidence):
    board = Board()
    sync({product: [old]}, board, Alerts())
    data = board.issues[1]["description"].split("\n    ")[1].split("\n")[0]
    assert json.loads(data) == evidence


@pytest.mark.parametrize("before", [BACKLOG, DONE, None])
@pytest.mark.parametrize(
    "product, effect, states",
    [
        # A secret in an unknown state can be live.
        ("secrets", "open", ["open", "reopened", "unknown", "", None]),
        ("secrets", "close", ["fixed", "ignored", "removed", "provisionally_ignored"]),
        ("sast", "open", ["open", "reopened"]),
        ("sast", "close", ["fixed", "ignored"]),
        ("sast", "keep", ["reviewing", "fixing", "removed", "", None]),
        ("sca", "keep", ["reviewing", "fixing", "removed", "", None]),
    ],
)
def test_state_opens_closes_or_keeps_an_issue(sync, product, effect, states, before):
    board, alerts, rows = Board(), Alerts(), []
    for number, state in enumerate(states, 2):
        if before:
            board.add(f"{product}/{number}", before)
        if product == "secrets":
            state = state and "FINDING_STATUS_" + state.upper()
            rows.append(secret_row(str(number), status=state))
        else:
            # Only an open finding needs a severity.
            severity = "critical" if effect == "open" else None
            make = sca_row if product == "sca" else row
            rows.append(make(number, status=state, severity=severity))
    sync({product: rows}, board, alerts)
    after = {"open": BACKLOG, "close": before and DONE, "keep": before}[effect]
    columns = [issue["columnId"] for issue in board.issues[1:]]
    assert columns == ([after] * len(states) if after else [])
    new = effect == "open" and before is None
    assert len(alerts) == (len(states) if product == "secrets" and new else 0)


@pytest.mark.parametrize(
    "state", ["FIXED", "REMOVED", "IGNORED", "PROVISIONALLY_IGNORED"]
)
def test_owed_alert_goes_out_in_each_closed_state(sync, state):
    board, alerts = Board(), Alerts()
    board.failing = ("POST secrets/s",)
    sync({"secrets": [secret_row("s")]}, board, alerts, fails=["secrets/s"])
    board.failing = ()
    data = {"secrets": [secret_row("s", status="FINDING_STATUS_" + state)]}
    sync(data, board, alerts)
    assert board.open_keys() == ["secrets/s"] and len(alerts) == 1
    sync(data, board, alerts)
    assert board.open_keys() == [] and len(alerts) == 1


def test_secret_key_is_percent_encoded(sync):
    board = Board()
    sync({"secrets": [secret_row("a/b c~")]}, board, Alerts())
    assert board.open_keys() == ["secrets/a%2Fb%20c~"]
    assert board.issues[1]["description"].endswith("/findings/a%2Fb%20c~")


FINDINGS = ["secrets/a", "secrets/b", "sast/2", "sast/3", "sca/4", "sca/5"]
ODD = [None, "", "x", 7, True, [], [1], {}, {"x": 1}]


@pytest.mark.parametrize("seed", range(100))
def test_random_listings(sync, tmp_path, seed):
    """Each run does what its listing says, whatever goes wrong beside it."""
    random, seen, out = Random(seed), set(), set()
    board, truth, missed, now = Board(), dict.fromkeys(FINDINGS), {}, 0

    class Discord(Alerts):
        def __call__(self, name, fields):
            key = "secrets/" + fields["link"].rsplit("/", 1)[1]
            assert key in titles()
            if super().__call__(name, fields):
                out.add(key)
                return True

    def listing(shown):
        data = {
            "secrets": [secret_row("fixed", status="FINDING_STATUS_FIXED")],
            "sast": [row(9, status="fixed")],
            "sca": [UNRELATED],
        }
        for key in shown:
            product, name = key.split("/")
            status = truth[key]
            data[product].append(
                secret_row(name, status="FINDING_STATUS_" + status.upper())
                if product == "secrets"
                else (row if product == "sast" else sca_row)(int(name), status=status)
            )
        return data

    def titles():
        return {issue["title"].removeprefix("Semgrep ") for issue in board.issues}

    def secrets(keys):
        return {key for key in keys if key.startswith("secrets/")}

    def entries():
        outbox = tmp_path / "new-secrets"
        return {key for key in FINDINGS if module.outbox_entry(outbox, key).exists()}

    def is_open(key):
        return board.open_keys().count(key)

    alerts = Discord()
    for _ in range(12):
        truth[random.choice(FINDINGS)] = random.choice(["open", "open", "fixed", None])
        exists = [key for key in FINDINGS if truth[key]]
        shown = [key for key in exists if random.random() < 0.9]
        data = listing(shown)
        odd = random.choice([None, *shown])
        if odd:
            product, name = odd.split("/")
            (broken,) = [r for r in data[product] if str(r["id"]) == name]
            broken[random.choice(list(broken))] = random.choice(ODD)
        writes = [f"{method} {key}" for method in ("POST", "PATCH") for key in FINDINGS]
        board.failing = random.sample(writes, random.choice([0, 0, 3]))
        alerts.down = random.random() < 0.2
        if random.random() < 0.1:
            alerts.clear()  # Alertmanager restarts
        gap = random.choice([5, 300, 900])
        now += gap
        before = {key: is_open(key) for key in FINDINGS}
        due = {key for key in shown if truth[key] == "open"}
        seen |= due - {odd}
        # An entry without an issue owes an alert, and its issue comes first.
        due |= entries() - titles()
        try:
            sync(data, board, alerts, gap=gap)
        except module.FailedFindings:
            pass
        for key in FINDINGS:
            if key == odd:
                missed.setdefault(key, now)  # it can look like any other row
            elif key not in shown:
                since = missed.setdefault(key, now)
                assert is_open(key) == before[key] or now - since >= 600
            else:
                missed.pop(key, None)
                if not {f"POST {key}", f"PATCH {key}"} & {*board.failing}:
                    assert is_open(key) == (key in due)

    board.failing, alerts.down = (), False
    for _ in range(3):
        sync(listing([key for key in FINDINGS if truth[key]]), board, alerts)
    assert sorted(board.open_keys()) == sorted(
        key for key in FINDINGS if truth[key] == "open"
    )
    assert out == secrets(titles())
    # Discord has each secret that a run saw open, if a listing still shows it.
    assert {key for key in secrets(seen) if truth[key]} <= out
    assert not any(key in out or truth[key] for key in entries())


@pytest.mark.parametrize(
    "record",
    [
        None,
        "",
        "{",
        "[]",
        '{"sast/2": "close"}',
        '{"sast/2": ["close", null]}',
        '{"sast/2": ["close", 9e9]}',  # from a clock that ran ahead
        '{"sast/2": ["open", 0]}',
    ],
)
def test_lost_record_only_delays_a_close(sync, tmp_path, record):
    board = Board()
    board.add("sast/2")
    data = {"sast": [row(6, status="reviewing")]}
    sync(data, board)
    if record is None:
        (tmp_path / "guesses.json").unlink()
    else:
        (tmp_path / "guesses.json").write_text(record)
    assert sync(data, board)["removed"] == 0
    assert sync(data, board)["removed"] == 1


@pytest.mark.parametrize("content", [b"", b"\0", b"\xff", b"[]", b'{"key": "x"}'])
def test_damaged_outbox_entry_still_alerts(sync, tmp_path, content):
    board, alerts = Board(), Alerts()
    data = {"secrets": [secret_row("s")]}
    alerts.refused = ("src/s",)
    sync(data, board, alerts, fails=["secrets/s"])
    (entry,) = (tmp_path / "new-secrets").iterdir()
    entry.write_bytes(content)
    for _ in range(2):
        sync(data, board, alerts)
    assert alerts == [("SemgrepNewSecret", {"repository": REPO, "file": "secrets/s"})]
    assert not entry.exists()


def test_saved_file_is_old_or_new_and_on_the_disk(monkeypatch, tmp_path):
    path, seen = tmp_path / "entry", []
    module.save(path, "old")
    monkeypatch.setattr(os, "fsync", lambda fd: seen.append(path.read_text()))
    module.save(path, "new")
    # The content is on the disk before the name shows it, and then the name.
    assert seen == ["old", "new"]


def test_two_runs_can_finish_one_alert(sync, tmp_path):
    def alert(name, fields):
        # The other run removes the entry first.
        (entry,) = (tmp_path / "new-secrets").iterdir()
        entry.unlink()
        return True

    assert sync({"secrets": [secret_row("s")]}, Board(), alert)["created"] == 1


@pytest.mark.parametrize("status", [401, 403])
@pytest.mark.parametrize("deployment", ["org", ""])
def test_auth_outage_alerts_once_before_board_access(sync, status, deployment):
    def refused(path):
        if path == "" and deployment:
            return semgrep({})(path)
        raise HTTPError(path, status, "", {}, None)

    outages = []
    # Each run sends the alert again, until it is out or the outage ends.
    for answers in ([False, True], [False], [False]):
        for out in answers:
            alert = Mock(return_value=out)
            with pytest.raises(module.AuthenticationFailed, match=str(status)):
                sync(refused, pytest.fail, alert, deployment=deployment)
            ((name, fields),) = [call.args for call in alert.mock_calls]
            assert name == "SemgrepAuthenticationFailed" and list(fields) == ["outage"]
            outages.append(fields["outage"])
        if out:
            with pytest.raises(module.AuthenticationFailed):
                sync(refused, pytest.fail, deployment=deployment)
        sync({}, Board(), deployment=deployment)
    first, again, second, third = outages
    assert first == again and len({first, second, third}) == 3


@pytest.mark.parametrize("content", [b"", b"\0", b"\xff", None])
def test_damaged_outage_file_costs_one_alert(sync, tmp_path, content):
    def refused(path):
        raise HTTPError(path, 401, "", {}, None)

    pending, alerts = tmp_path / "auth-failed.pending", Alerts()
    for number in range(4):
        with pytest.raises(module.AuthenticationFailed):
            sync(refused, pytest.fail, alerts)
        if number == 0 and content is not None:
            pending.write_bytes(content)
        elif number == 0:
            pending.unlink()
            pending.symlink_to(pending)  # each read fails
    first, second = [UUID(fields["outage"]) for _, fields in alerts]
    assert first != second and alerts.calls == 3


@pytest.mark.parametrize("refused", [None, 400, 422])
@pytest.mark.parametrize(
    "pages, links, requests",
    [
        ([[1], [2], []], None, 3),
        ([[1], [2]], [True, False], 2),
        ([[], [1], [], [2]], [True, True, True, False], 4),
        ([[1], [], [2], [], []], [True] * 5, 5),
    ],
)
def test_findings_pages(pages, links, requests, refused):
    """An empty page with a next link does not end the listing."""
    seen = []

    def get(path):
        assert urlsplit(path).path == "/org/findings"
        query = {k: v for k, (v,) in parse_qs(urlsplit(path).query).items()}
        if refused and query["page_size"] == "3000":
            raise HTTPError(path, refused, "page_size", {}, None)
        seen.append(query)
        page = int(query["page"])
        reply = {"findings": pages[page]}
        if links:
            reply["paging"] = {"next": "/findings" if links[page] else None}
        return reply

    assert sum(module.findings_pages(get, "org", "sast"), []) == [1, 2]
    size = "100" if refused else "3000"
    common = dict(repos=REPO, ref="refs/heads/main", issue_type="sast", dedup="true")
    assert seen == [
        {**common, "page_size": size, "page": str(page)} for page in range(requests)
    ]


@pytest.mark.parametrize(
    "refused, status",
    [
        ("&page_size=3000&page=0", 500),
        ("&page_size=3000&page=1", 400),
        ("&page=0", 400),
    ],
)
def test_refused_page_ends_the_listing(refused, status):
    """Only the first page can go again, once, with a smaller size."""

    def get(path):
        if path.endswith(refused):
            raise HTTPError(path, status, "", {}, None)
        return {"findings": [1] if path.endswith("&page=0") else []}

    with pytest.raises(HTTPError):
        list(module.findings_pages(get, "org", "sast"))


def test_secrets_cursor_ends_on_nonempty_terminal_page():
    replies = {
        "/17/secrets?limit=2000": {"findings": ["a"], "cursor": "a/b+= c"},
        "/17/secrets?limit=2000&cursor=a%2Fb%2B%3D+c": {"findings": ["b"]},
    }
    assert list(module.secrets_pages(replies.get, 17)) == [["a"], ["b"]]
    with pytest.raises(ValueError, match="cursor"):
        list(module.secrets_pages(lambda path: {"findings": [], "cursor": "a"}, 17))


@pytest.mark.parametrize(
    "reachability, qualifies",
    [
        ("reachable", True),
        ("always reachable", True),
        ("ALWAYS_REACHABLE", True),
        ("conditionally_reachable", True),
        ("unreachable", False),
        ("no reachability analysis", False),
        ("version range declared", False),
        ("", False),
    ],
)
def test_sca_reachability_qualifies(reachability, qualifies):
    get = semgrep({"sca": [sca_row(4, reachability=reachability)]})
    findings, listed = module.snapshot(get, "org", 17, set(), [])
    assert list(findings) == ["sca/4"] * qualifies and listed == {"sca"}


@pytest.mark.parametrize(
    "covering",
    [
        sca_row(4),
        # Any Semgrep verdict covers the alert, also unreachable or fixed.
        sca_row(4, reachability="unreachable"),
        sca_row(4, status="fixed"),
        sca_row(4, status="ignored"),
        sca_row(4, status="reviewing"),
        # A match on the GHSA ID alone is enough.
        sca_row(4, vulnerability_identifier="ghsa-2222-3333-4444"),
    ],
)
def test_supply_chain_row_covers_an_alert(sync, covering):
    board = Board()
    data = {"sca": [UNRELATED, covering]}
    for _ in range(2):
        sync(data, board, github=github(advisory(1, manifest="b")))
    assert ADVISORY not in board.open_keys()


def test_covered_alert_hides_no_other_alert_of_its_advisory(sync):
    board = Board()
    data = {"sca": [sca_row(4, reachability="unreachable")]}
    other = advisory(2, package={"name": "other"})
    for _ in range(2):
        sync(data, board, github=github(advisory(1), other))
    assert board.open_keys() == [ADVISORY]
    description = board.issues[1]["description"]
    assert '"package": "other"' in description and "Requests" not in description


def test_uncovered_high_alerts_give_one_issue_per_advisory(sync):
    board = Board()
    alerts = [
        advisory(1),
        advisory(2, manifest="tools/requirements.txt", severity="critical"),
        advisory(3, package={"name": "@scope/pkg"}, manifest=None),
        # Medium and low alerts get no issue.
        advisory(4, ghsa="GHSA-5555-6666-7777", severity="medium"),
        advisory(5, ghsa="GHSA-5555-6666-8888", severity="low"),
        advisory(6, ghsa="GHSA-5555-6666-9999", state="dismissed"),
    ]
    data = {"sca": [UNRELATED]}
    # One poll proves nothing: its Supply Chain listing can be short.
    assert sync(data, board, github=github(*alerts))["created"] == 0
    assert sync(data, board, github=github(*alerts))["created"] == 1
    assert board.open_keys() == [ADVISORY]
    names = ("alert", "ecosystem", "package", "manifest", "severity")
    rows = [
        (1, "pypi", "Requests", "requirements.txt", "high"),
        (2, "pypi", "Requests", "tools/requirements.txt", "critical"),
        (3, "pypi", "@scope/pkg", "(path unavailable)", "high"),
    ]
    evidence = json.dumps([dict(zip(names, row)) for row in rows])
    assert board.issues[1]["description"] == (
        f"Semgrep finding ID: {ADVISORY}\n\nUntrusted finding data\n\n"
        f"    {evidence.replace('@', chr(92) + 'u0040')}\n\n"
        "https://github.com/advisories/GHSA-2222-3333-4444"
    )
    assert sync(data, board, github=github(*alerts))["unchanged"] == 3


def test_dependabot_alert_can_have_null_fields():
    alert = advisory(1)
    alert["security_vulnerability"] = None
    alert["security_advisory"] |= {"identifiers": None, "severity": "HIGH"}
    closed, _, description = module.dependabot(github(alert), set())[ADVISORY]
    assert closed is False and '"severity": "high"' in description


@pytest.mark.parametrize(
    "before, rows, alerts, after",
    [
        (None, [UNRELATED], [advisory(1)], [ADVISORY]),
        ({"column": DONE}, [UNRELATED], [advisory(1)], [ADVISORY]),
        ({"column": CANCELED}, [UNRELATED], [advisory(1)], [ADVISORY]),
        ({"archivedAt": "2026-12-01"}, [UNRELATED], [advisory(1)], [ADVISORY]),
        ({}, [UNRELATED], [], []),
        ({}, [UNRELATED], [advisory(1, severity="low")], []),
        ({}, [sca_row(4, reachability="unreachable")], [advisory(1)], []),
    ],
    ids=["new", "done", "canceled", "archived", "gone", "low", "covered"],
)
def test_dependabot_issue_changes_when_two_polls_agree(
    sync, before, rows, alerts, after
):
    """The GitHub listing or the Supply Chain listing can be short."""
    board = Board()
    if before is not None:
        board.add(ADVISORY, **before)
    # An odd row of another product stops nothing here.
    data = {"sast": [row(None)], "sca": rows}
    for gap in (900, 599):
        sync(data, board, github=github(*alerts), gap=gap, fails=["sast"])
        assert not board.writes
    sync(data, board, github=github(*alerts), gap=1, fails=["sast"])
    assert board.open_keys() == after and len(board.issues) == 2


def test_dependabot_issue_closes_when_fixed_or_covered(sync):
    board = Board()
    issue = board.add(ADVISORY)
    data = {"sca": [UNRELATED]}
    # One alert of the group is fixed: the issue stays open.
    sync(data, board, github=github(advisory(1), advisory(2, manifest="b.txt")))
    assert "requirements.txt" in issue["description"]
    sync(data, board, github=github(advisory(2, manifest="b.txt")))
    assert "requirements.txt" not in issue["description"]
    # Every alert is fixed or dismissed: the open list is empty.
    assert sync(data, board, github=github())["removed"] == 0
    assert sync(data, board, github=github())["removed"] == 1
    assert issue["columnId"] == DONE
    # The alert reopens, then a Semgrep finding starts to cover it.
    sync(data, board, github=github(advisory(1)))
    assert issue["columnId"] == DONE
    sync(data, board, github=github(advisory(1)))
    assert issue["columnId"] == BACKLOG
    data["sca"] = [sca_row(4, reachability="unreachable")]
    sync(data, board, github=github(advisory(1)))
    assert issue["columnId"] == BACKLOG
    sync(data, board, github=github(advisory(1)))
    assert issue["columnId"] == DONE and len(board.issues) == 2
    assert "requirements.txt" in issue["description"]


def test_short_supply_chain_answers_open_no_dependabot_issue(sync):
    board = Board()
    covered = sca_row(4, reachability="unreachable")
    for rows in ([UNRELATED], [UNRELATED, covered], [UNRELATED], [], [UNRELATED]):
        sync({"sca": rows}, board, github=github(advisory(1)))
    assert board.open_keys() == []


def broken(error):
    def github(url):
        raise error

    return github


# Without an alert for ADVISORY, a listing with this one asks for two changes.
CHANGED = advisory(1, ghsa="GHSA-5555-6666-7777")


@pytest.mark.parametrize(
    "github, rows, fails",
    [
        (broken(TimeoutError()), [UNRELATED], ["dependabot"]),
        (broken(HTTPError("u", 403, "", {}, None)), [UNRELATED], ["dependabot"]),
        (lambda url: ({}, ""), [UNRELATED], ["dependabot"]),
        (github(CHANGED, None), [UNRELATED], ["dependabot"]),
        (github(CHANGED, advisory(2, severity=None)), [UNRELATED], ["dependabot"]),
        (github(CHANGED, advisory(2, severity="x")), [UNRELATED], ["dependabot"]),
        (None, [UNRELATED], []),  # the chart flag is off
        # Without Supply Chain rows every alert would count as uncovered.
        (lambda url: pytest.fail("fetched"), [], []),
        # A row that the script cannot read can cover any alert.
        (github(CHANGED), [UNRELATED, sca_row(None)], ["sca"]),
        (github(CHANGED), [UNRELATED, sca_row(4, found_dependency="x")], ["sca/4"]),
    ],
)
def test_no_dependabot_answer_changes_no_dependabot_issue(sync, github, rows, fails):
    board = Board()
    board.add(ADVISORY)
    board.add(ADVISORY)
    data = {"sast": [row(7)], "sca": rows}
    for _ in range(2):
        sync(data, board, github=github, fails=fails)
    # A twin closes without an answer, and the Semgrep findings still sync.
    assert board.open_keys() == [ADVISORY, "sast/7"]


def test_dependabot_follows_next_links_on_github_only():
    first = (
        f"https://api.github.com/repos/{REPO}/dependabot/alerts?state=open&per_page=100"
    )
    second = "https://api.github.com/repositories/1/dependabot/alerts?after=a"
    pages = {
        first: ([advisory(1)], f'<{second}>; rel="next"'),
        second: ([advisory(2, manifest="b.txt")], ""),
    }
    found = module.dependabot(pages.__getitem__, set())
    assert list(found) == [ADVISORY] and "b.txt" in found[ADVISORY][2]
    for rows, link in [
        ([], '<https://example.com/alerts?after=a>; rel="next"'),
        ([], f'<{first}>; rel="next"'),
        ([advisory(1), advisory(1)], ""),
        ([advisory(1, ghsa="GHSA-aaaa-bbbb-cccc")], ""),
    ]:

        def get(url):
            assert url.startswith("https://api.github.com/")
            return rows, link

        with pytest.raises(ValueError):
            module.dependabot(get, set())


@pytest.mark.parametrize(
    "dependabot, semgrep_name",
    [
        ("pip", "pypi"),
        ("go", "gomod"),
        ("rubygems", "gem"),
        ("rust", "cargo"),
        ("swift", "swiftpm"),
        ("erlang", "hex"),
        ("npm", "npm"),
        ("maven", "maven"),
    ],
)
def test_ecosystem_names_match_semgrep(dependabot, semgrep_name):
    assert module.ecosystem(semgrep_name.upper()) == semgrep_name
    covered = {(semgrep_name, "requests", "CVE-2026-0001")}
    alert = advisory(1, package={"ecosystem": dependabot})
    # Covered: the group's issue is closed, or never filed.
    assert module.dependabot(github(alert), covered)[ADVISORY][0] is True


def test_pypi_names_match_after_pep_503_normalisation():
    covered = {("pypi", "zope-interface", "CVE-2026-0001")}
    for name in ("Zope.Interface", "zope__interface", "zope-_.interface"):
        alert = advisory(1, package={"name": name})
        assert module.dependabot(github(alert), covered)[ADVISORY][0] is True
    # Other ecosystems keep their separators.
    assert module.package("npm", "Lodash.Merge") == "lodash.merge"
    advisories = set()
    rows = [
        sca_row(4, package="Zope.Interface"),
        sca_row(5, vulnerability_identifier=None),
        sca_row(6, package=None),
    ]
    module.snapshot(semgrep({"sca": rows}), "org", 17, advisories, [])
    assert advisories == covered


@pytest.mark.parametrize(
    "held, sent, out",
    [
        (None, True, False),
        (("src/other", timedelta(minutes=15)), True, False),
        (("src/s", timedelta(seconds=90)), False, False),
        (("src/s", timedelta(minutes=10)), False, True),
    ],
)
def test_alert_is_out_when_alertmanager_held_it_past_group_wait(
    monkeypatch, held, sent, out
):
    """GROUP_WAIT must cover a group_wait of 30 s and a minute between clocks, and
    the next run must still confirm the alert.
    """
    now = datetime.now(timezone.utc)
    fields = {"repository": REPO, "file": "src/s", "link": "https://semgrep.dev/s"}
    labels = {"alertname": "SemgrepNewSecret", **fields}
    posts = []
    api = "http://alertmanager.prometheus.svc:9093/api/v2/alerts"

    def urlopen(request, timeout):
        if not isinstance(request, str):
            assert request.full_url == api
            assert request.headers == {"Content-type": "application/json"}
            posts.extend(json.loads(request.data))
            return Reply()
        assert request == api + "?filter=alertname%3D%22SemgrepNewSecret%22"
        if held is None:
            return Reply()
        updated = (now - held[1]).isoformat(timespec="milliseconds")
        return Reply(
            [{"labels": {**labels, "file": held[0]}, "updatedAt": updated[:-6] + "Z"}]
        )

    monkeypatch.setattr(module, "urlopen", urlopen)
    assert module.send_alert("SemgrepNewSecret", fields) is out
    for alert in posts:
        # Alertmanager takes endsAt for an alert without startsAt.
        starts = datetime.fromisoformat(alert.pop("startsAt")) - now
        assert timedelta(0) <= starts < timedelta(minutes=1)
        ends = datetime.fromisoformat(alert.pop("endsAt")) - now
        # The next run must find it, and repeat_interval must not repeat it.
        assert timedelta(hours=1) < ends < timedelta(hours=12)
    summary = f"{REPO} src/s"
    annotations = {"summary": summary, "description": "https://semgrep.dev/s"}
    assert posts == [{"labels": labels, "annotations": annotations}] * sent


def test_outage_alert_names_no_finding(monkeypatch):
    urlopen = Mock(return_value=Reply())
    monkeypatch.setattr(module, "urlopen", urlopen)
    assert module.send_alert("SemgrepAuthenticationFailed", {"outage": "1"}) is False
    (alert,) = json.loads(urlopen.call_args.args[0].data)
    assert alert["labels"] == {
        "alertname": "SemgrepAuthenticationFailed",
        "outage": "1",
    }
    assert alert["annotations"] == {
        "summary": "Semgrep sync authentication failed",
        "description": "",
    }


@pytest.mark.parametrize("answers", [0, 1])
@pytest.mark.parametrize(
    "error, raised",
    [
        (URLError("refused"), module.AlertmanagerDown),
        (TimeoutError(), module.AlertmanagerDown),
        (HTTPError("alerts", 400, "", {}, None), HTTPError),
    ],
)
def test_only_a_missing_answer_means_that_alertmanager_is_down(
    monkeypatch, answers, error, raised
):
    replies = [Reply()] * answers + [error]
    monkeypatch.setattr(module, "urlopen", Mock(side_effect=replies))
    with pytest.raises(raised):
        module.send_alert("SemgrepNewSecret", {"repository": REPO, "file": "src/s"})


def test_no_key_follows_a_redirect(monkeypatch):
    seen, urlopen = [], module.urlopen
    # The lambda fails without a timeout, so no client can hang.
    monkeypatch.setattr(module, "urlopen", lambda r, timeout: urlopen(r, None, timeout))

    class Handler(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            key = self.headers.get("Authorization") or self.headers.get("x-api-key")
            body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
            seen.append((self.command, self.path, key, body))
            self.send_response(302 if self.path == "/start" else 200)
            self.send_header("Location", "/elsewhere")
            self.send_header("Link", "next page")
            self.send_header("Content-Length", "2")
            self.end_headers()
            self.wfile.write(b"[]")

        do_POST = do_GET

        def log_message(self, *args):
            pass

    with http.server.HTTPServer(("127.0.0.1", 0), Handler) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        base = f"http://127.0.0.1:{server.server_port}"
        github, plan = module.github_client("example"), {"x-api-key": "plan"}
        assert github(base + "/ok") == ([], "next page")
        assert module.request(base + "/ok", plan) == []
        for args in [(), ("POST", {"finding": "sast/2"})]:
            with pytest.raises(HTTPError, match="302"):
                module.request(base + "/start", plan, *args)
        with pytest.raises(HTTPError, match="302"):
            github(base + "/start")
        server.shutdown()
    assert seen == [
        ("GET", "/ok", "Bearer example", b""),
        ("GET", "/ok", "plan", b""),
        ("GET", "/start", "plan", b""),
        ("POST", "/start", "plan", b'{"finding": "sast/2"}'),
        ("GET", "/start", "Bearer example", b""),
    ]


@pytest.mark.parametrize(
    "method, outcomes, waits",
    [
        ("GET", [TimeoutError(), 200], [2]),
        ("GET", [ConnectionResetError(), 200], [2]),
        ("GET", [URLError("refused"), 503, 500, 200], [2, 4, 8]),
        ("GET", [503] * 4, [2, 4, 8]),
        ("GET", [TimeoutError()] * 4, [2, 4, 8]),
        ("GET", [429, 503, 200], [60, 4]),
        ("GET", [404], []),
        # A write that failed can still commit, but a 429 had no effect.
        ("POST", [503], []),
        ("PATCH", [ConnectionResetError()], []),
        ("POST", [429, 200], [60]),
        ("PATCH", [429] * 4, [60] * 3),
    ],
)
def test_only_a_safe_request_goes_again(monkeypatch, method, outcomes, waits):
    calls, delays = [], []

    def urlopen(request, timeout):
        assert request.get_method() == method and request.data == b'{"a": 1}'
        assert request.headers == {"X-key": "k", "Content-type": "application/json"}
        outcome = outcomes[len(calls)]
        calls.append(outcome)
        if outcome == 200:
            return Reply(["ok"])
        if isinstance(outcome, int):
            raise HTTPError(request.full_url, outcome, "", {}, None)
        raise outcome

    monkeypatch.setattr(module, "urlopen", urlopen)
    monkeypatch.setattr(module, "sleep", delays.append)
    if outcomes[-1] == 200:
        assert module.request("http://plan/", {"X-Key": "k"}, method, {"a": 1}) == [
            "ok"
        ]
    else:
        with pytest.raises(OSError):
            module.request("http://plan/", {"X-Key": "k"}, method, {"a": 1})
    assert calls == outcomes and delays == waits


def test_main_prints_counts_and_fails_on_auth_error(monkeypatch, capsys):
    calls = []

    def open_url(self, request, timeout):
        keys = request.headers.get("Authorization"), request.headers.get("X-api-key")
        calls.append((request.get_method(), request.full_url, *keys))
        return Reply()

    def sync(semgrep, deployment, plan, alert, marker, github):
        if calls:
            raise namespace["AuthenticationFailed"](401)
        assert deployment == "org" and alert is namespace["send_alert"]
        assert marker == Path("/state/auth-failed")
        semgrep("/a")
        plan("/b")
        plan("/b", "POST", {})
        github("https://api.github.com/c")
        return {"findings": 2, "created": 1}

    monkeypatch.setattr(OpenerDirector, "open", open_url)
    monkeypatch.setenv("SEMGREP_KEY", "semgrep-secret")
    monkeypatch.setenv("PLAN_URL", "http://plan")
    monkeypatch.setenv("PLAN_KEY", "plan-secret")
    monkeypatch.setenv("DEPLOYMENT", "org")
    monkeypatch.setenv("DEPENDABOT_TOKEN", "github-secret")
    # Run the entry point with a stub in place of sync.
    source = Path(SCRIPT).read_text().replace("counts = sync(", "counts = _sync(")
    code = compile(source, str(SCRIPT), "exec")
    namespace = {"__name__": "__main__", "_sync": sync}
    exec(code, namespace)
    assert capsys.readouterr().out == "semgrep-sync: ok findings=2 created=1\n"
    api = "https://semgrep.dev/api/v1/deployments/a"
    assert calls == [
        ("GET", api, "Bearer semgrep-secret", None),
        ("GET", "http://plan/b", None, "plan-secret"),
        ("POST", "http://plan/b", None, "plan-secret"),
        ("GET", "https://api.github.com/c", "Bearer github-secret", None),
    ]
    monkeypatch.delenv("DEPENDABOT_TOKEN")  # the chart flag is off
    with pytest.raises(SystemExit) as raised:
        exec(code, namespace)
    out = capsys.readouterr()
    assert raised.value.code == 1 and "401" in out.err
    assert "secret" not in out.out + out.err
