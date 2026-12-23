"""The itsaplan client: what one filing sends, and how columns map to states."""

import json

import httpx
import pytest

from grimoire import itsaplan

PROJECT = {
    "project": {"id": 7, "key": "HOME"},
    "columns": [
        {"id": 9, "name": "Icebox", "stateType": "backlog", "position": 3},
        {"id": 2, "name": "Todo", "stateType": "unstarted", "position": 0},
        {"id": 1, "name": "Backlog", "stateType": "backlog", "position": 1},
        {"id": 4, "name": "Done", "stateType": "completed", "position": 4},
        {"id": 5, "name": "Canceled", "stateType": "canceled", "position": 5},
    ],
    "labels": [
        {"id": 31, "name": "Grimoire"},
        {"id": 32, "name": "feedback"},
        {"id": 33, "name": "Factory"},
    ],
}


@pytest.fixture
def api(monkeypatch):
    """A fake itsaplan api: set `issues` and `created`, read `requests`."""
    monkeypatch.setenv("ITSAPLAN_URL", "http://itsaplan.test")
    monkeypatch.setenv("ITSAPLAN_KEY", "k-grimoire")
    monkeypatch.delenv("ITSAPLAN_KEY_FILE", raising=False)
    monkeypatch.delenv("GRIMOIRE_FEEDBACK_PROJECT", raising=False)
    monkeypatch.delenv("ITSAPLAN_WEB_URL", raising=False)
    state = {
        "requests": [],
        "status": 200,
        "project": PROJECT,
        "issues": {},
        "created": {"id": 2481, "identifier": "HOME-1860"},
    }

    def handle(request: httpx.Request) -> httpx.Response:
        assert request.headers["x-api-key"] == "k-grimoire"
        body = json.loads(request.content) if request.content else None
        state["requests"].append((request.method, request.url.path, body))
        if request.url.path == "/projects/HOME":
            return httpx.Response(state["status"], json=state["project"])
        if request.method == "POST" and request.url.path == "/projects/HOME/issues":
            return httpx.Response(201, json=state["created"])
        if request.url.path.startswith("/issues/"):
            issue = state["issues"].get(int(request.url.path.rsplit("/", 1)[1]))
            if issue is None:
                return httpx.Response(404, json={"error": "not found"})
            if issue == "forbidden":
                return httpx.Response(403, json={"columnId": 4})
            if issue == "slow":
                raise httpx.ReadTimeout("slow")
            return httpx.Response(200, json=issue)
        return httpx.Response(500)

    real = itsaplan._client

    def client():
        value = real()
        value._transport = httpx.MockTransport(handle)
        return value

    monkeypatch.setattr(itsaplan, "_client", client)
    return state


def test_create_sends_only_the_title_body_labels_and_backlog_column(api):
    issue = itsaplan.create_issue(
        "Dark mode", "Body.\n\nFooter.", ["grimoire", "feedback"]
    )
    assert issue == itsaplan.TrackerIssue(id=2481, number=1860, key="HOME-1860")
    assert api["requests"][-1] == (
        "POST",
        "/projects/HOME/issues",
        {
            "title": "Dark mode",
            "description": "Body.\n\nFooter.",
            "columnId": 1,
            "labelIds": [31, 32],
        },
    )


def test_a_missing_label_stops_the_filing(api):
    api["project"] = {**PROJECT, "labels": [{"id": 31, "name": "Grimoire"}]}
    with pytest.raises(ValueError, match="feedback"):
        itsaplan.create_issue("T", "B", ["grimoire", "feedback"])
    assert all(method == "GET" for method, _path, _body in api["requests"])


def test_another_project_is_refused(api):
    api["project"] = {**PROJECT, "project": {"id": 8, "key": "INTSEC"}}
    with pytest.raises(ValueError):
        itsaplan.create_issue("T", "B", ["grimoire"])


@pytest.mark.parametrize(
    "created",
    [
        {"id": 2481},
        {"identifier": "HOME-1860"},
        {"id": 0, "identifier": "HOME-1"},
        {"id": 2481, "identifier": "HOME-0"},
        {"id": 2481, "identifier": "HOME-1860x"},
        {"id": 2481, "identifier": "INTSEC-1"},
        {"id": 2481, "identifier": 1860},
        [],
    ],
)
def test_an_unexpected_create_response_is_an_error(api, created):
    api["created"] = created
    with pytest.raises(ValueError):
        itsaplan.create_issue("T", "B", ["grimoire"])


@pytest.mark.parametrize(
    "project",
    [
        [],
        {**PROJECT, "project": None},
        {key: value for key, value in PROJECT.items() if key != "columns"},
        {**PROJECT, "columns": [{"id": 1, "name": "Backlog", "position": 1}]},
        {**PROJECT, "columns": [{"id": [1], "stateType": "backlog", "position": 1}]},
    ],
)
def test_a_project_in_another_shape_is_a_value_error(api, project):
    """The callers handle a ValueError. Another error was a 500 on /roadmap."""
    api["project"] = project
    with pytest.raises(ValueError):
        itsaplan.create_issue("T", "B", ["grimoire"])
    with pytest.raises(ValueError):
        itsaplan.issue_states([1])
    assert {method for method, _path, _body in api["requests"]} == {"GET"}


@pytest.mark.parametrize(
    "change",
    [
        {"labels": None},
        {"labels": [*PROJECT["labels"], {"id": 34}]},
        {"labels": [{"name": "Grimoire"}]},
        {"labels": [{"id": [31], "name": "Grimoire"}]},
        {
            "columns": [
                {"id": 4, "stateType": "completed"},
                {"id": 1, "stateType": "backlog", "position": "a0"},
            ]
        },
    ],
)
def test_only_a_filing_needs_the_labels_and_the_column_order(api, change):
    api["project"] = {**PROJECT, **change}
    api["issues"] = {1: {"id": 1, "columnId": 4}}
    assert itsaplan.issue_states([1]) == {1: "completed"}
    with pytest.raises(ValueError):
        itsaplan.create_issue("T", "B", ["grimoire"])
    assert {method for method, _path, _body in api["requests"]} == {"GET"}


def test_a_backlog_column_without_a_position_comes_first(api):
    columns = [
        {"id": 1, "stateType": "backlog", "position": 1},
        {"id": 9, "stateType": "backlog", "position": None},
        {"id": 8, "stateType": "backlog"},
    ]
    api["project"] = {**PROJECT, "columns": columns}
    itsaplan.create_issue("T", "B", ["grimoire"])
    assert api["requests"][-1][2]["columnId"] == 9


@pytest.mark.parametrize(
    "names,found", [(["Grimoire", "grimoire"], 32), (["Grimoire", "GRIMOIRE"], None)]
)
def test_a_label_matches_exactly_or_without_doubt(api, names, found):
    labels = [{"id": 31 + i, "name": name} for i, name in enumerate(names)]
    api["project"] = {**PROJECT, "labels": labels}
    if found is None:
        with pytest.raises(ValueError, match="ambiguous"):
            itsaplan.create_issue("T", "B", ["grimoire"])
    else:
        itsaplan.create_issue("T", "B", ["grimoire"])
        assert api["requests"][-1][2]["labelIds"] == [found]


def test_a_refused_project_read_is_an_error(api):
    api["status"] = 500
    with pytest.raises(httpx.HTTPStatusError):
        itsaplan.issue_states([1])


def test_a_project_without_a_backlog_is_refused(api):
    api["project"] = {**PROJECT, "columns": []}
    with pytest.raises(ValueError, match="backlog"):
        itsaplan.create_issue("T", "B", ["grimoire"])


def test_states_follow_the_column(api):
    api["issues"] = {
        1: {"id": 1, "columnId": 4},
        2: {"id": 2, "columnId": 5},
        3: {"id": 3, "columnId": 2},
    }
    assert itsaplan.issue_states([1, 2, 3, 4]) == {
        1: "completed",
        2: "not_planned",
        3: "open",
    }


def test_one_unreadable_issue_does_not_drop_the_others(api):
    # 2 is refused (403), 4 is gone (404).
    api["issues"] = {
        1: {"id": 1, "columnId": 4},
        2: "forbidden",
        3: {"id": 3, "columnId": 5},
    }
    assert itsaplan.issue_states([1, 2, 4, 3]) == {1: "completed", 3: "not_planned"}


def test_a_timeout_keeps_what_was_read(api):
    api["issues"] = {1: {"id": 1, "columnId": 4}, 2: "slow"}
    assert itsaplan.issue_states([1, 2, 1]) == {1: "completed"}
    assert len(api["requests"]) == 3


def test_an_issue_in_another_shape_keeps_its_stored_state(api):
    api["issues"] = {
        1: [],
        2: {"id": 2},
        3: {"id": 3, "columnId": [4]},
        4: {"id": 4, "columnId": 4},
    }
    assert itsaplan.issue_states([1, 2, 3, 4]) == {4: "completed"}


def test_the_time_budget_stops_the_reads(api, monkeypatch):
    api["issues"] = {1: {"id": 1, "columnId": 4}, 2: {"id": 2, "columnId": 4}}
    monkeypatch.setattr(itsaplan, "REFRESH_BUDGET", -1.0)
    assert itsaplan.issue_states([1, 2]) == {}


def test_no_ids_make_no_call(api):
    assert itsaplan.issue_states([]) == {}
    assert api["requests"] == []


def test_unconfigured_client_is_an_error(monkeypatch):
    monkeypatch.setenv("ITSAPLAN_URL", "http://itsaplan.test")
    monkeypatch.delenv("ITSAPLAN_KEY", raising=False)
    monkeypatch.delenv("ITSAPLAN_KEY_FILE", raising=False)
    with pytest.raises(ValueError):
        itsaplan.create_issue("T", "B", ["grimoire"])


def test_the_key_file_is_read_on_each_call(monkeypatch, tmp_path):
    # The Secret is mounted, so a rotated key applies without a restart. An
    # empty or missing file (before the bootstrap writes it) is no key.
    key = tmp_path / "apiKey"
    monkeypatch.setenv("ITSAPLAN_KEY_FILE", str(key))
    monkeypatch.setenv("ITSAPLAN_KEY", "ignored")
    assert itsaplan._key() == ""
    key.write_text("k-one\n")
    assert itsaplan._key() == "k-one"
    key.write_text("k-two")
    assert itsaplan._key() == "k-two"


def test_issue_url(monkeypatch):
    monkeypatch.delenv("ITSAPLAN_WEB_URL", raising=False)
    monkeypatch.delenv("GRIMOIRE_FEEDBACK_PROJECT", raising=False)
    assert (
        itsaplan.issue_url(1860)
        == "https://factory-plan.jomcgi.dev/factory/issue/HOME-1860"
    )
