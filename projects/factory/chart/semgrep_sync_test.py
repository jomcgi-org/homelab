"""What one run of files/semgrep_sync.py reads, writes and sends.

semgrep_sync_replay_test.py covers crashes, overlapping runs and lost alerts.
"""

import http.server
import json
import os
import threading
from datetime import datetime, timedelta, timezone
from pathlib import Path
from unittest.mock import Mock
from urllib.error import HTTPError, URLError
from urllib.parse import parse_qs, urlsplit

import pytest

from projects.factory.chart.semgrep_sync_world import SCRIPT, Reply, load

module = load()
REPO = "jomcgi-org/homelab"
ADVISORY = "dependabot/GHSA-2222-3333-4444"
BACKLOG, DONE, CANCELED, STARTED = 1, 2, 3, 4


class Board:
    """The tracker. A person made issue 1, so the sync does not own it."""

    def __init__(self):
        self.user = {"username": "intsec-sync", "isAgent": True, "id": "bot"}
        self.issues, self.writes = [], []
        self.failing, self.linked = None, ()
        self.add("sast/1")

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
            if write == self.failing:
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
            states = enumerate(["backlog", "completed", "canceled", "started"], 1)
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
            creator = "human" if path.startswith("/issues/1/") else "bot"
            return {"items": [{"action": "created", "actorUserId": creator}]}


class Alerts(list):
    """Alertmanager. An alert that it already holds went out."""

    refused, down, calls = (), False, 0

    def __call__(self, name, fields):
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


@pytest.mark.parametrize("product", ["secrets", "sast", "sca"])
@pytest.mark.parametrize("reply", [TimeoutError(), None, "twice"])
def test_unreadable_listing_writes_nothing(sync, product, reply):
    good = {"secrets": [secret_row("s")], "sast": [row(1)], "sca": [sca_row(1)]}

    def get(path):
        if f"/{product}?" not in path and f"issue_type={product}&" not in path:
            return semgrep(good)(path)
        if isinstance(reply, Exception):
            raise reply
        return {"findings": reply and good[product] * 2}

    with pytest.raises((TimeoutError, ValueError)):
        sync(get, pytest.fail)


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
        board.failing = left = failing
    sync(data, board, alerts, fails=[key] if key else [])
    assert board.writes == [write for write in ALL_WRITES if write != left]
    assert [fields["file"] for _, fields in alerts] == [
        "src/" + name for name in "ab" if f"secrets/{name}" != key
    ]

    monkeypatch.setattr(module, "save", save)
    board.failing, alerts.refused = None, ()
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
    board.linked, board.failing = ("sast/2", "sast/3"), "POST sast/5"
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
    board.add("secrets/gone")  # its product has no rows at all
    board.add("sast/6")  # somebody reviews it
    board.add("sast/7", archivedAt="2026-12-01")
    data = {"sast": [row(4, severity="low"), row(6, status="reviewing")]}
    assert sync(data, board)["removed"] == 0
    # A failed run starts again at once. That is no second poll.
    assert sync(data, board, gap=599)["removed"] == 0
    assert sync(data, board, gap=1)["removed"] == 2
    assert board.open_keys() == ["secrets/gone", "sast/6"]
    assert sorted(board.writes) == ["PATCH sast/2", "PATCH sast/4"]
    assert sync(data, board)["removed"] == 0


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
    for _ in range(2):
        for out in (False, True):  # each run sends it again until it is out
            alert = Mock(return_value=out)
            with pytest.raises(module.AuthenticationFailed, match=str(status)):
                sync(refused, pytest.fail, alert, deployment=deployment)
            outages.append(alert.mock_calls)
        with pytest.raises(module.AuthenticationFailed):
            sync(refused, pytest.fail, deployment=deployment)
        sync({}, Board(), deployment=deployment)
    ((name, fields),) = [call.args for call in outages[0]]
    assert name == "SemgrepAuthenticationFailed" and list(fields) == ["outage"]
    assert outages[0] == outages[1] != outages[2] == outages[3]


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
    assert list(module.snapshot(get, "org", 17)) == ["sca/4"] * qualifies


@pytest.mark.parametrize(
    "covering",
    [
        sca_row(4),
        # Any Semgrep verdict covers the alert, also unreachable or fixed.
        sca_row(4, reachability="unreachable"),
        sca_row(4, status="fixed"),
        # A match on the GHSA ID alone is enough.
        sca_row(4, vulnerability_identifier="ghsa-2222-3333-4444"),
    ],
)
def test_supply_chain_row_covers_an_alert(sync, covering):
    board = Board()
    for _ in range(2):
        sync({"sca": [covering]}, board, github=github(advisory(1, manifest="b")))
    assert ADVISORY not in board.open_keys()


def test_uncovered_high_alerts_give_one_issue_per_advisory(sync):
    board = Board()
    alerts = [
        advisory(1),
        advisory(2, manifest="tools/requirements.txt"),
        advisory(3, package={"name": "@scope/pkg"}, manifest="package.json"),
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
    description = board.issues[1]["description"]
    assert description.startswith(f"Semgrep finding ID: {ADVISORY}\n")
    for text in ("requirements.txt", "tools/requirements.txt", "package.json"):
        assert json.dumps(text) in description
    assert "@" not in description and "\\u0040scope/pkg" in description
    assert description.endswith("https://github.com/advisories/GHSA-2222-3333-4444")
    assert sync(data, board, github=github(*alerts))["unchanged"] == 3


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
    assert issue["columnId"] == DONE and len(board.issues) == 2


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


@pytest.mark.parametrize(
    "github, rows, fails",
    [
        (broken(TimeoutError()), [UNRELATED], ["dependabot"]),
        (broken(HTTPError("u", 403, "", {}, None)), [UNRELATED], ["dependabot"]),
        (lambda url: ("no list", ""), [UNRELATED], ["dependabot"]),
        (None, [UNRELATED], []),  # the chart flag is off
        # Without Supply Chain rows every alert would count as uncovered.
        (lambda url: pytest.fail("fetched"), [], []),
    ],
)
def test_no_dependabot_answer_changes_no_dependabot_issue(sync, github, rows, fails):
    board = Board()
    board.add(ADVISORY)
    data = {"sast": [row(7)], "sca": rows}
    for _ in range(2):
        sync(data, board, github=github, fails=fails)
    # The Semgrep findings still sync.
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
        with pytest.raises(ValueError):
            module.dependabot(lambda url: (rows, link), set())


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
    assert module.ecosystem(semgrep_name) == semgrep_name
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
    get = semgrep({"sca": [sca_row(4, package="Zope.Interface")]})
    module.snapshot(get, "org", 17, advisories)
    assert advisories == covered


@pytest.mark.parametrize(
    "held, sent, out",
    [
        (None, True, False),
        (("src/other", timedelta(minutes=15)), True, False),
        (("src/s", timedelta(seconds=45)), False, False),  # it can still get lost
        (("src/s", timedelta(minutes=15)), False, True),
    ],
)
def test_alert_is_out_when_alertmanager_held_it_past_group_wait(
    monkeypatch, held, sent, out
):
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


def test_github_client_refuses_redirects():
    seen = []

    class Handler(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            seen.append((self.path, self.headers.get("Authorization")))
            self.send_response(302 if self.path == "/start" else 200)
            self.send_header("Location", "/elsewhere")
            self.send_header("Content-Length", "2")
            self.end_headers()
            self.wfile.write(b"[]")

        def log_message(self, *args):
            pass

    with http.server.HTTPServer(("127.0.0.1", 0), Handler) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        base = f"http://127.0.0.1:{server.server_port}"
        client = module.github_client("example")
        assert client(base + "/ok") == ([], "")
        with pytest.raises(HTTPError) as raised:
            client(base + "/start")
        server.shutdown()
    assert raised.value.code == 302
    assert seen == [("/ok", "Bearer example"), ("/start", "Bearer example")]


@pytest.mark.parametrize(
    "method, outcomes, waits",
    [
        ("GET", [TimeoutError(), 200], [2]),
        ("GET", [ConnectionResetError(), 200], [2]),
        ("GET", [URLError("refused"), 503, 500, 200], [2, 4, 8]),
        ("GET", [503] * 4, [2, 4, 8]),
        ("GET", [429], []),
        ("GET", [404], []),
        ("POST", [503], []),
        ("PATCH", [ConnectionResetError()], []),
    ],
)
def test_only_reads_are_retried(monkeypatch, method, outcomes, waits):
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

    def sync(*args):
        calls.append(args)
        if len(calls) > 1:
            raise namespace["AuthenticationFailed"](401)
        return {"findings": 2, "created": 1}

    monkeypatch.setenv("SEMGREP_KEY", "semgrep-secret")
    monkeypatch.setenv("PLAN_URL", "http://plan")
    monkeypatch.setenv("PLAN_KEY", "plan-secret")
    # Run the entry point with a stub in place of sync.
    source = Path(SCRIPT).read_text().replace("counts = sync(", "counts = _sync(")
    code = compile(source, str(SCRIPT), "exec")
    namespace = {"__name__": "__main__", "_sync": sync}
    exec(code, namespace)
    assert capsys.readouterr().out == "semgrep-sync: ok findings=2 created=1\n"
    with pytest.raises(SystemExit) as raised:
        exec(code, namespace)
    out = capsys.readouterr()
    assert raised.value.code == 1 and "401" in out.err
    assert "secret" not in out.out + out.err
