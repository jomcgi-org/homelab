"""Snapshot conformance, independent of the browser's schema interpreter."""

import hashlib
import json
from pathlib import Path

import pytest
from jsonschema import Draft7Validator

ROOT = Path(__file__).resolve().parent
FIXTURES = ROOT / "fixtures"
EXPERIMENTS = json.loads((ROOT / "schema/v1/experiments.schema.json").read_text())
SCHEMA = json.loads((ROOT / "schema/v1/snapshot.schema.json").read_text())
MANIFEST = json.loads((FIXTURES / "manifest.json").read_text())
VALIDATOR = Draft7Validator(SCHEMA)


def read(path):
    return json.loads((FIXTURES / path).read_text())


def validator(kind):
    return Draft7Validator({**SCHEMA, "oneOf": [{"$ref": f"#/definitions/{kind}"}]})


def test_schema_is_valid():
    Draft7Validator.check_schema(SCHEMA)
    Draft7Validator.check_schema(EXPERIMENTS)


@pytest.mark.parametrize("path", sorted(FIXTURES.rglob("*.json")))
def test_every_fixture_validates(path):
    validation = (
        Draft7Validator(EXPERIMENTS) if path.name == "experiments.json" else VALIDATOR
    )
    validation.validate(json.loads(path.read_text()))


def test_manifest_lists_every_object_with_the_right_identity_and_hash():
    references = [(MANIFEST["story"], "story", None)]
    for kind in ("goal", "issue", "session"):
        references.extend(
            (path, kind, identifier)
            for identifier, path in MANIFEST[f"{kind}s"].items()
        )
    paths = {path for path, _, _ in references}
    assert paths == {
        str(path.relative_to(FIXTURES))
        for path in (FIXTURES / "objects").glob("*.json")
    }
    assert len(paths) == len(references)
    for path, kind, identifier in references:
        raw = (FIXTURES / path).read_bytes()
        assert path == f"objects/{hashlib.sha256(raw).hexdigest()}.json"
        obj = json.loads(raw)
        validator(kind).validate(obj)
        if identifier is not None:
            assert obj["key" if kind == "issue" else "id"] == identifier


def test_typed_cross_links_resolve():
    story = read(MANIFEST["story"])
    for summary in story["goals"]:
        assert summary["goalId"] in MANIFEST["goals"]
    for summary in story["workInProgress"] + story["recentlyShipped"]:
        issue = read(MANIFEST["issues"][summary["issueKey"]])
        assert summary["goalId"] == issue["goalId"]
    for identifier, path in MANIFEST["goals"].items():
        for key in read(path)["issueKeys"]:
            assert read(MANIFEST["issues"][key])["goalId"] == identifier
    for path in MANIFEST["issues"].values():
        issue = read(path)
        assert issue["key"] in read(MANIFEST["goals"][issue["goalId"]])["issueKeys"]
        for event in issue["timeline"]:
            if event["kind"] == "session":
                session = read(MANIFEST["sessions"][event["sessionId"]])
                assert session["issueKey"] == issue["key"]
                assert event["turn"] in {turn["number"] for turn in session["turns"]}
    for path in MANIFEST["sessions"].values():
        session = read(path)
        issue = read(MANIFEST["issues"][session["issueKey"]])
        assert session["goalId"] == issue["goalId"]


def test_fixtures_cover_required_cases():
    issues = [read(path) for path in MANIFEST["issues"].values()]
    assert {issue["state"] for issue in issues} == set(
        SCHEMA["definitions"]["state"]["enum"]
    )
    assert any(not read(path)["issueKeys"] for path in MANIFEST["goals"].values())
    story = read(MANIFEST["story"])
    assert "{{stat:unknown}}" in " ".join(story["narrative"])
    assert "unknown" not in story["stats"]
    assert story["stats"]["usageUnmeasuredRuns"]["value"] > 0
    turns = read(MANIFEST["sessions"]["demo-build"])["turns"]
    assert len(turns) > 20
    assert any(turn["withheld"] for turn in turns)
    assert any(len(turn.get("toolCalls", [])) > 1 for turn in turns)
    assert any(turn.get("diff") for turn in turns)
    assert any("<script>" in turn.get("text", "") for turn in turns)
    events = [event for issue in issues for event in issue["timeline"]]
    assert any(e["kind"] == "review" and e.get("findings") for e in events)
    assert any(e["kind"] == "review" and "findings" not in e for e in events)
    assert any(issue.get("pullRequests") for issue in issues)
    assert any("pullRequests" not in issue for issue in issues)


def test_pull_request_titles_and_review_findings_are_optional_and_typed():
    issue = read(MANIFEST["issues"]["DEMO-104"])
    assert validator("issue").is_valid({**issue, "pullRequests": []})
    for entries in (
        [{"number": 0, "title": "Zero"}],
        [{"number": 900004}],
        [{"number": 900004, "title": "T", "url": "https://example.invalid"}],
    ):
        assert not validator("issue").is_valid({**issue, "pullRequests": entries})
    review = next(e for e in issue["timeline"] if e.get("findings"))
    for findings in (None, 42):
        issue["timeline"] = [{**review, "findings": findings}]
        assert not validator("issue").is_valid(issue)
    # Findings belong to review rounds only.
    issue["timeline"] = [
        {"kind": "opened", "at": review["at"], "text": "", "findings": "x"}
    ]
    assert not validator("issue").is_valid(issue)


@pytest.mark.parametrize(
    "replacement",
    [
        {"version": 2},
        {"url": "https://example.invalid"},
        {"narrative": ["Shipped 42 issues."]},
        {"narrative": ["Shipped {{stat:broken} issues."]},
        {"stats": {"shipped": {"label": "Shipped", "value": "42", "unit": "issues"}}},
        {"stats": {"shipped": {"label": "Shipped", "value": 42, "unit": "invalid"}}},
    ],
)
def test_story_rejects_invalid_fields(replacement):
    assert not validator("story").is_valid({**read(MANIFEST["story"]), **replacement})


@pytest.mark.parametrize(
    "field,value", [("text", "hidden"), ("toolCalls", []), ("diff", "hidden")]
)
def test_withheld_turn_rejects_every_content_field(field, value):
    session = read(MANIFEST["sessions"]["demo-build"])
    hidden = next(turn for turn in session["turns"] if turn["withheld"])
    session["turns"] = [{**hidden, field: value}]
    assert not validator("session").is_valid(session)


@pytest.mark.parametrize(
    "replacement",
    [
        {"story": "../private.json"},
        {"story": "objects/not-a-hash.json"},
        {"goals": {"javascript:alert(1)": MANIFEST["story"]}},
        {"issues": {"../DEMO-104": MANIFEST["story"]}},
    ],
)
def test_manifest_rejects_unsafe_references(replacement):
    assert not validator("manifest").is_valid({**MANIFEST, **replacement})


def test_rejects_invalid_states_rates_and_turn_numbers():
    story = read(MANIFEST["story"])
    story["goals"][0]["state"] = "running"
    assert not validator("story").is_valid(story)
    story = read(MANIFEST["story"])
    story["charts"]["firstPassReviewRate"] = [{"label": "Week", "value": 101}]
    assert not validator("story").is_valid(story)
    session = read(MANIFEST["sessions"]["demo-build"])
    session["turns"][0]["number"] = 9007199254740992
    assert not validator("session").is_valid(session)
    session["turns"] = [{"withheld": False}]
    assert not validator("session").is_valid(session)


def test_story_index_of_issues_is_optional_and_closed():
    story = read(MANIFEST["story"])
    assert "issues" not in story
    entry = {**story["recentlyShipped"][0], "mergedAt": "2030-05-20T12:00:00Z"}
    assert validator("story").is_valid({**story, "issues": [entry]})
    assert not validator("story").is_valid(
        {**story, "issues": [{**entry, "description": "private"}]}
    )
    assert not validator("story").is_valid(
        {**story, "issues": [{**entry, "mergedAt": "yesterday"}]}
    )


@pytest.mark.parametrize("origin", ["factory", "session"])
def test_an_index_entry_can_name_its_origin(origin):
    story = read(MANIFEST["story"])
    summary = story["recentlyShipped"][0]
    entry = {**summary, "origin": origin}
    validator("story").validate({**story, "issues": [summary, entry]})
    assert not validator("story").is_valid(
        {**story, "issues": [{**entry, "author": "someone"}]}
    )
    # Only an entry of the index has the field.
    assert not validator("story").is_valid({**story, "recentlyShipped": [entry]})


@pytest.mark.parametrize(
    "origin",
    ["human", "", "Factory", 1, None, ["factory"], "factory " * 1000],
)
def test_an_index_entry_has_no_other_origin(origin):
    story = read(MANIFEST["story"])
    entry = {**story["recentlyShipped"][0], "origin": origin}
    assert not validator("story").is_valid({**story, "issues": [entry]})


def test_story_accepts_delivery_metrics():
    story = read(MANIFEST["story"])
    story["stats"].update(
        sevenDayMerges=dict(label="Merged in seven days", value=2, unit="issues"),
        changeFailureRate=dict(label="Change failure rate", value=50, unit="%"),
        restoreHours=dict(label="Time to restore", value=10, unit="hours"),
    )
    validator("story").validate(story)


USAGE_SERIES = ("tokensPerShippedIssue", "weeklyCacheHitRate", "tokensByModel")


def test_optional_usage_series():
    story = read(MANIFEST["story"])
    assert all(story["charts"][series] for series in USAGE_SERIES)
    story["stats"]["usage"] = {"label": "Usage", "value": 100, "unit": "tokens"}
    validator("story").validate(story)
    # A publisher with its usage flag off writes none of them.
    for series in USAGE_SERIES:
        del story["charts"][series]
    validator("story").validate(story)


@pytest.mark.parametrize("series", USAGE_SERIES)
@pytest.mark.parametrize("value", [None, -1, "100"])
def test_a_usage_series_holds_only_measured_values(series, value):
    # A missing count leaves its point out. It has no null or empty form.
    story = read(MANIFEST["story"])
    story["charts"][series][0]["value"] = value
    assert not validator("story").is_valid(story)


@pytest.mark.parametrize(
    "extra", [{"runId": 1}, {"arm": "candidate"}, {"costUsd": 1.5}]
)
def test_a_usage_point_has_no_room_for_private_fields(extra):
    story = read(MANIFEST["story"])
    story["charts"]["tokensByModel"][0].update(extra)
    assert not validator("story").is_valid(story)


def test_a_cache_rate_above_the_whole_input_is_rejected():
    story = read(MANIFEST["story"])
    story["charts"]["weeklyCacheHitRate"][0]["value"] = 101
    assert not validator("story").is_valid(story)


def test_issue_event_requires_its_own_timestamp():
    issue = read(MANIFEST["issues"]["DEMO-104"])
    event = issue["timeline"][0]
    validator("issue").validate(issue)
    del event["at"]
    assert not validator("issue").is_valid(issue)


def test_experiment_outcomes_and_closed_shapes():
    doc = read("experiments.json")
    assert {r["outcome"] for r in doc["runs"]} == {
        "pr_merged",
        "pr_open",
        "pr_closed",
        "no_pr",
        "baseline_failed",
        "stopped",
    }
    assert not VALIDATOR.is_valid(doc)
    run = doc["runs"][0]
    for obj in (doc, run, run["guards"][0], run["trials"][0]):
        obj["unexpected"] = True
        assert not Draft7Validator(EXPERIMENTS).is_valid(doc)
        del obj["unexpected"]
