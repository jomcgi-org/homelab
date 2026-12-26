"""Reduce the last snapshot to the issues that the publish rule allows now.

The step keeps the time of the last manifest. The public objects lack the
data to recompute totals, so the numbers that stay keep their values.
"""

import hashlib
import json
import re

import public_schema
from publisher import HEADLINE, publish
from usage_stats import ISSUE_KEY

# Each chart of the story, by what the label of its points names.
ISSUE_CHARTS = frozenset({"issueToMergeHours", "tokensPerShippedIssue"})
MERGE_CHARTS = frozenset({"reviewRounds"})
TOTAL_CHARTS = frozenset(
    {"shippedPerWeek", "firstPassReviewRate", "weeklyCacheHitRate", "tokensByModel"}
)
# Each list of the story with one entry for each issue.
ISSUE_LISTS = ("issues", "recentlyShipped", "workInProgress")


def _read(s3, bucket, key):
    """Return the document of an object, or None without its exact content."""
    try:
        body = s3.get_object(Bucket=bucket, Key=key)["Body"].read()
    except s3.exceptions.NoSuchKey:
        return None
    if key != f"objects/{hashlib.sha256(body).hexdigest()}.json":
        return None
    return json.loads(body)


def _pulls(issue):
    """Return the number of each pull request that an issue shows."""
    shown = {event["prNumber"] for event in issue["timeline"] if "prNumber" in event}
    return shown | {pull["number"] for pull in issue.get("pullRequests", [])}


# invariant: HOME-2761-1
def reduce_issues(issues, charts, allowed, facts):
    """Keep a connector merge only if both charts confirm the timeline.

    GitHub can also supply a merge event. If any pull request lacks proof,
    check all of them for withheld issues. Without facts, drop such an issue.
    """
    charted = {point["label"] for point in charts["issueToMergeHours"]}
    reviewed = {point["label"] for point in charts["reviewRounds"]}
    named = {
        fact["number"] for fact in facts or [] if not allowed.issuperset(fact["names"])
    }
    kept, merged = {}, set()
    for key, issue in issues.items():
        if key not in allowed:
            continue
        pulls = _pulls(issue)
        confirmed = {
            event["prNumber"]
            for event in issue["timeline"]
            if event["kind"] == "merged" and f"PR #{event['prNumber']}" in reviewed
        }
        if key in charted and confirmed and pulls == confirmed:
            merged.add(key)
        elif pulls and (facts is None or not pulls.isdisjoint(named)):
            continue
        kept[key] = issue
    return kept, merged


def session_ids(issue):
    """Read even a departing timeline that lacks a matching manifest entry."""
    if not isinstance(issue, dict) or not isinstance(issue.get("timeline"), list):
        return set()
    return {
        event["sessionId"]
        for event in issue["timeline"]
        if isinstance(event, dict) and isinstance(event.get("sessionId"), str)
    }


# invariant: HOME-2761-1
def reduce_sessions(issues, sessions):
    """Keep a session and its events only on the timeline of its owner."""
    filtered, kept = {}, {}
    for key, issue in issues.items():
        timeline = []
        for event in issue["timeline"]:
            if event["kind"] == "session":
                sid = event["sessionId"]
                if sid not in sessions or sessions[sid].get("issueKey") != key:
                    continue
                kept[sid] = sessions[sid]
            timeline.append(event)
        filtered[key] = dict(issue, timeline=timeline)
    return filtered, kept


def _names_identifier(value, withdrawn):
    """Check every string in a label or in the metadata that stays."""
    if isinstance(value, str):
        return bool(ISSUE_KEY.search(value)) or any(
            key in value for key in withdrawn if key
        )
    if isinstance(value, dict):
        return any(_names_identifier(item, withdrawn) for item in value.values())
    if isinstance(value, list):
        return any(_names_identifier(item, withdrawn) for item in value)
    return False


# invariant: HOME-2761-1
def reduce_story(story, goals, issues, merged, withdrawn):
    """Return the story and the goals with the entries of the issues only.

    A model wrote the headline and the prose from the titles of the issues, so
    the fixed headline takes their place.
    """
    merges = {
        f"PR #{event['prNumber']}"
        for key in merged
        for event in issues[key]["timeline"]
        if event["kind"] == "merged"
    }
    # A chart that is in no group raises, so no label of it stays unread.
    labels = dict.fromkeys(ISSUE_CHARTS, issues.keys())
    labels["issueToMergeHours"] = merged
    labels |= dict.fromkeys(MERGE_CHARTS, merges)

    def keep(name, label):
        if name in TOTAL_CHARTS:
            return not (
                _names_identifier(label, withdrawn) or re.search(r"PR #[0-9]+", label)
            )
        return label in labels[name]

    charts = {
        name: [point for point in points if keep(name, point["label"])]
        for name, points in story["charts"].items()
    }
    lists = {
        name: [entry for entry in story[name] if entry["issueKey"] in issues]
        for name in ISSUE_LISTS
        if name in story
    }
    summaries = [dict(goal, chapter=[]) for goal in story["goals"]]
    reduced = dict(
        story, headline=HEADLINE, narrative=[], goals=summaries, charts=charts, **lists
    )
    reduced_goals = {
        key: dict(
            goal, chapter=[], issueKeys=[k for k in goal["issueKeys"] if k in issues]
        )
        for key, goal in goals.items()
    }
    # The lists and charts above have their own rules for identifiers.
    for name, value in reduced.items():
        if (
            name not in ISSUE_LISTS
            and name != "charts"
            and _names_identifier(value, withdrawn)
        ):
            raise ValueError(f"story {name} names an issue or a withdrawn session")
    for goal in reduced_goals.values():
        for name, value in goal.items():
            if name != "issueKeys" and _names_identifier(value, withdrawn):
                raise ValueError("a goal names an issue or a withdrawn session")
    return reduced, reduced_goals


def _part(new, old):
    if type(new) is not type(old):
        return False
    if isinstance(new, dict):
        return all(name in old and _part(new[name], old[name]) for name in new)
    if isinstance(new, list):
        rest = iter(old)
        # The iterator does not go back, so the order must stay too.
        return all(any(_part(item, other) for other in rest) for item in new)
    return new == old


# invariant: HOME-2761-2
def refuse_additions(last, reduced):
    """Raise when the reduced snapshot holds more than the last one.

    Each argument is a story, goals, issues and sessions. The headline of the
    reduced story is the fixed one, and each other value is in the last
    snapshot, at the same place and in the same order.
    """
    story, *records = last
    if not _part(list(reduced), [dict(story, headline=HEADLINE), *records]):
        raise ValueError("the reduced snapshot holds more than the last one")


def withdraw(s3, bucket, now, allowed, last_facts, commit=publish):
    """Commit the last snapshot again without each issue that is not in allowed.

    allowed holds issue keys. last_facts returns the last facts of GitHub, or
    None. Return how many issues and sessions left. When each issue of the last
    manifest is in allowed, the step reads only that manifest and writes
    nothing.
    """
    try:
        body = s3.get_object(Bucket=bucket, Key="manifest.json")["Body"].read()
    except s3.exceptions.NoSuchKey:
        return 0, 0
    public_schema.refuse_misfits([("manifest", body)])
    manifest = json.loads(body)
    if manifest["issues"].keys() <= allowed:
        return 0, 0

    def read(name, keys):
        """Ignore a missing object or one that belongs to another entry."""
        found = {}
        for key, path in manifest[name].items():
            if key in keys:
                document = _read(s3, bucket, path)
                if document and document.get("id") == key:
                    found[key] = document
        return found

    story = _read(s3, bucket, manifest["story"])
    goals = read("goals", manifest["goals"])
    if not story or goals.keys() != manifest["goals"].keys():
        raise ValueError("the last story or one of its goals is damaged")
    # Even a departing or misfiled issue can name a session absent from the
    # manifest. Read each timeline once before discarding such issues.
    last_issues, timeline_ids = {}, set()
    for key, path in manifest["issues"].items():
        document = _read(s3, bucket, path)
        timeline_ids.update(session_ids(document))
        if key in allowed and isinstance(document, dict) and document.get("key") == key:
            last_issues[key] = document
    issues, merged = reduce_issues(last_issues, story["charts"], allowed, last_facts())
    wanted = {sid for issue in issues.values() for sid in session_ids(issue)}
    last_sessions = read("sessions", wanted)
    issues, sessions = reduce_sessions(issues, last_sessions)
    withdrawn_issues = manifest["issues"].keys() - issues.keys()
    withdrawn_sessions = manifest["sessions"].keys() - sessions.keys()
    withdrawn = withdrawn_issues | withdrawn_sessions | (timeline_ids - sessions.keys())
    reduced = (*reduce_story(story, goals, issues, merged, withdrawn), issues, sessions)
    refuse_additions((story, goals, last_issues, last_sessions), reduced)
    commit(s3, bucket, now, *reduced, withdraw_from=manifest)
    return len(withdrawn_issues), len(withdrawn_sessions)
