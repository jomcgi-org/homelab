import json
import os
from pathlib import Path
import runpy
from urllib.parse import parse_qs, urlsplit

import pytest

module = runpy.run_path(
    os.getenv("SYNC_SCRIPT", Path(__file__).parent / "files/semgrep_sync.py")
)


@pytest.fixture
def sync(tmp_path):
    def run(get, deployment, plan, alert=None):
        def api(path):
            if path == "" and deployment:
                return {"deployments": [{"slug": deployment, "id": 17}]}
            return get(path)

        return module["sync"](
            api, deployment, plan, alert or pytest.fail, tmp_path / "auth-failed"
        )

    return run


def row(number, **values):
    return {
        "id": number,
        "ref": "refs/heads/main",
        "repository": {"name": "jomcgi-org/homelab"},
        "location": {"file_path": "src/file", "line": 12},
        "rule_name": "untrusted\n```",
        "status": "open",
        "severity": "high",
        **values,
    }


def secret_row(finding_id, **fields):
    # Wire names from the SecretsService list response, not the Findings API.
    # sdks-io/apimatic-semgrep-python-sdk@aaef3dd9, ProtosSecretsV1SecretsFinding._names.
    return {
        "id": str(finding_id),
        "repository": {"name": "jomcgi-org/homelab"},
        "ref": "refs/heads/main",
        "findingPath": "src/file",
        "ruleHashId": "rule-hash",
        "severity": "SEVERITY_LOW",
        "status": "FINDING_STATUS_OPEN",
        **fields,
    }


class Board:
    def __init__(self):
        self.issues = []
        self.writes = []

    def __call__(self, path, method="GET", body=None):
        if method == "POST":
            assert path == "/projects/INTSEC/factory-semgrep"
            body = {
                **body,
                "title": "Semgrep " + body["finding"],
                "columnId": 1,
                "labelIds": [5],
            }
            self.issues.append({**body, "id": len(self.issues) + 1})
        elif method == "PATCH":
            assert path.endswith("/factory-semgrep")
            assert "finding" in body
            self.issues[int(path.split("/")[2]) - 1].update(body)
        elif path == "/me":
            return {
                "authenticated": True,
                "user": {
                    "username": "intsec-sync",
                    "isAgent": True,
                    "id": "bot",
                },
            }
        elif path == "/projects/INTSEC":
            return {
                "labels": [{"name": "semgrep", "id": 5}],
                "columns": [
                    {"id": 1, "stateType": "backlog"},
                    {"id": 2, "stateType": "completed"},
                ],
            }
        elif path.endswith("/archived"):
            return []
        elif path.endswith("/board"):
            return {"issues": self.issues}
        else:
            return {
                "items": [
                    {
                        "action": "created",
                        "actorUserId": "human"
                        if path.startswith("/issues/1/")
                        else "bot",
                    }
                ]
            }
        self.writes.append((method, path))


def test_mirror(sync):
    board = Board()
    board.issues.append(
        {"id": 1, "description": "Semgrep finding ID: sast/1\n", "labelIds": [5]}
    )
    data = {
        "sast": [row(1), row(2, severity="low"), row(3, ref="refs/pull/7/merge")],
        "sca": [row(4, reachability="reachable"), row(5, reachability="unreachable")],
        "secrets": [
            {"repository": {"name": "example/other"}, "ref": "main"},
            {"repository": {"name": "jomcgi-org/homelab"}, "ref": "feature"},
            secret_row("secret-6"),
        ],
    }

    alerts = []

    def alert(name, fields):
        alerts.append((name, fields))

    def get(path):
        if parse_qs(urlsplit(path).query).get("page", ["0"]) != ["0"]:
            return {"findings": []}
        product = parse_qs(urlsplit(path).query).get("issue_type", ["secrets"])[0]
        if product == "secrets":
            assert urlsplit(path).path == "/17/secrets"
            return {"findings": data[product]}
        assert urlsplit(path).path == "/org/findings"
        params = parse_qs(urlsplit(path).query)
        assert params["dedup"] == ["true"] and params["page_size"] == ["3000"]
        return {"findings": data[product]}

    counts = dict(findings=3, created=3, updated=0, unchanged=0, removed=0)
    assert sync(get, "org", board, alert) == counts
    assert [i["title"] for i in board.issues[1:]] == [
        "Semgrep sast/1",
        "Semgrep sca/4",
        "Semgrep secrets/secret-6",
    ]
    counts.update(created=0, unchanged=3)
    assert sync(get, "org", board, alert) == counts
    assert alerts == [
        (
            "SemgrepNewSecret",
            {
                "repository": "jomcgi-org/homelab",
                "file": "src/file",
                "link": "https://semgrep.dev/orgs/org/findings/secret-6",
            },
        )
    ]
    assert len(board.writes) == 3
    secret_issue = board.issues[-1]
    assert "rule-hash" in secret_issue["description"]
    for status, col in [("FINDING_STATUS_FIXED", 2), ("FINDING_STATUS_OPEN", 1)]:
        data["secrets"][-1]["status"] = status
        counts.update(updated=1, unchanged=2)
        assert sync(get, "org", board, alert) == counts
        assert secret_issue["columnId"] == col
    assert len(alerts) == 1
    data["sast"][0]["location"]["line"] = 42
    sync(get, "org", board, alert)
    issue = board.issues[1]
    assert "src/file:42" in issue["description"]
    assert json.dumps("untrusted\n```") in issue["description"]
    for status, col in [("fixed", 2), ("open", 1), ("ignored", 2), ("open", 1)]:
        data["sast"][0]["status"] = status
        sync(get, "org", board, alert)
        assert issue["columnId"] == col
    assert "title" not in board.issues[0]


def test_main_prints_counts_and_fails_on_auth_error(monkeypatch, capsys):
    calls = []

    def sync(*args):
        calls.append(args)
        if len(calls) > 1:
            raise namespace["AuthenticationFailed"](401)
        return {"findings": 2, "created": 1, "updated": 0, "unchanged": 1}

    monkeypatch.setenv("SEMGREP_KEY", "semgrep-secret")
    monkeypatch.setenv("PLAN_URL", "http://plan")
    monkeypatch.setenv("PLAN_KEY", "plan-secret")
    path = os.getenv("SYNC_SCRIPT", Path(__file__).parent / "files/semgrep_sync.py")
    # Run the entry point with a stub in place of sync.
    source = Path(path).read_text().replace("counts = sync(", "counts = _sync(")
    code = compile(source, str(path), "exec")
    namespace = {"__name__": "__main__", "_sync": sync}
    exec(code, namespace)
    out = capsys.readouterr()
    assert out.out == "semgrep-sync: ok findings=2 created=1 updated=0 unchanged=1\n"
    with pytest.raises(SystemExit) as exit:
        exec(code, namespace)
    assert exit.value.code == 1
    out = capsys.readouterr()
    assert "authentication failed" in out.err and "401" in out.err
    assert "secret" not in out.out + out.err


def test_failure_on_last_product_writes_nothing(sync):
    def get(path):
        if path.startswith("/17/secrets"):
            raise TimeoutError()
        return {
            "findings": [row(1)]
            if parse_qs(urlsplit(path).query)["page"] == ["0"]
            else []
        }

    with pytest.raises(TimeoutError):
        sync(
            get,
            "org",
            lambda *args: pytest.fail("INTSEC accessed before snapshot completed"),
        )


def test_linked_finding_does_not_stop_later_findings(sync):
    from urllib.error import HTTPError

    board = Board()
    # Issue 1 is human-created in the fake feed, so the findings start at 2.
    board.issues.append({"id": 1, "description": "", "labelIds": []})
    data = {"sast": [row(1), row(2)], "sca": [], "secrets": []}

    def get(path):
        if parse_qs(urlsplit(path).query).get("page", ["0"]) != ["0"]:
            return {"findings": []}
        product = parse_qs(urlsplit(path).query).get("issue_type", ["secrets"])[0]
        return {"findings": data[product]}

    sync(get, "org", board)
    real = Board.__call__

    def linked(self, path, method="GET", body=None):
        if method == "PATCH" and body.get("finding") == "sast/1":
            raise HTTPError(path, 409, "Finding has a parent or subtasks", {}, None)
        return real(self, path, method, body)

    Board.__call__ = linked
    try:
        for r in data["sast"]:
            r["status"] = "fixed"
        with pytest.raises(module["DeferredFindings"]) as raised:
            sync(get, "org", board)
    finally:
        Board.__call__ = real
    assert raised.value.keys == ["sast/1"]
    assert board.issues[1]["title"] == "Semgrep sast/1"
    assert board.issues[2]["columnId"] == 2


def test_finding_data_has_no_literal_mention(sync):
    board = Board()
    board.issues.append({"id": 1, "description": "", "labelIds": []})
    data = {"sast": [row(1, rule_name="@joe rule")], "sca": [], "secrets": []}

    def get(path):
        if parse_qs(urlsplit(path).query).get("page", ["0"]) != ["0"]:
            return {"findings": []}
        product = parse_qs(urlsplit(path).query).get("issue_type", ["secrets"])[0]
        return {"findings": data[product]}

    sync(get, "org", board)
    description = board.issues[1]["description"]
    assert "@" not in description
    assert "\\u0040joe rule" in description


@pytest.mark.parametrize("status", [401, 403])
@pytest.mark.parametrize("deployment", ["org", ""])
def test_auth_error_alerts_once_before_board_access(status, deployment, sync):
    from urllib.error import HTTPError

    def get(path):
        if path.startswith("/org/findings"):
            return {
                "findings": [row(1)]
                if parse_qs(urlsplit(path).query)["page"] == ["0"]
                else []
            }
        raise HTTPError(path, status, "", {}, None)

    alerts = []
    for _ in range(2):
        with pytest.raises(module["AuthenticationFailed"], match=str(status)):
            sync(
                get,
                deployment,
                lambda *args: pytest.fail("accessed INTSEC"),
                lambda *args: alerts.append(args),
            )
    assert len(alerts) == 1
    sync(lambda _: {"findings": []}, "org", Board())
    with pytest.raises(module["AuthenticationFailed"]):
        sync(get, deployment, pytest.fail, lambda *args: alerts.append(args))
    assert [name for name, _ in alerts] == ["SemgrepAuthenticationFailed"] * 2
    assert alerts[0][1]["outage"] != alerts[1][1]["outage"]


@pytest.mark.parametrize("reject_large", [False, True])
@pytest.mark.parametrize("with_paging", [False, True])
def test_findings_continue_past_server_capped_pages(reject_large, with_paging):
    from urllib.error import HTTPError

    def get(path):
        params = parse_qs(urlsplit(path).query)
        if params.get("issue_type") != ["sast"]:
            return {"findings": []}
        if reject_large and params["page_size"] == ["3000"]:
            raise HTTPError(path, 400, "page_size", {}, None)
        page = int(params["page"][0])
        payload = {"findings": [row(page + 1)] if page < 2 else []}
        if with_paging:
            assert page <= 1
            payload["paging"] = {"next": "/findings?page=1" if page == 0 else None}
        return payload

    assert list(module["snapshot"](get, "org", 17)) == ["sast/1", "sast/2"]


@pytest.mark.parametrize(
    "reachability, qualifies",
    [
        ("reachable", True),
        ("always reachable", True),
        ("conditionally reachable", True),
        ("ALWAYS_REACHABLE", True),
        ("conditionally_reachable", True),
        ("unreachable", False),
        ("no reachability analysis", False),
        ("version range declared", False),
        ("", False),
    ],
)
def test_sca_reachability_qualifies(reachability, qualifies):
    def get(path):
        if urlsplit(path).path == "/17/secrets":
            return {"findings": []}
        params = parse_qs(urlsplit(path).query)
        if params["issue_type"] != ["sca"] or params["page"] != ["0"]:
            return {"findings": []}
        return {"findings": [row(4, reachability=reachability)]}

    expected = ["sca/4"] if qualifies else []
    assert list(module["snapshot"](get, "org", 17)) == expected


def test_secrets_cursor_ends_on_nonempty_terminal_page():
    calls = []

    def get(path):
        if path.startswith("/org/findings?"):
            return {"findings": []}
        assert urlsplit(path).path == "/17/secrets"
        calls.append(parse_qs(urlsplit(path).query))
        if len(calls) == 1:
            return {"findings": [secret_row(1)], "cursor": "a/b+= c"}
        assert len(calls) == 2
        return {
            "findings": [
                {
                    "id": "2",
                    "ref": "main",
                    "repository": {"name": "jomcgi-org/homelab"},
                    "status": "FINDING_STATUS_OPEN",
                }
            ],
            "cursor": None,
        }

    assert list(module["snapshot"](get, "org", 17)) == ["secrets/1", "secrets/2"]
    assert calls == [{"limit": ["2000"]}, {"limit": ["2000"], "cursor": ["a/b+= c"]}]


def test_new_secret_alerts_once_after_its_issue_exists(sync):
    board = Board()
    board.issues.append({"id": 1, "description": "", "labelIds": []})
    data = {"sast": [], "sca": [], "secrets": [secret_row("secret-6")]}

    def get(path):
        if parse_qs(urlsplit(path).query).get("page", ["0"]) != ["0"]:
            return {"findings": []}
        product = parse_qs(urlsplit(path).query).get("issue_type", ["secrets"])[0]
        return {"findings": data[product]}

    alerts = []
    real = Board.__call__

    def failing_post(self, path, method="GET", body=None):
        if method == "POST":
            raise TimeoutError()
        return real(self, path, method, body)

    def failing_alert(name, fields):
        raise TimeoutError()

    # The issue POST fails: no alert goes out for an issue that does not exist.
    Board.__call__ = failing_post
    try:
        with pytest.raises(TimeoutError):
            sync(get, "org", board, failing_alert)
    finally:
        Board.__call__ = real
    # The POST succeeds and the alert fails: the next poll retries the alert
    # without a second issue.
    with pytest.raises(TimeoutError):
        sync(get, "org", board, failing_alert)
    assert len(board.issues) == 2
    for _ in range(2):
        sync(get, "org", board, lambda name, fields: alerts.append(name))
    assert alerts == ["SemgrepNewSecret"]
    assert len(board.issues) == 2


def test_failing_write_for_another_finding_does_not_hold_an_alert(sync):
    board = Board()
    board.issues.append({"id": 1, "description": "", "labelIds": []})
    data = {
        "sast": [],
        "sca": [],
        "secrets": [secret_row("secret-a"), secret_row("secret-b")],
    }

    def get(path):
        if parse_qs(urlsplit(path).query).get("page", ["0"]) != ["0"]:
            return {"findings": []}
        product = parse_qs(urlsplit(path).query).get("issue_type", ["secrets"])[0]
        return {"findings": data[product]}

    alerts = []
    real = Board.__call__

    def failing_post_for_b(self, path, method="GET", body=None):
        if method == "POST" and body["finding"] == "secrets/secret-b":
            raise TimeoutError()
        return real(self, path, method, body)

    def failing_alert(name, fields):
        raise TimeoutError()

    Board.__call__ = failing_post_for_b
    try:
        # A's issue is created but its alert fails.
        with pytest.raises(TimeoutError):
            sync(get, "org", board, failing_alert)
        assert [i["title"] for i in board.issues[1:]] == ["Semgrep secrets/secret-a"]
        # B's POST keeps failing on every later poll; A's alert still goes
        # out once, before B's write.
        for _ in range(2):
            with pytest.raises(TimeoutError):
                sync(get, "org", board, lambda name, fields: alerts.append(name))
    finally:
        Board.__call__ = real
    assert alerts == ["SemgrepNewSecret"]
    assert len(board.issues) == 2


def test_missing_and_unqualified_findings_close_their_issues(sync):
    board = Board()
    for number, key, column in [
        (1, "sast/1", 1),
        (2, "sast/2", 1),
        (3, "sast/3", 2),
        (4, "sast/4", 1),
        (5, "secrets/gone", 1),
        (6, "sast/6", 1),
    ]:
        board.issues.append(
            {
                "id": number,
                "title": "Semgrep " + key,
                "description": f"Semgrep finding ID: {key}\n",
                "labelIds": [5],
                "columnId": column,
            }
        )
    # Board gives issue 1 a human creator, so the sync does not own it. Point
    # it at an unrelated finding; the sync creates a new issue for sast/1.
    board.issues[0]["description"] = "Semgrep finding ID: sast/9\n"

    def get(path):
        query = parse_qs(urlsplit(path).query)
        if query.get("page", ["0"]) != ["0"]:
            return {"findings": []}
        product = query.get("issue_type", ["secrets"])[0]
        if product == "sast":
            # sast/2 is removed (omitted by the API); sast/4 is now low.
            # sast/6 is under review: still open, so its issue stays open.
            return {
                "findings": [
                    row(1),
                    row(4, severity="low"),
                    row(6, status="reviewing"),
                ]
            }
        return {"findings": []}

    counts = sync(get, "org", board)
    assert counts["removed"] == 2
    columns = {i["id"]: i["columnId"] for i in board.issues}
    # sast/2 and sast/4 close; sast/3 stays done; the secret stays open
    # because the Secrets API returned no rows at all.
    assert columns[2] == 2 and columns[4] == 2
    assert columns[3] == 2 and columns[5] == 1 and columns[6] == 1
    assert counts["created"] == 1  # sast/1 has no owned issue yet
    assert sync(get, "org", board)["removed"] == 0


def alert(number, ghsa="GHSA-2222-3333-4444", **values):
    # Wire names from GET /repos/{owner}/{repo}/dependabot/alerts.
    base = {
        "number": number,
        "state": "open",
        "dependency": {
            "package": {"ecosystem": "pip", "name": "Requests"},
            "manifest_path": "requirements.txt",
        },
        "security_advisory": {
            "ghsa_id": ghsa,
            "severity": "high",
            "identifiers": [
                {"type": "GHSA", "value": ghsa},
                {"type": "CVE", "value": "CVE-2026-0001"},
            ],
        },
        "security_vulnerability": {"severity": "high"},
    }
    for name, value in values.items():
        if name in ("ecosystem", "name"):
            base["dependency"]["package"][name] = value
        elif name == "manifest_path":
            base["dependency"][name] = value
        else:
            base[name] = value
    return base


def sca_row(number, identifier="CVE-2026-0001", **values):
    return row(
        number,
        **{
            "reachability": "reachable",
            "vulnerability_identifier": identifier,
            "found_dependency": {"package": "requests", "ecosystem": "pypi"},
            **values,
        },
    )


def unrelated():
    # A Supply Chain row on another package: it covers no alert here.
    return sca_row(
        9,
        reachability="unreachable",
        found_dependency={"package": "other", "ecosystem": "npm"},
    )


def semgrep_get(data):
    def get(path):
        query = parse_qs(urlsplit(path).query)
        if query.get("page", ["0"]) != ["0"]:
            return {"findings": []}
        return {"findings": data[query.get("issue_type", ["secrets"])[0]]}

    return get


def github_api(alerts):
    calls = []

    def github(url):
        calls.append(url)
        assert url == (
            "https://api.github.com/repos/jomcgi-org/homelab/dependabot/alerts"
            "?state=open&per_page=100"
        )
        if isinstance(alerts, Exception):
            raise alerts
        return list(alerts), ""

    github.calls = calls
    return github


def titles(board):
    return [i.get("title") for i in board.issues[1:]]


@pytest.fixture
def mirror(tmp_path):
    def run(data, board, github):
        def api(path):
            if path == "":
                return {"deployments": [{"slug": "org", "id": 17}]}
            return semgrep_get(data)(path)

        return module["sync"](
            api, "org", board, pytest.fail, tmp_path / "auth-failed", github
        )

    return run


def human_board():
    board = Board()
    # Board gives issue 1 a human creator; the sync owns the rest.
    board.issues.append({"id": 1, "description": "", "labelIds": []})
    return board


@pytest.mark.parametrize(
    "semgrep_row",
    [
        sca_row(4),
        # Any Semgrep verdict covers the alert, also unreachable or fixed.
        sca_row(4, reachability="unreachable"),
        sca_row(4, status="fixed"),
        # A match on the GHSA ID alone is enough.
        sca_row(4, identifier="ghsa-2222-3333-4444"),
    ],
)
def test_semgrep_and_dependabot_pair_gives_one_issue(mirror, semgrep_row):
    board = human_board()
    data = {"sast": [], "sca": [semgrep_row], "secrets": []}
    mirror(data, board, github_api([alert(1, manifest_path="other/uv.lock")]))
    assert not [t for t in titles(board) if t.startswith("Semgrep dependabot/")]
    if semgrep_row["status"] == "open" and semgrep_row["reachability"] == "reachable":
        assert titles(board) == ["Semgrep sca/4"]


def test_unmatched_high_alert_gives_one_issue_per_advisory(mirror):
    board = human_board()
    data = {"sast": [], "sca": [unrelated()], "secrets": []}
    alerts = [
        alert(1),
        alert(2, manifest_path="tools/requirements.txt"),
        alert(3, name="@scope/pkg", ecosystem="npm", manifest_path="package.json"),
        # Medium and low alerts get no issue.
        alert(
            4, ghsa="GHSA-5555-6666-7777", security_vulnerability={"severity": "medium"}
        ),
        alert(
            5, ghsa="GHSA-5555-6666-8888", security_vulnerability={"severity": "low"}
        ),
        alert(6, ghsa="GHSA-5555-6666-9999", state="dismissed"),
    ]
    github = github_api(alerts)
    counts = mirror(data, board, github)
    assert titles(board) == ["Semgrep dependabot/GHSA-2222-3333-4444"]
    assert counts["created"] == 1
    description = board.issues[1]["description"]
    assert description.startswith(
        "Semgrep finding ID: dependabot/GHSA-2222-3333-4444\n"
    )
    for text in ("requirements.txt", "tools/requirements.txt", "package.json"):
        assert json.dumps(text) in description
    assert "@" not in description and "\\u0040scope/pkg" in description
    assert description.endswith("https://github.com/advisories/GHSA-2222-3333-4444")
    # The next poll changes nothing.
    assert mirror(data, board, github)["unchanged"] == 3


def test_dependabot_issue_closes_when_fixed_or_covered(mirror):
    board = human_board()
    data = {"sast": [], "sca": [unrelated()], "secrets": []}
    mirror(data, board, github_api([alert(1), alert(2, manifest_path="b.txt")]))
    issue = board.issues[1]
    assert issue["columnId"] == 1
    # One alert of the group is fixed: the issue stays open.
    mirror(data, board, github_api([alert(2, manifest_path="b.txt")]))
    assert issue["columnId"] == 1
    assert "requirements.txt" not in issue["description"]
    # Every alert is fixed or dismissed: the open list is empty.
    assert mirror(data, board, github_api([]))["removed"] == 1
    assert issue["columnId"] == 2
    # The alert reopens, then a Semgrep finding starts to cover it.
    mirror(data, board, github_api([alert(1)]))
    assert issue["columnId"] == 1
    data["sca"] = [sca_row(4, reachability="unreachable")]
    mirror(data, board, github_api([alert(1)]))
    assert issue["columnId"] == 2
    assert len(board.issues) == 2


@pytest.mark.parametrize(
    "failure",
    [
        TimeoutError(),
        __import__("urllib.error").error.HTTPError("u", 403, "", {}, None),
        ValueError("bad page"),
    ],
)
def test_failed_github_fetch_closes_nothing(mirror, failure):
    board = human_board()
    data = {"sast": [], "sca": [unrelated()], "secrets": []}
    mirror(data, board, github_api([alert(1)]))
    issue = board.issues[1]
    data["sast"] = [row(7)]
    with pytest.raises(module["DependabotFailed"]):
        mirror(data, board, github_api(failure))
    # The Semgrep findings still sync; the Dependabot issue stays open.
    assert titles(board) == ["Semgrep dependabot/GHSA-2222-3333-4444", "Semgrep sast/7"]
    assert issue["columnId"] == 1


def test_flag_off_never_fetches_or_closes_dependabot_issues(mirror):
    board = human_board()
    data = {"sast": [row(7)], "sca": [unrelated()], "secrets": []}
    mirror(data, board, github_api([alert(1)]))
    issue = board.issues[1]
    assert mirror(data, board, None)["removed"] == 0
    assert issue["columnId"] == 1


def test_dependabot_follows_next_links_on_github_only():
    pages = {
        "https://api.github.com/repos/jomcgi-org/homelab/dependabot/alerts?state=open&per_page=100": (
            [alert(1)],
            '<https://api.github.com/repositories/1/dependabot/alerts?after=a>; rel="next"',
        ),
        "https://api.github.com/repositories/1/dependabot/alerts?after=a": (
            [alert(2, manifest_path="b.txt")],
            "",
        ),
    }
    found = module["dependabot"](pages.__getitem__, set())
    assert list(found) == ["dependabot/GHSA-2222-3333-4444"]
    assert "b.txt" in found["dependabot/GHSA-2222-3333-4444"][2]
    for link in (
        '<https://example.com/alerts?after=a>; rel="next"',
        '<https://api.github.com/repos/jomcgi-org/homelab/dependabot/alerts?state=open&per_page=100>; rel="next"',
    ):
        with pytest.raises(ValueError):
            module["dependabot"](lambda url: ([], link), set())
    with pytest.raises(ValueError):
        module["dependabot"](
            lambda url: ([alert(1, ghsa="GHSA-aaaa-bbbb-cccc")], ""), set()
        )


@pytest.mark.parametrize(
    "dependabot, semgrep",
    [
        ("pip", "pypi"),
        ("go", "gomod"),
        ("rubygems", "gem"),
        ("rust", "cargo"),
        ("swift", "swiftpm"),
        ("erlang", "hex"),
        ("npm", "npm"),
        ("maven", "maven"),
        ("composer", "composer"),
        ("nuget", "nuget"),
        ("pub", "pub"),
    ],
)
def test_ecosystem_names_match_semgrep(dependabot, semgrep):
    assert module["ecosystem"](dependabot) == semgrep
    assert module["ecosystem"](semgrep) == semgrep
    covered = {(semgrep, "requests", "CVE-2026-0001")}
    found = module["dependabot"](
        lambda url: ([alert(1, ecosystem=dependabot)], ""), covered
    )
    # Covered: the group's issue is closed, or never filed.
    assert found["dependabot/GHSA-2222-3333-4444"][0] is True


def test_empty_supply_chain_answer_skips_dependabot(mirror):
    board = human_board()
    data = {"sast": [], "sca": [unrelated()], "secrets": []}
    mirror(data, board, github_api([alert(1)]))
    issue = board.issues[1]
    # Supply Chain returns no rows: no alert counts as unmatched, and the
    # Dependabot issue neither closes nor gets a twin.
    data["sca"] = []
    github = github_api([alert(1), alert(2, ghsa="GHSA-5555-6666-7777")])
    assert mirror(data, board, github)["removed"] == 0
    assert github.calls == []
    assert issue["columnId"] == 1 and len(board.issues) == 2


def test_pypi_names_match_after_pep_503_normalisation():
    covered = {("pypi", "zope-interface", "CVE-2026-0001")}
    for name in ("Zope.Interface", "zope__interface", "zope-_.interface"):
        found = module["dependabot"](
            lambda url: ([alert(1, ecosystem="pip", name=name)], ""), covered
        )
        assert found["dependabot/GHSA-2222-3333-4444"][0] is True
    assert module["package"]("pypi", "Zope_.Interface") == "zope-interface"
    # Other ecosystems keep their separators.
    assert module["package"]("npm", "Lodash.Merge") == "lodash.merge"
    advisories = set()
    data = {
        "sast": [],
        "sca": [
            sca_row(
                4, found_dependency={"package": "Zope.Interface", "ecosystem": "pypi"}
            )
        ],
        "secrets": [],
    }
    module["snapshot"](semgrep_get(data), "org", 17, advisories)
    assert advisories == {("pypi", "zope-interface", "CVE-2026-0001")}


def test_github_client_refuses_redirects():
    import http.server
    import threading

    seen = []

    class Handler(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            seen.append((self.path, self.headers.get("Authorization")))
            if self.path == "/start":
                self.send_response(302)
                self.send_header("Location", "/elsewhere")
                self.end_headers()
                return
            body = b"[]"
            self.send_response(200)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, *args):
            pass

    server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    try:
        github = module["github_client"]("example")
        base = f"http://127.0.0.1:{server.server_port}"
        assert github(base + "/ok") == ([], "")
        with pytest.raises(module["HTTPError"]) as raised:
            github(base + "/start")
        assert raised.value.code == 302
    finally:
        server.shutdown()
        server.server_close()
    assert [path for path, _ in seen] == ["/ok", "/start"]
    assert seen[0][1] == "Bearer example"


@pytest.mark.parametrize(
    "method,outcomes,waits",
    [
        ("GET", ["timeout", 200], [2]),
        ("GET", ["disconnect", 200], [2]),
        ("GET", [503, 502, 500, 200], [2, 4, 8]),
        ("GET", [503] * 4, [2, 4, 8]),
        ("GET", [429], []),
        ("POST", [503], []),
        ("PATCH", ["disconnect"], []),
        ("PUT", ["timeout"], []),
        ("DELETE", [500], []),
    ],
)
def test_request_retries(monkeypatch, method, outcomes, waits):
    from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
    from threading import Event, Thread
    from urllib.error import HTTPError
    from urllib.request import urlopen

    calls = []
    delays = []
    finished = Event()

    class Handler(BaseHTTPRequestHandler):
        def handle_request(self):
            outcome = outcomes[len(calls)]
            calls.append(self.command)
            if outcome == "disconnect":
                return
            if outcome == "timeout":
                self.send_response(200)
                self.end_headers()
                finished.wait(5)
                return
            self.send_response(outcome)
            self.end_headers()
            self.wfile.write(b"{}")

        do_GET = do_POST = do_PATCH = do_PUT = do_DELETE = handle_request

    request = module["request"]
    monkeypatch.setitem(request.__globals__, "sleep", delays.append)
    monkeypatch.setitem(
        request.__globals__, "urlopen", lambda req, timeout: urlopen(req, timeout=0.3)
    )
    with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
        thread = Thread(target=server.serve_forever, kwargs={"poll_interval": 0.01})
        thread.start()
        try:
            url = f"http://127.0.0.1:{server.server_port}/"
            if outcomes[-1] == 200:
                assert request(url, {}, method) == {}
            elif isinstance(outcomes[-1], int):
                with pytest.raises(HTTPError) as exc:
                    request(url, {}, method)
                assert exc.value.code == outcomes[-1]
            else:
                with pytest.raises((ConnectionError, TimeoutError)):
                    request(url, {}, method)
            assert calls == [method] * len(outcomes)
            assert delays == waits
        finally:
            finished.set()
            server.shutdown()
            thread.join()
