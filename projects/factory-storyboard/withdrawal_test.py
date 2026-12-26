"""Tests of the withdraw-only step on the invented fixtures."""

from contextlib import contextmanager
import copy
from datetime import UTC, datetime
import hashlib
from io import BytesIO
import json
from pathlib import Path
from types import SimpleNamespace

import pytest

import public_schema
import publisher
import withdrawal
from publisher import HEADLINE, encode

ROOT = Path(__file__).parent
NOW = datetime(2030, 5, 23, tzinfo=UTC)
MANIFEST = json.loads((ROOT / "fixtures/manifest.json").read_text())
KEYS = sorted(MANIFEST["issues"])
# DEMO-101 shows no pull request. DEMO-102 and DEMO-103 show one that the
# connector did not merge. DEMO-104 is merged, with two sessions.
MERGED = "DEMO-104"


class Store:
    """The bucket with the fixtures as the last snapshot. It takes no write."""

    exceptions = SimpleNamespace(NoSuchKey=KeyError)

    def __init__(self):
        self.manifest = copy.deepcopy(MANIFEST)
        self.data = {
            path: (ROOT / "fixtures" / path).read_bytes() for path in self.paths()
        }
        self.reads, self.commits = [], []
        # The fixtures have no index, and the live story has one.
        with self.change("story") as story:
            story["issues"] = [
                {
                    "issueKey": key,
                    "goalId": issue["goalId"],
                    "title": issue["title"],
                    "state": issue["state"],
                }
                for key, issue in self.documents("issues").items()
            ]

    def paths(self):
        records = [self.manifest[name] for name in ("goals", "issues", "sessions")]
        return [self.manifest["story"], *(p for r in records for p in r.values())]

    def documents(self, name):
        return {k: json.loads(self.data[p]) for k, p in self.manifest[name].items()}

    def story(self):
        return json.loads(self.data[self.manifest["story"]])

    @contextmanager
    def change(self, name, key=None):
        """Edit a document in place. The manifest gets its new address."""
        records = self.manifest if key is None else self.manifest[name]
        document = json.loads(self.data[records[key or name]])
        yield document
        body = encode(document)
        path = f"objects/{hashlib.sha256(body).hexdigest()}.json"
        self.data[path], records[key or name] = body, path

    def get_object(self, Bucket, Key):
        assert Bucket == "b"
        self.reads.append(Key)
        if Key == "manifest.json":
            return {"Body": BytesIO(encode(self.manifest))}
        return {"Body": BytesIO(self.data[Key])}

    def withdraw(self, *leaving, facts=()):
        """Run the step. These issues are not allowed. Return the two counts."""
        allowed = set(KEYS) - set(leaving)
        return withdrawal.withdraw(self, "b", NOW, allowed, lambda: facts, self.commit)

    def commit(self, s3, bucket, now, *documents, withdraw_from):
        assert (s3, bucket, now) == (self, "b", NOW)
        assert withdraw_from == self.manifest
        story, *records = documents
        bodies = [("story", encode(story))]
        for kind, record in zip(("goal", "issue", "session"), records):
            bodies += [(kind, encode(document)) for document in record.values()]
        public_schema.refuse_misfits(bodies)
        self.commits.append(documents)


def strings(value):
    if isinstance(value, str):
        yield value
    elif isinstance(value, dict):
        yield from strings([*value.keys(), *value.values()])
    elif isinstance(value, list):
        for item in value:
            yield from strings(item)


def fact(number, *names):
    return {"number": number, "names": list(names)}


# invariant: HOME-2761-1
@pytest.mark.parametrize("leaving", [*([key] for key in KEYS), KEYS], ids="-".join)
def test_an_issue_leaves_with_each_field_that_names_it(leaving):
    store = Store()
    issues = store.documents("issues")
    gone = {
        text
        for key in leaving
        for event in issues[key]["timeline"]
        for text in (event.get("sessionId"), f"PR #{event.get('prNumber')}")
    } | {text for key in leaving for text in (key, issues[key]["title"])}
    last = store.story()
    before = dict(store.data)
    sessions = 2 if MERGED in leaving else 0
    assert store.withdraw(*leaving) == (len(leaving), sessions)
    (documents,) = store.commits
    assert gone.isdisjoint(strings(list(documents)))
    # Each other issue and session is the same document.
    kept = {key: issue for key, issue in issues.items() if key not in leaving}
    assert documents[2] == kept
    assert documents[3] == ({} if sessions else store.documents("sessions"))
    story = documents[0]
    for name in withdrawal.ISSUE_LISTS:
        assert story[name] == [e for e in last[name] if e["issueKey"] in kept]
    # The numbers are those of the last complete cycle.
    assert story["stats"] == last["stats"] and story["notice"] == last["notice"]
    for name in withdrawal.TOTAL_CHARTS:
        assert story["charts"][name] == last["charts"][name]
    for name in withdrawal.ISSUE_CHARTS | withdrawal.MERGE_CHARTS:
        assert story["charts"][name] == (
            [] if MERGED in leaving else last["charts"][name]
        )
    assert story["goals"] == [dict(goal, chapter=[]) for goal in last["goals"]]
    for key, goal in store.documents("goals").items():
        assert documents[1][key] == dict(
            goal, chapter=[], issueKeys=[k for k in goal["issueKeys"] if k in kept]
        )
    # A model wrote the headline and the prose from the titles of the issues.
    assert (story["headline"], story["narrative"]) == (HEADLINE, [])
    assert store.data == before


def test_without_a_leaving_issue_the_step_reads_only_the_manifest():
    store = Store()
    asked = []
    counts = withdrawal.withdraw(
        store, "b", NOW, {*KEYS, "DEMO-999"}, lambda: asked.append(1), store.commit
    )
    assert counts == (0, 0)
    assert store.reads == ["manifest.json"]
    assert asked == [] and store.commits == []


# The type of each field that can name an issue, a session or an object, or
# that holds prose of a model.
NAMING = {"issueKey", "id", "path", "narrative"}
FIELDS = {
    "manifest.story": "path",
    "manifest.goals{}": "path",
    "manifest.goals<name>": "id",
    "manifest.issues{}": "path",
    "manifest.issues<name>": "issueKey",
    "manifest.sessions{}": "path",
    "manifest.sessions<name>": "id",
    "story.headline": "narrative",
    "story.narrative[]": "narrative",
    "story.goals[].goalId": "id",
    "story.goals[].chapter[]": "narrative",
    "story.workInProgress[].issueKey": "issueKey",
    "story.workInProgress[].goalId": "id",
    "story.recentlyShipped[].issueKey": "issueKey",
    "story.recentlyShipped[].goalId": "id",
    "story.issues[].issueKey": "issueKey",
    "story.issues[].goalId": "id",
    "goal.id": "id",
    "goal.chapter[]": "narrative",
    "goal.issueKeys[]": "issueKey",
    "issue.key": "issueKey",
    "issue.goalId": "id",
    "issue.timeline[].sessionId": "id",
    "session.id": "id",
    "session.issueKey": "issueKey",
    "session.goalId": "id",
}


def naming_fields(schema, at):
    """Return each field below a rule of the schema whose type is in NAMING."""
    if "$ref" in schema:
        name = schema["$ref"].removeprefix("#/definitions/")
        if name in NAMING:
            return {at: name}
        return naming_fields(public_schema.definitions()[name], at)
    below = [(branch, at) for branch in schema.get("oneOf", [])]
    below += [(rule, f"{at}.{n}") for n, rule in schema.get("properties", {}).items()]
    for keyword, mark in (
        ("items", "[]"),
        ("propertyNames", "<name>"),
        ("additionalProperties", "{}"),
    ):
        if isinstance(schema.get(keyword), dict):
            below.append((schema[keyword], at + mark))
    return {
        k: v for rule, place in below for k, v in naming_fields(rule, place).items()
    }


# invariant: HOME-2761-1
def test_the_step_knows_each_field_of_the_schema_that_can_name_an_issue():
    """For a new field or chart, change the step first and then this list."""
    kinds = ("manifest", "story", "goal", "issue", "session")
    found = [naming_fields({"$ref": f"#/definitions/{k}"}, k) for k in kinds]
    assert {k: v for fields in found for k, v in fields.items()} == FIELDS
    groups = (
        withdrawal.ISSUE_CHARTS,
        withdrawal.MERGE_CHARTS,
        withdrawal.TOTAL_CHARTS,
    )
    charts = public_schema.definitions()["story"]["properties"]["charts"]
    assert sorted(name for group in groups for name in group) == sorted(
        charts["properties"]
    )


def test_an_unknown_chart_stops_the_step():
    store = Store()
    with store.change("story") as story:
        story["charts"]["newChart"] = [{"label": "DEMO-101", "value": 1}]
    with pytest.raises(KeyError, match="newChart"):
        store.withdraw("DEMO-101")
    assert store.commits == []


@pytest.mark.parametrize("name", sorted(withdrawal.TOTAL_CHARTS))
def test_totals_drop_issue_session_and_pull_request_labels(name):
    store = Store()
    before = store.story()["charts"][name]
    labels = (
        MERGED,
        "HOME-2",
        "vendor/DEMO-104",
        "vendor/HOME-4-preview",
        "vendor/home-004-preview",
        "Home-04",
        "(HOME-4)",
        "(demo-build)",
        "model:HOME-2",
        "demo-build",
        "vendor/demo-build:free",
        "PR #900004",
        "(PR #12)",
    )
    with store.change("story") as story:
        story["charts"][name][1:1] = [{"label": label, "value": 1} for label in labels]
    store.withdraw(MERGED)
    assert store.commits[0][0]["charts"][name] == before


def test_an_ordinary_model_label_stays():
    store = Store()
    point = {"label": "gpt-6.2-astra", "value": 1}
    with store.change("story") as story:
        story["charts"]["tokensByModel"].append(point)
    store.withdraw(MERGED)
    assert point in store.commits[0][0]["charts"]["tokensByModel"]


@pytest.mark.parametrize(
    "label",
    [
        MERGED,
        "Count for HOME-2",
        "Runs of demo-build",
        "vendor/home-004-preview",
        "Home-04",
        "demo-0104",
    ],
)
def test_a_stat_that_names_an_issue_or_a_withdrawn_session_stops_the_step(label):
    store = Store()
    with store.change("story") as story:
        story["stats"]["shipped"]["label"] = label
    with pytest.raises(ValueError, match="stat"):
        store.withdraw(MERGED)
    assert store.commits == []


def test_a_stat_key_that_names_a_withdrawn_session_stops_the_step():
    store = Store()
    sessions = store.manifest["sessions"]
    sessions["s731"] = sessions.pop("demo-build")
    with store.change("sessions", "s731") as session:
        session["id"] = "s731"
    with store.change("issues", MERGED) as issue:
        for event in issue["timeline"]:
            if event.get("sessionId") == "demo-build":
                event["sessionId"] = "s731"
    with store.change("story") as story:
        story["stats"]["s731"] = {
            "label": "Tokens for this session",
            "value": 5,
            "unit": "tokens",
        }
    with pytest.raises(ValueError, match="stats"):
        store.withdraw(MERGED)
    assert store.commits == []


@pytest.mark.parametrize("field", ["notice", "summary", "goal"])
def test_a_withdrawn_identifier_in_metadata_stops_the_step(field):
    store = Store()
    if field == "goal":
        with store.change("goals", "reading-list") as goal:
            goal["title"] = "demo-build"
    else:
        with store.change("story") as story:
            if field == "notice":
                story["notice"] = MERGED
            else:
                story["goals"][0]["title"] = "demo-build"
    with pytest.raises(ValueError, match="names an issue or a withdrawn session"):
        store.withdraw(MERGED)
    assert store.commits == []


def test_a_goal_id_cannot_name_a_withdrawn_session():
    store = Store()
    with store.change("story") as story:
        story["workInProgress"][0]["goalId"] = "demo-build"
    with pytest.raises(ValueError, match="goalId"):
        store.withdraw(MERGED)
    assert not store.commits


@pytest.mark.parametrize("withheld", [True, False])
def test_a_chart_alone_cannot_prove_a_connector_merge(withheld):
    store = Store()
    with store.change("story") as story:
        story["charts"]["issueToMergeHours"].append({"label": "DEMO-102", "value": 1})
    facts = [fact(900002, "DEMO-102", "DEMO-101")] if withheld else []
    store.withdraw("DEMO-101", facts=facts)
    story, _, issues, _ = store.commits[0]
    assert ("DEMO-102" not in issues) == withheld
    assert story["charts"]["issueToMergeHours"] == []


def test_a_point_of_a_merge_needs_a_kept_issue_with_that_merge():
    store = Store()
    with store.change("story") as story:
        points = story["charts"]["reviewRounds"]
        points.append({"label": "PR #900002", "value": 1})
    store.withdraw("DEMO-101")
    # DEMO-102 shows this pull request, but the connector recorded no merge.
    assert store.commits[0][0]["charts"]["reviewRounds"] == []


ALL = "DEMO-102", "DEMO-103", "DEMO-104", "DEMO-105"


@pytest.mark.parametrize(
    "facts, stay",
    [
        ([fact(900002, "DEMO-102"), fact(900003, "DEMO-103")], ALL),
        ([fact(900002, "DEMO-102", "DEMO-101")], ALL[1:]),
        # An issue that was never in the story counts too.
        ([fact(900003, "DEMO-103", "DEMO-999")], (ALL[0], *ALL[2:])),
        # The merge that the connector recorded holds no fact of GitHub.
        ([fact(900004, "DEMO-104", "DEMO-101")], ALL),
        ([], ALL),
        (None, ALL[2:]),
    ],
    ids=["allowed", "leaving", "not public", "connector", "no fact", "not known"],
)
def test_an_issue_leaves_with_a_pull_request_that_names_a_withheld_one(facts, stay):
    store = Store()
    count = len(KEYS) - len(stay)
    assert store.withdraw("DEMO-101", facts=facts) == (count, 0)
    assert tuple(store.commits[0][2]) == stay


@pytest.mark.parametrize("place", ["timeline", "pullRequests"])
@pytest.mark.parametrize("facts", [[fact(7, "DEMO-105", "DEMO-101")], None])
def test_each_place_that_shows_a_pull_request_counts(place, facts):
    store = Store()
    with store.change("issues", "DEMO-105") as issue:
        issue["pullRequests"] = []
        issue[place].append(
            {"number": 7, "title": "Invented"}
            if place == "pullRequests"
            else {
                "kind": "merged",
                "at": "2030-05-21T10:00:00Z",
                "text": "Invented",
                "prNumber": 7,
            }
        )
    store.withdraw("DEMO-101", facts=facts)
    assert "DEMO-105" not in store.commits[0][2]


@pytest.mark.parametrize("facts", [[fact(7, MERGED, "DEMO-101")], None])
def test_a_connector_merge_does_not_cover_another_pull_request(facts):
    store = Store()
    with store.change("issues", MERGED) as issue:
        issue["pullRequests"].append({"number": 7, "title": "Another change"})
    store.withdraw("DEMO-101", facts=facts)
    assert MERGED not in store.commits[0][2]


@pytest.mark.parametrize("name", ["demo-00101", "OTHER-7"])
def test_a_published_title_can_name_an_issue_missing_from_the_facts(name):
    store = Store()
    with store.change("issues", "DEMO-102") as issue:
        issue["pullRequests"] = [{"number": 900002, "title": f"Fix for {name}"}]
    store.withdraw("DEMO-101", facts=[fact(900002, "DEMO-102")])
    assert "DEMO-102" not in store.commits[0][2]


@pytest.mark.parametrize("title", ["Fix HOME-005", "Fix homE-005"])
def test_a_padded_key_in_a_title_names_the_allowed_issue(title):
    issue = {"kind": "issue", "key": "HOME-5", "title": title}
    issue["timeline"] = [{"prNumber": 20}]
    issues = {"HOME-5": issue}
    kept, _ = withdrawal.reduce_issues(
        issues, {}, {"HOME-5"}, [fact(20, "HOME-5")], complete=False
    )
    assert kept == issues


@pytest.mark.parametrize("name", withdrawal.ISSUE_LISTS)
@pytest.mark.parametrize("title", ["Fix DEMO-101", None])
def test_each_story_title_must_be_allowed(name, title):
    store = Store()
    with store.change("story") as story:
        story[name].append({"issueKey": "DEMO-102", "title": title})
    store.withdraw("DEMO-101", facts=[fact(900002, "DEMO-102")])
    assert "DEMO-102" not in store.commits[0][2]


def test_a_duration_for_an_unlisted_issue_invalidates_the_chart_pair():
    store = Store()
    with store.change("story") as story:
        charts = story["charts"]
        charts["issueToMergeHours"].append({"label": "DEMO-999", "value": 6})
        charts["reviewRounds"].append({"label": "PR #900009", "value": 1})
    store.withdraw("DEMO-101", facts=None)
    assert MERGED not in store.commits[0][2]


@pytest.mark.parametrize("swapped", [False, True])
def test_review_points_must_follow_the_order_of_the_merges(swapped):
    store = Store()
    with store.change("issues", "DEMO-102") as issue:
        issue["timeline"].append(
            dict(
                kind="merged", at="2030-05-21T11:00:00Z", text="Merged", prNumber=900002
            )
        )
    with store.change("story") as story:
        charts = story["charts"]
        charts["issueToMergeHours"].append({"label": "DEMO-102", "value": 6})
        charts["reviewRounds"].append({"label": "PR #900002", "value": 1})
        if swapped:
            charts["reviewRounds"].reverse()
    store.withdraw("DEMO-101", facts=None)
    issues = store.commits[0][2]
    for key in (MERGED, "DEMO-102"):
        assert (key in issues) == (not swapped)


def test_both_charts_cannot_replace_a_review_on_the_timeline():
    store = Store()
    with store.change("issues", MERGED) as issue:
        issue["timeline"] = [e for e in issue["timeline"] if e["kind"] != "review"]
    store.withdraw("DEMO-101", facts=None)
    assert MERGED not in store.commits[0][2]


@pytest.mark.parametrize("place", ["timeline", "pullRequests"])
@pytest.mark.parametrize("reason", ["withheld", "misfiled", "GitHub"])
def test_a_departing_issue_can_share_a_reviewed_pull_request(place, reason):
    store = Store()
    with store.change("issues", "DEMO-102") as issue:
        if reason == "misfiled":
            issue["key"] = "DEMO-999"
        if place == "timeline":
            timeline = store.documents("issues")[MERGED]["timeline"]
            issue["timeline"].append(next(e for e in timeline if e["kind"] == "merged"))
        else:
            # The public schema also accepts an integer written with a decimal.
            issue["pullRequests"] = [{"number": 900004.0, "title": "Shared change"}]
    leaving = "DEMO-102" if reason == "withheld" else "DEMO-101"
    facts = [fact(900002, "DEMO-102", leaving), fact(900004, MERGED, leaving)]
    store.withdraw(leaving, facts=facts)
    assert {"DEMO-102", MERGED}.isdisjoint(store.commits[0][2])


@pytest.mark.parametrize("other", ["present", "swapped", "missing", "unlisted"])
def test_two_allowed_issues_cannot_use_the_same_review_point(other):
    store = Store()
    merged = store.documents("issues")[MERGED]
    with store.change("issues", "DEMO-102") as issue:
        issue["pullRequests"] = merged["pullRequests"]
        issue["timeline"] = [
            e for e in merged["timeline"] if e["kind"] in ("review", "merged")
        ]
    with store.change("story") as story:
        story["charts"]["issueToMergeHours"].append({"label": "DEMO-102", "value": 6})
    issues, sessions = store.manifest["issues"], store.manifest["sessions"]
    if other == "swapped":
        issues[MERGED], sessions["demo-build"] = sessions["demo-build"], issues[MERGED]
    elif other == "missing":
        del store.data[issues[MERGED]]
    elif other == "unlisted":
        del store.manifest["issues"][MERGED]
    store.withdraw("DEMO-101", facts=[fact(900004, "DEMO-102", "DEMO-101")])
    assert {"DEMO-102", MERGED}.isdisjoint(store.commits[0][2])


def test_an_allowed_key_cannot_keep_a_withdrawn_issue_under_another_name():
    store = Store()
    store.manifest["issues"]["DEMO-101"] = store.manifest["issues"][MERGED]
    assert store.withdraw(MERGED) == (2, 2)
    assert {MERGED, "DEMO-101", "demo-build", "demo-correction"}.isdisjoint(
        strings(list(store.commits[0]))
    )


def test_a_goal_under_another_id_stops_the_step():
    store = Store()
    store.manifest["goals"]["quiet-shelf"] = store.manifest["goals"]["reading-list"]
    with pytest.raises(ValueError, match="damaged"):
        store.withdraw(MERGED)
    assert store.commits == []


@pytest.mark.parametrize("owner", ["DEMO-101", "DEMO-105"])
def test_a_session_of_another_issue_leaves_its_timeline(owner):
    store = Store()
    with store.change("sessions", "demo-build") as session:
        session["issueKey"] = owner
    assert store.withdraw("DEMO-101") == (1, 1)
    _, _, issues, sessions = store.commits[0]
    assert MERGED in issues and "demo-correction" in sessions
    assert "demo-build" not in strings([issues, sessions])


@pytest.mark.parametrize("leaving", [MERGED, "DEMO-105"])
def test_only_the_owner_can_keep_a_shared_session(leaving):
    store = Store()
    before = store.documents("issues")
    with store.change("issues", "DEMO-101") as issue:
        issue["timeline"].append(before[MERGED]["timeline"][1])
    store.withdraw(leaving)
    _, _, issues, sessions = store.commits[0]
    assert issues["DEMO-101"] == before["DEMO-101"]
    if leaving == MERGED:
        assert sessions == {}
    else:
        assert issues[MERGED] == before[MERGED]
        assert sessions == store.documents("sessions")


def test_a_session_under_another_id_leaves_with_its_events():
    store = Store()
    store.manifest["sessions"]["demo-build"] = store.manifest["sessions"][
        "demo-correction"
    ]
    assert store.withdraw("DEMO-101") == (1, 1)
    _, _, issues, sessions = store.commits[0]
    assert "demo-build" not in strings([issues, sessions])
    assert "demo-correction" in sessions


def test_the_id_inside_a_misfiled_session_leaves_the_totals():
    store = Store()
    with store.change("sessions", "demo-build") as session:
        assert session["issueKey"] == MERGED
        session["id"] = "other-session"
    before = store.story()["charts"]["tokensByModel"]
    with store.change("story") as story:
        story["charts"]["tokensByModel"].append(
            {"label": "(other-session)", "value": 1}
        )
    assert store.withdraw(MERGED) == (1, 2)
    assert store.commits[0][0]["charts"]["tokensByModel"] == before


@pytest.mark.parametrize("leaving", ["DEMO-101", MERGED])
def test_a_session_missing_from_the_manifest_leaves_the_totals_too(leaving):
    store = Store()
    del store.manifest["sessions"]["demo-build"]
    with store.change("story") as story:
        story["charts"]["tokensByModel"].append({"label": "demo-build", "value": 1})
    assert store.withdraw(leaving) == (1, int(leaving == MERGED))
    assert "demo-build" not in strings(list(store.commits[0]))


def test_a_session_in_the_issue_index_leaves_the_totals():
    store = Store()
    manifest = store.manifest
    manifest["issues"][MERGED] = manifest["sessions"].pop("demo-build")
    with store.change("story") as story:
        story["charts"]["tokensByModel"].append({"label": "demo-build", "value": 1})
    store.withdraw(MERGED)
    assert "demo-build" not in strings(list(store.commits[0]))


def test_a_misfiled_departing_timeline_can_name_a_session():
    store = Store()
    del store.manifest["sessions"]["demo-build"]
    with store.change("issues", MERGED) as issue:
        issue["key"] = "DEMO-999"
        issue["timeline"] = [None, {"sessionId": []}, {"sessionId": "demo-build"}]
    with store.change("story") as story:
        story["charts"]["tokensByModel"].append({"label": "(demo-build)", "value": 1})
    store.withdraw(MERGED)
    assert "(demo-build)" not in strings(list(store.commits[0]))


def test_a_session_that_no_kept_issue_names_leaves():
    store = Store()
    with store.change("issues", MERGED) as issue:
        issue["timeline"] = [
            event
            for event in issue["timeline"]
            if event.get("sessionId") != "demo-correction"
        ]
    assert store.withdraw("DEMO-101") == (1, 1)
    assert list(store.commits[0][3]) == ["demo-build"]


@pytest.fixture(params=["absent", "other content"])
def damage(request):
    def apply(store, path):
        if request.param == "absent":
            del store.data[path]
        else:
            store.data[path] += b" "

    return apply


@pytest.mark.parametrize(
    "name, key, counts",
    [("issues", "DEMO-105", (2, 0)), ("sessions", "demo-build", (1, 1))],
)
def test_a_damaged_issue_or_session_leaves_too(damage, name, key, counts):
    store = Store()
    with store.change("story") as story:
        story["charts"]["tokensByModel"].append({"label": key, "value": 1})
    damage(store, store.manifest[name][key])
    assert store.withdraw("DEMO-101") == counts
    story, _, issues, sessions = store.commits[0]
    assert key not in strings(story["charts"]["tokensByModel"])
    assert key not in issues.keys() | sessions.keys()
    assert MERGED in issues and "demo-correction" in sessions


@pytest.mark.parametrize("name", ["story", "goals"])
def test_a_damaged_story_or_goal_stops_the_step(damage, name):
    store = Store()
    story = store.manifest["story"]
    damage(store, story if name == "story" else store.manifest["goals"]["quiet-shelf"])
    with pytest.raises(ValueError, match="is damaged"):
        store.withdraw("DEMO-101")
    assert store.commits == []


@pytest.mark.parametrize("nth", [1, 2, 5])
def test_a_lost_connection_stops_the_step(monkeypatch, nth):
    store = Store()
    get = store.get_object

    def lost(**kwargs):
        if len(store.reads) == nth - 1:
            raise ConnectionError("lost")
        return get(**kwargs)

    monkeypatch.setattr(store, "get_object", lost)
    with pytest.raises(ConnectionError):
        store.withdraw("DEMO-101")
    assert store.commits == []


def test_an_absent_manifest_has_nothing_to_withdraw(monkeypatch):
    store = Store()

    def absent(**kwargs):
        raise KeyError("manifest.json")

    monkeypatch.setattr(store, "get_object", absent)
    assert store.withdraw("DEMO-101") == (0, 0) and store.commits == []


@pytest.mark.parametrize(
    "body", [b"", b"\xff", b"{}", b"[]", b"null", b'{"issues": 1}', b"[" * 100_000]
)
def test_a_body_that_is_no_manifest_stops_the_step(monkeypatch, body):
    store = Store()
    monkeypatch.setattr(store, "get_object", lambda **_: {"Body": BytesIO(body)})
    with pytest.raises(Exception):
        store.withdraw("DEMO-101")
    assert store.commits == []


@pytest.mark.parametrize("leaving", [(), (MERGED,)])
def test_a_manifest_without_a_version_stops_before_any_object_read(leaving):
    store = Store()
    del store.manifest["version"]
    with pytest.raises(ValueError, match="public schema"):
        store.withdraw(*leaving)
    assert store.reads == ["manifest.json"] and store.commits == []


def snapshot():
    store = Store()
    records = [store.documents(name) for name in ("goals", "issues", "sessions")]
    return [store.story(), *records]


def fixed():
    documents = snapshot()
    documents[0]["headline"] = HEADLINE
    return documents


ADDITIONS = {
    "new field": lambda d: d[2]["DEMO-101"].update(origin="factory"),
    "changed text": lambda d: d[2]["DEMO-101"].update(title="Another title"),
    "changed number": lambda d: d[0]["stats"]["shipped"].update(value=2),
    "other type": lambda d: d[0].update(version=True),
    "new list item": lambda d: d[1]["quiet-shelf"]["issueKeys"].append("DEMO-101"),
    "second copy": lambda d: d[0]["issues"].append(d[0]["issues"][-1]),
    "changed order": lambda d: d[1]["reading-list"]["issueKeys"].reverse(),
    "new document": lambda d: d[2].update({"DEMO-999": d[2]["DEMO-101"]}),
    "other headline": lambda d: d[0].update(headline="Another headline"),
    "last headline": lambda d: d[0].update(headline=snapshot()[0]["headline"]),
}


# invariant: HOME-2761-2
@pytest.mark.parametrize("change", ADDITIONS.values(), ids=ADDITIONS.keys())
def test_the_guard_refuses_each_addition(change):
    documents = fixed()
    withdrawal.refuse_additions(snapshot(), documents)
    change(documents)
    with pytest.raises(ValueError, match="holds more than the last one"):
        withdrawal.refuse_additions(snapshot(), documents)


# invariant: HOME-2761-2
def test_the_publisher_refuses_a_new_time_in_the_serialized_manifest(monkeypatch):
    store = Store()

    def change_time(document):
        body = encode(document)
        if "generatedAt" in document and "story" in document:
            return body.replace(
                store.manifest["generatedAt"].encode(), b"2030-05-23T00:00:00Z"
            )
        return body

    monkeypatch.setattr(publisher, "encode", change_time)
    with pytest.raises(ValueError, match="adds to the last manifest"):
        withdrawal.withdraw(store, "b", NOW, set(KEYS) - {MERGED}, lambda: [])


# invariant: HOME-2761-2
def test_the_guard_runs_before_the_commit(monkeypatch):
    reduce_story = withdrawal.reduce_story

    def more(*args):
        story, goals = reduce_story(*args)
        return dict(story, notice="Another notice"), goals

    monkeypatch.setattr(withdrawal, "reduce_story", more)
    store = Store()
    with pytest.raises(ValueError, match="holds more than the last one"):
        store.withdraw("DEMO-101")
    assert store.commits == []
