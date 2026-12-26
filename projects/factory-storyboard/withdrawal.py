"""Reduce the last snapshot to the issues that the publish rule allows now.

The step keeps the time of the last manifest. The public objects lack the
data to recompute totals, so the numbers that stay keep their values.
"""

from collections import Counter
import hashlib
import json
import re

import github_source
import public_schema
from publisher import HEADLINE, PUBLIC_PROJECTS, publish
from usage_stats import ISSUE_KEY

TITLE_KEY = re.compile(rf"(?<![A-Za-z0-9]){ISSUE_KEY.pattern}(?![A-Za-z0-9])")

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


def _records(issue, name):
    """Read the entries we can even if a departing issue is damaged."""
    entries = issue.get(name)
    if isinstance(entries, list):
        yield from (entry for entry in entries if isinstance(entry, dict))


def _pulls(issue):
    """Return the number of each pull request that an issue shows."""
    return {
        entry[field]
        for name, field in (("timeline", "prNumber"), ("pullRequests", "number"))
        for entry in _records(issue, name)
        if type(entry.get(field)) in (int, float)
    }


def _titles_allowed(key, issue, allowed, story_titles):
    """The published titles can predate the last read of GitHub."""
    project = key.split("-", 1)[0]
    pull_titles = [pull.get("title") for pull in _records(issue, "pullRequests")]
    for title in (issue.get("title"), *pull_titles, *story_titles):
        if not isinstance(title, str):
            return False
        names = github_source.named_keys(project, title)
        for name in TITLE_KEY.findall(title):
            if name.startswith(f"{project}-"):
                name = f"{project}-{int(name.split('-')[1])}"
            names.add(name)
        if not names <= allowed:
            return False
    return True


def _connector_merges(issues, charts, by_issue):
    """The publisher appends one point to each chart for the same merge."""
    durations = [point["label"] for point in charts["issueToMergeHours"]]
    reviews = [point["label"] for point in charts["reviewRounds"]]
    charted = set(durations)
    if not (
        len(durations) == len(reviews) == len(charted) == len(set(reviews))
        and charted <= issues.keys()
    ):
        return set()
    counts = Counter(pr for pulls in by_issue.values() for pr in pulls)
    for key, label in zip(durations, reviews, strict=True):
        pulls = by_issue[key]
        if len(pulls) != 1:
            return set()
        (pr,) = pulls
        if counts[pr] != 1 or label != f"PR #{pr}":
            return set()
        events = {
            event.get("kind")
            for event in _records(issues[key], "timeline")
            if event.get("prNumber") == pr
        }
        if not {"review", "merged"} <= events:
            return set()
    return charted


# invariant: HOME-2761-1
def reduce_issues(issues, charts, allowed, facts, *, complete=True, story=None):
    """Require a review on this issue and both chart points for each merge.

    GitHub can supply a merge event. Another issue can supply the review
    point. If either source is ambiguous, check all the pull requests against
    GitHub facts. Without facts, drop such an issue.
    """
    named = {
        fact["number"] for fact in facts or [] if not allowed.issuperset(fact["names"])
    }
    by_issue = {key: _pulls(issue) for key, issue in issues.items()}
    exempt = _connector_merges(issues, charts, by_issue) if complete else set()
    titles = {}
    for name in ISSUE_LISTS:
        for entry in _records(story or {}, name):
            titles.setdefault(entry["issueKey"], []).append(entry.get("title"))
    kept, merged = {}, set()
    for key, issue in issues.items():
        if (
            key not in allowed
            or issue.get("kind") != "issue"
            or issue.get("key") != key
        ):
            continue
        pulls = by_issue[key]
        if key in exempt:
            merged.add(key)
        elif pulls and (facts is None or not pulls.isdisjoint(named)):
            continue
        elif pulls and not _titles_allowed(key, issue, allowed, titles.get(key, ())):
            continue
        kept[key] = issue
    return kept, merged


def session_ids(issue):
    """Read even a departing timeline that lacks a matching manifest entry."""
    return {
        event["sessionId"]
        for event in _records(issue, "timeline")
        if isinstance(event.get("sessionId"), str)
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


def _names_identifier(value, withdrawn, projects=()):
    """Check every string in a label or in the metadata that stays."""
    if isinstance(value, str):
        return (
            bool(ISSUE_KEY.search(value))
            or any(github_source.named_keys(project, value) for project in projects)
            or any(key in value for key in withdrawn if key)
        )
    if isinstance(value, dict):
        return any(
            _names_identifier(key, withdrawn, projects)
            or _names_identifier(item, withdrawn, projects)
            for key, item in value.items()
        )
    if isinstance(value, list):
        return any(_names_identifier(item, withdrawn, projects) for item in value)
    return False


# invariant: HOME-2761-1
def reduce_story(story, goals, issues, merged, withdrawn, projects):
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
                _names_identifier(label, withdrawn, projects)
                or re.search(r"PR #[0-9]+", label)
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
            and _names_identifier(value, withdrawn, projects)
        ):
            raise ValueError(f"story {name} names an issue or a withdrawn session")
    for goal in reduced_goals.values():
        for name, value in goal.items():
            if name != "issueKeys" and _names_identifier(value, withdrawn, projects):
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

    all_ids = manifest["issues"].keys() | manifest["sessions"].keys()

    def read(name):
        """Collect identifiers before checking the kind and the index key."""
        for key, path in manifest[name].items():
            document = _read(s3, bucket, path)
            if not isinstance(document, dict):
                continue
            if name in ("issues", "sessions"):
                all_ids.update(session_ids(document))
                for field in ("key", "id", "issueKey"):
                    if isinstance(document.get(field), str):
                        all_ids.add(document[field])
            yield key, document

    story = _read(s3, bucket, manifest["story"])
    goals = {
        key: goal
        for key, goal in read("goals")
        if goal.get("kind") == "goal" and goal.get("id") == key
    }
    if (
        not isinstance(story, dict)
        or story.get("kind") != "story"
        or goals.keys() != manifest["goals"].keys()
    ):
        raise ValueError("the last story or one of its goals is damaged")
    last_issues = dict(read("issues"))
    session_docs = dict(read("sessions"))
    complete = (
        last_issues.keys() == manifest["issues"].keys()
        and all(
            doc.get("kind") == "issue" and doc.get("key") == key
            for key, doc in last_issues.items()
        )
        and session_docs.keys() == manifest["sessions"].keys()
        and all(
            doc.get("kind") == "session"
            and doc.get("id") == key
            and doc.get("issueKey") in last_issues
            for key, doc in session_docs.items()
        )
    )
    issues, merged = reduce_issues(
        last_issues,
        story["charts"],
        allowed,
        last_facts(),
        complete=complete,
        story=story,
    )
    projects = PUBLIC_PROJECTS | {
        key.split("-", 1)[0]
        for key in manifest["issues"].keys() | allowed
        if "-" in key
    }
    wanted = {sid for issue in issues.values() for sid in session_ids(issue)}
    last_sessions = {
        key: doc
        for key, doc in session_docs.items()
        if key in wanted
        and doc.get("kind") == "session"
        and doc.get("id") == key
        and not _names_identifier(key, (), projects)
    }
    issues, sessions = reduce_sessions(issues, last_sessions)
    withdrawn_issues = manifest["issues"].keys() - issues.keys()
    withdrawn_sessions = manifest["sessions"].keys() - sessions.keys()
    withdrawn = all_ids - issues.keys() - sessions.keys()
    reduced = (
        *reduce_story(story, goals, issues, merged, withdrawn, projects),
        issues,
        sessions,
    )
    for records in (
        issues.values(),
        sessions.values(),
        *(reduced[0].get(name, []) for name in ISSUE_LISTS),
    ):
        for record in records:
            goal_id = record.get("goalId")
            if goal_id is not None and (
                not isinstance(goal_id, str)
                or goal_id not in goals
                or _names_identifier(goal_id, withdrawn, projects)
            ):
                raise ValueError("invalid goalId in the reduced snapshot")
    refuse_additions((story, goals, last_issues, last_sessions), reduced)
    commit(s3, bucket, now, *reduced, withdraw_from=manifest)
    return len(withdrawn_issues), len(withdrawn_sessions)
