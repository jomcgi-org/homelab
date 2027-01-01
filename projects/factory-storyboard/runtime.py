"""Publish one complete snapshot. A failed source read aborts the cycle."""

import hashlib
import experiments_source
import github_source
import narrative
import json
import logging
import os
import public_schema
import sys
import t3_usage_ingest
import t3_usage_source
import withdrawal
from collections import Counter
from datetime import date, datetime, timedelta, timezone
from urllib.parse import quote
from urllib.request import HTTPRedirectHandler, Request, build_opener

from brief import brief_text, review_findings
from connector_source import (
    check_views,
    delivery,
    has_delivery,
    pull_requests,
    reviews,
    run_usage,
    session_messages,
)
from delivery_stats import delivery_statistics
from publisher import (
    HEADLINE,
    gitleaks,
    public_issue,
    public_texts,
    public_turns,
    publish,
    publish_experiments,
)
from usage_stats import usage_statistics

LOG = logging.getLogger(__name__)

STATES = {
    "active": "Working",
    "blocked": "Stopped",
    "review": "In review",
    "merging": "In merge queue",
    "done": "Shipped",
    "stopped": "Stopped",
}

TRACKER_CLOSED = {"completed": "Shipped", "canceled": "Stopped"}

# These series count every merged issue. The others need facts that only the
# connector has, so they never count a merge that only GitHub shows.
COUNT_STATS = ("shipped", "active", "sevenDayMerges")
COUNT_CHARTS = ("shippedPerWeek",)

# The first part of the names of the settings of each private bucket.
STATE = "STATE_"
T3_USAGE = "T3_USAGE_"
EXPERIMENTS = "EXPERIMENTS_"

# Factory v1 stopped, so the story says that its data is old until HOME-2498 adds v2.
LATE_AFTER = timedelta(hours=48)
LATE_NOTICE = (
    "The newest work in this data is from {date}. "
    "Newer work of the factory is not published here yet."
)
CHARTS_NOTICE = (
    "The review, speed and token charts count only the factory's own coders. "
    "Their newest data is from {date}."
)
T3_NOTICE = (
    "The cache hit rate and the tokens by model also count T3 Code sessions on a "
    "workstation, to {usage}."
)
# The site knows this text, so change both together.
T3_CHARTS_NOTICE = (
    "The review and speed charts and the tokens of each merged issue count only the "
    "factory's own coders. Their newest data is from {date}. " + T3_NOTICE
)


def timestamp(value):
    if isinstance(value, str):
        value = datetime.fromisoformat(value)
    if value.tzinfo is None:
        raise ValueError("source timestamp has no timezone")
    return (
        value.astimezone(timezone.utc)
        .isoformat(timespec="milliseconds")
        .replace("+00:00", "Z")
    )


def long_date(day):
    return f"{day.day} {day:%B %Y}"


def late_notice(issues, now):
    """Return the notice for a story whose newest event is old, else "".

    The notice holds fixed words and one UTC date. It takes no text from an
    issue, the board or a model.
    """
    events = [
        datetime.fromisoformat(event["at"])
        for issue in issues.values()
        for event in issue["timeline"]
    ]
    if not events or now - max(events) <= LATE_AFTER:
        return ""
    return LATE_NOTICE.format(date=long_date(max(events)))


def charts_notice(story, issues, now, usage=None):
    """Return the notice for charts that are older than the story, else "".

    issueToMergeHours has one point for each merge that the connector recorded.
    usage is the newest day of the T3 usage that two token charts also count.
    """
    merges = [
        datetime.fromisoformat(event["at"])
        for point in story["charts"]["issueToMergeHours"]
        for event in issues[point["label"]]["timeline"]
        if event["kind"] == "merged"
    ]
    if not merges or now - max(merges) <= LATE_AFTER:
        return ""
    newest = long_date(max(merges))
    if usage:
        return T3_CHARTS_NOTICE.format(date=newest, usage=usage)
    return CHARTS_NOTICE.format(date=newest)


def notice(story, issues, now, facts, t3_usage):
    """Return the notice of the story. It names the T3 usage when one counts."""
    usage = None
    if t3_usage:
        days = [date.fromisoformat(bucket["day"]) for bucket in t3_usage]
        usage = long_date(max(days))
    late = late_notice(issues, now)
    if facts is not None and not late:
        if charts := charts_notice(story, issues, now, usage):
            return charts
    return " ".join(filter(None, [late, usage and T3_NOTICE.format(usage=usage)]))


class _NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        # The itsaplan key belongs only to the configured API.
        return None


def read_board(key):
    base = os.environ["ITSAPLAN_URL"] + "/projects/" + quote(key, safe="")

    def get(path):
        req = Request(base + path, headers={"x-api-key": os.environ["ITSAPLAN_KEY"]})
        with build_opener(_NoRedirect()).open(req, timeout=30) as response:
            return json.load(response)

    project = get("")
    if project["project"]["key"] != key:
        raise ValueError("unexpected project")
    grant = project["permissions"]["work_items"]
    if grant.get("read") is not True or any(
        enabled for action, enabled in grant.items() if action != "read"
    ):
        raise ValueError("publisher requires a read-only itsaplan identity")
    return project, get("/issues/board")["issues"]


def allowed_issues(key, project, board):
    """Return the issues of the board that the publish rule allows, by key.

    The rule (publishrule/rule.json) runs on the live labels of the board, so a
    newly labelled issue is not in the list of the next read. A board outside
    the projects of the rule gives an empty list.
    """
    labels = {entry["id"]: entry["name"] for entry in project["labels"]}
    # A read that finds no issue would withdraw every issue from the site. It
    # fails the cycle, and the last manifest stays. An archive of every issue
    # also ends here.
    ours = [
        item
        for item in sorted(board, key=lambda row: row["identifier"])
        if item["projectId"] == project["project"]["id"] and not item.get("archivedAt")
    ]
    if not ours:
        raise RuntimeError(f"the board has no issue of project {key}")
    return [
        item
        for item in ours
        if public_issue(
            {"project": key, "labels": [labels[i] for i in item["labelIds"]]}
        )
    ]


def with_pull_requests(state, work):
    """Join the pull requests of GitHub to an issue without a recorded merge.

    state is None for an issue that the connector does not have. Return the
    state, the merge time and the pull requests whose events the issue gets.
    """
    merges = [pull["mergedAt"] for pull in work if pull["mergedAt"]]
    if merges:
        # The first merge ships the issue, so a week that ended keeps its count.
        return "Shipped", datetime.fromisoformat(min(merges)), work
    if state in ("Shipped", "Stopped"):
        return state, None, []
    if not work:
        # Factory v1 does no work, so an issue without a pull request stopped.
        return "Stopped", None, []
    drafts = all(pull["draft"] for pull in work)
    return "Working" if drafts else "In review", None, work


def lead_title(work):
    """The title of the first pull request that merged, else of the newest."""
    merged = [pull for pull in work if pull["mergedAt"]]
    if merged:
        return min(merged, key=lambda p: (p["mergedAt"], p["number"]))["title"]
    return max(work, key=lambda p: (p["openedAt"], p["number"]))["title"]


def documents(
    cursor,
    key,
    project,
    board,
    scan=gitleaks,
    review_detail=False,
    usage_stats=False,
    facts=None,
    t3_usage=None,
):
    """Return the snapshot documents. A source with nothing to read raises.

    review_detail adds PR titles and review findings. usage_stats adds the
    token metrics of the coder runs. The site's schema must accept these
    fields before they publish (HOME-965, HOME-1941). facts holds the pull
    requests of GitHub, or None while that source is off or not complete.
    t3_usage holds the masked T3 usage, which joins the token metrics only.
    """
    check_views(cursor, usage_stats)
    allowed = allowed_issues(key, project, board)
    users = [entry["userId"] for entry in project["assignees"]]
    goal_id = key.lower()
    # A closed tracker issue settles a work item the connector still holds
    # open, such as an activation follow-up that needs no PR.
    closed = {
        c["id"]: TRACKER_CLOSED[c["stateType"]]
        for c in project.get("columns", [])
        if c.get("stateType") in TRACKER_CLOSED
    }
    # The publish rule ran above, before the first read of an issue.
    # invariant: HOME-2722-2
    work = github_source.public_work(
        facts or [], {item["identifier"] for item in allowed}
    )
    eligible, recorded = [], 0
    for item in allowed:
        pulls = work.get(item["identifier"], [])
        row = delivery(cursor, key, item["id"])
        if not row:
            if pulls:
                eligible.append((item, None, [], [], [], pulls))
            continue
        recorded += 1
        if row["issue_key"] != item["identifier"]:
            raise ValueError("connector issue key mismatch")
        # The label gate above runs before these reads too.
        prs = pull_requests(cursor, key, item["id"])
        verdicts = reviews(cursor, key, item["id"])
        if usage_stats:
            row = dict(row, runs=run_usage(cursor, key, item["id"]))
        eligible.append(
            (item, row, session_messages(cursor, key, item["id"]), prs, verdicts, pulls)
        )
    # An empty view is a fault. A view whose rows all belong to withdrawn issues
    # is not: the story goes on without them.
    if allowed and not recorded and not has_delivery(cursor, key):
        raise RuntimeError(f"storyboard_delivery has no row of project {key}")
    # One scan covers every title, description, PR title and review text.
    # Each issue's texts start at its offset: title, description, then the
    # PR titles and review findings when review_detail is set.
    sources, offsets, joined = [], [], []
    for item, row, _, prs, verdicts, pulls in eligible:
        offsets.append(len(sources))
        if row:
            sources += [item["title"], brief_text(item.get("description") or "")]
            state = STATES[row["state"]]
            if state not in ("Shipped", "Stopped"):
                state = closed.get(item.get("columnId"), state)
            merged_at = row["merged_at"]
        else:
            # No text and no time of the tracker leaves it for such an issue.
            sources += [lead_title(pulls), ""]
            state = merged_at = None
        # The state and the merge that the connector's own series count.
        own = (state, merged_at)
        if facts is None or merged_at:
            pulls = []
        else:
            state, merged_at, pulls = with_pull_requests(state, pulls)
        # The second loop reads the same list. pulls gives the opening event.
        listed = {pr["pr_number"] for pr in prs}
        prs += [
            dict(pr_number=pull["number"], title=pull["title"], opened_at=None)
            for pull in pulls
            if pull["number"] not in listed
        ]
        joined.append((own, state, merged_at, pulls))
        if review_detail:
            sources += [pr["title"] or "" for pr in prs]
            sources += [review_findings(v["title"], v["summary"]) for v in verdicts]
    texts = public_texts(sources, users, scan)
    # rows holds each public issue. connector_rows holds the issues of the
    # connector as they are without GitHub.
    rows, connector_rows = [], []
    issues, sessions, summaries = {}, {}, []
    for index, (item, row, messages, prs, verdicts, _) in enumerate(eligible):
        issue_key = item["identifier"]
        own, state, merged_at, pulls = joined[index]
        start = offsets[index]
        title, description = texts[start : start + 2]
        if title is None or description is None:
            LOG.warning("withheld issue text of %s: secret scan", issue_key)
        if review_detail:
            pr_titles = texts[start + 2 : start + 2 + len(prs)]
            findings = texts[
                start + 2 + len(prs) : start + 2 + len(prs) + len(verdicts)
            ]
        else:
            pr_titles, findings = [""] * len(prs), [""] * len(verdicts)
        summary = dict(
            goalId=goal_id, title=title or issue_key, state=state, issueKey=issue_key
        )
        summaries.append(summary)
        timeline = []
        if row:
            created_at = datetime.fromisoformat(item["createdAt"])
            own_state, own_merge = own
            connector_rows.append(
                dict(row, created_at=created_at, state=own_state, merged_at=own_merge)
            )
            timeline.append(
                dict(kind="opened", at=timestamp(created_at), text="Issue opened")
            )
        else:
            created_at = datetime.fromisoformat(min(p["openedAt"] for p in pulls))
            row = dict(issue_key=issue_key, pr_number=None, review_rounds=0)
        rows.append(dict(row, created_at=created_at, state=state, merged_at=merged_at))
        # The view's rows: the text of each assistant message in a completed
        # task of this issue, in session and task order.
        for message in messages:
            sid = message["session_id"]
            public_id = "session-" + hashlib.sha256(sid.encode()).hexdigest()
            session = sessions.setdefault(
                public_id,
                dict(version=1, kind="session", id=public_id, **summary, turns=[]),
            )
            if session["issueKey"] != issue_key:
                raise ValueError("session linked to multiple issues")
            at = timestamp(message["finished_at"])
            number = len(session["turns"]) + 1
            session["turns"].append(
                dict(
                    number=number,
                    at=at,
                    role="assistant",
                    text=message["text"],
                    toolCalls=[],
                )
            )
            timeline.append(
                dict(
                    kind="session",
                    at=at,
                    turn=number,
                    sessionId=public_id,
                    text="Session turn",
                )
            )
        for pr in prs:
            if pr["opened_at"]:
                timeline.append(
                    dict(
                        kind="pullRequest",
                        at=timestamp(pr["opened_at"]),
                        prNumber=pr["pr_number"],
                        text="Pull request opened",
                    )
                )
        # The connector numbers the rounds, as it counts review_rounds: a
        # rebase head or a human-gate hold keeps the round of the head before.
        for verdict, text in zip(verdicts, findings):
            approved = verdict["conclusion"] == "success"
            event = dict(
                kind="review",
                at=timestamp(verdict["completed_at"]),
                prNumber=verdict["pr_number"],
                round=verdict["review_round"],
                outcome="Approved" if approved else "Changes requested",
                text="Review approved" if approved else "Changes requested",
            )
            if text:
                event["findings"] = text
            elif text is None:
                # A withheld review keeps only the event header.
                LOG.warning(
                    "withheld review %d of PR %d in %s: secret scan",
                    event["round"],
                    event["prNumber"],
                    issue_key,
                )
            timeline.append(event)
        if own[1]:
            timeline.append(
                dict(
                    kind="merged",
                    at=timestamp(own[1]),
                    prNumber=row["pr_number"],
                    text="Pull request merged",
                )
            )
        known = {(event["kind"], event.get("prNumber")) for event in timeline}
        for pull in pulls:
            for kind, at, text in (
                ("pullRequest", pull["openedAt"], "Pull request opened"),
                ("merged", pull["mergedAt"], "Pull request merged"),
            ):
                if at and (kind, pull["number"]) not in known:
                    timeline.append(
                        dict(
                            kind=kind,
                            at=timestamp(at),
                            prNumber=pull["number"],
                            text=text,
                        )
                    )
        issue = dict(
            version=1,
            kind="issue",
            key=issue_key,
            goalId=goal_id,
            title=summary["title"],
            state=state,
            description=description or "",
            timeline=sorted(
                timeline, key=lambda event: datetime.fromisoformat(event["at"])
            ),
        )
        if review_detail:
            # A PR whose title the scan matches, or that has none, is left out.
            issue["pullRequests"] = [
                dict(number=pr["pr_number"], title=pr_title)
                for pr, pr_title in zip(prs, pr_titles)
                if pr_title
            ]
            for pr, pr_title in zip(prs, pr_titles):
                if pr_title is None:
                    LOG.warning(
                        "withheld title of PR %d in %s: secret scan",
                        pr["pr_number"],
                        issue_key,
                    )
        issues[issue_key] = issue
    # One scan covers every turn. A matching turn keeps only its header.
    public = iter(
        public_turns(
            [turn for session in sessions.values() for turn in session["turns"]],
            users,
            scan,
        )
    )
    for session in sessions.values():
        session["turns"] = [next(public) for _ in session["turns"]]
        for turn in session["turns"]:
            if turn["withheld"]:
                LOG.warning(
                    "withheld turn %d of %s in %s: secret scan",
                    turn["number"],
                    session["id"],
                    session["issueKey"],
                )
    captured_at = datetime.now(timezone.utc)
    # invariant: HOME-2722-6
    stats, charts = delivery_statistics(connector_rows, captured_at)
    if facts is not None:
        all_stats, all_charts = delivery_statistics(rows, captured_at)
        stats |= {k: all_stats[k] for k in COUNT_STATS if k in all_stats}
        charts |= {k: all_charts[k] for k in COUNT_CHARTS}
    if usage_stats:
        run_counts, token_charts = usage_statistics(connector_rows, t3_usage)
        stats.update(run_counts)
        charts.update(token_charts)
    shipped = sorted(
        (r for r in rows if r["merged_at"]), key=lambda r: r["merged_at"], reverse=True
    )
    by_key = {s["issueKey"]: s for s in summaries}
    goal = dict(
        goalId=goal_id,
        title=key,
        chapter=[],
        state="Shipped" if rows and len(shipped) == len(rows) else "Working",
        shipped=len(shipped),
        total=len(rows),
    )
    opened_by_day = Counter(timestamp(r["created_at"])[:10] for r in rows)
    merged_by_day = Counter(timestamp(r["merged_at"])[:10] for r in shipped)
    burn_up = []
    total = completed = 0
    for day in sorted(opened_by_day.keys() | merged_by_day.keys()):
        total += opened_by_day[day]
        completed += merged_by_day[day]
        burn_up.append(dict(date=day, shipped=completed, total=total))
    goals = {
        goal_id: dict(
            version=1,
            kind="goal",
            id=goal_id,
            title=key,
            state=goal["state"],
            chapter=[],
            issueKeys=list(issues),
            burnUp=burn_up,
        )
    }
    story = dict(
        version=1,
        kind="story",
        headline=HEADLINE,
        notice="",
        narrative=[],
        stats=stats,
        charts=charts,
        goals=[goal],
        recentlyShipped=[by_key[r["issue_key"]] for r in shipped],
        workInProgress=[
            s for s in summaries if s["state"] not in ("Stopped", "Shipped")
        ],
    )
    if os.environ.get("PUBLISH_ISSUE_INDEX") == "true":
        entries = []
        for issue in issues.values():
            entry = {k: issue[k] for k in ("goalId", "title", "state")}
            entry["issueKey"] = issue["key"]
            for event in issue["timeline"]:
                if event["kind"] in ("opened", "merged"):
                    # The first merge, as in the count of each week.
                    entry.setdefault(event["kind"] + "At", event["at"])
                entry["updatedAt"] = event["at"]
            entries.append(entry)
        story["issues"] = entries
    return story, goals, issues, sessions


def private_client(boto3, prefix):
    """Return the client and the bucket that the settings of a prefix name."""

    def text(name):
        if not (value := os.environ.get(name)):
            raise RuntimeError(f"{name} is not set")
        return value

    bucket = text(f"{prefix}BUCKET")
    return boto3.client(
        "s3",
        endpoint_url=text(f"{prefix}AWS_ENDPOINT_URL"),
        region_name=text(f"{prefix}AWS_REGION"),
        aws_access_key_id=text(f"{prefix}AWS_ACCESS_KEY_ID"),
        aws_secret_access_key=text(f"{prefix}AWS_SECRET_ACCESS_KEY"),
    ), bucket


def private_store(boto3, prefix):
    """Return a private store of the publisher, and never the public bucket."""
    store, bucket = private_client(boto3, prefix)
    # invariant: HOME-2722-5
    if bucket == os.environ["BUCKET"]:
        raise RuntimeError(f"{prefix}BUCKET is the public bucket")
    return store, bucket


def last_facts(boto3):
    """Return the last facts of GitHub, or None when they are not known."""
    if os.environ.get("GITHUB_SOURCE") != "true":
        return None
    try:
        chosen = github_source.settings(os.environ)
        return github_source.last_facts(*private_store(boto3, STATE), chosen)
    except Exception:
        # The usual cycle reads the same settings and names the fault.
        return None


def withdraw_experiments(s3, bucket, allowed, facts):
    """Remove runs before reading other sources, without advancing the time."""
    try:
        body = s3.get_object(Bucket=bucket, Key="experiments.json")["Body"].read()
    except s3.exceptions.NoSuchKey:
        return
    public_schema.refuse_misfits([("experiments", body)])
    previous = json.loads(body)
    safe_pulls = {
        (p["number"], p["headRefName"])
        for p in facts or []
        if "headRefName" in p and allowed.issuperset(p["names"])
    }
    kept = [
        run
        for run in previous["runs"]
        if experiments_source.visible(run, allowed)
        and (
            "prNumber" not in run
            or (run["prNumber"], "factory/exp-" + run["id"].lower()) in safe_pulls
        )
    ]
    if kept != previous["runs"]:
        publish_experiments(s3, bucket, dict(previous, runs=kept))


def withdraw(boto3, s3):
    """Take out of the last story what the publish rule does not allow now.

    A fault of this step does not stop the cycle. The log gets counts or the
    class of the error, and no text of an issue or of the error.
    """
    try:
        key = os.environ["PUBLIC_PROJECT"]
        # invariant: HOME-2761-1
        allowed = {item["identifier"] for item in allowed_issues(key, *read_board(key))}
        if os.environ.get("EXPERIMENTS_API_URL"):
            try:
                exp_s3, exp_bucket = private_store(boto3, EXPERIMENTS)
                withdraw_experiments(exp_s3, exp_bucket, allowed, last_facts(boto3))
            except Exception as error:
                LOG.warning("experiment withdrawal failed: %s", type(error).__name__)
        issues, sessions = withdrawal.withdraw(
            s3,
            os.environ["BUCKET"],
            datetime.now(timezone.utc),
            allowed,
            lambda: last_facts(boto3),
            publish,
        )
    except Exception as error:
        LOG.warning("the withdrawal step failed: %s", type(error).__name__)
        return
    if issues:
        LOG.warning("withdrew %d issues and %d sessions", issues, sessions)


def ingest():
    """Take the T3 usage. This pod has only a key that writes its bucket."""
    logging.basicConfig(format="%(levelname)s %(message)s")
    import boto3

    t3_usage_ingest.serve(*private_client(boto3, T3_USAGE))


def main():
    logging.basicConfig(format="%(levelname)s %(message)s")
    if not os.environ.get("ITSAPLAN_KEY"):
        # The factory chart's PostSync bootstrap writes the key Secret. A
        # cycle that runs first fails and keeps the last manifest.
        raise RuntimeError("ITSAPLAN_KEY is empty: the bootstrap has not written it")
    # A rule that the check cannot read stops the cycle before any read or write.
    public_schema.definitions()
    import boto3
    import psycopg
    from psycopg.rows import dict_row

    s3 = boto3.client("s3", endpoint_url=os.environ["AWS_ENDPOINT_URL"])
    # Before each other source, so that a fault of one leaves no withdrawn issue
    # in the story.
    withdraw(boto3, s3)
    facts = experiment_facts = None
    if os.environ.get("GITHUB_SOURCE") == "true":
        # Before the board, so that the labels are the newest read.
        chosen = github_source.settings(os.environ)
        facts, experiment_facts = github_source.refresh(
            *private_store(boto3, STATE),
            chosen,
            datetime.now(timezone.utc),
            with_experiments=True,
        )
    usage_stats = os.environ.get("PUBLISH_USAGE_STATS") == "true"
    t3_usage = None
    if usage_stats and os.environ.get("T3_USAGE_SOURCE") == "true":
        since = t3_usage_source.since_day(os.environ)
        t3_usage = t3_usage_source.read_state(*private_store(boto3, T3_USAGE), since)
    key = os.environ["PUBLIC_PROJECT"]
    project, board = read_board(key)
    with psycopg.connect(os.environ["DATABASE_URL"], row_factory=dict_row) as db:
        with db.cursor() as cursor:
            cursor.execute("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY")
            docs = documents(
                cursor,
                key,
                project,
                board,
                review_detail=os.environ.get("PUBLISH_REVIEW_DETAIL") == "true",
                usage_stats=usage_stats,
                facts=facts,
                t3_usage=t3_usage,
            )
    now = datetime.now(timezone.utc)
    if url := os.environ.get("STORYBOARD_AGENT_URL"):
        narrative.refresh(
            s3,
            os.environ["BUCKET"],
            *private_store(boto3, STATE),
            now,
            docs[0],
            docs[1],
            lambda facts: narrative.invoke(url, facts, now.isoformat()),
            gitleaks,
        )
    # After the narrative, so that no model answer sets the notice.
    story, _, issues, _ = docs
    story["notice"] = notice(story, issues, now, facts, t3_usage)
    publish(
        s3,
        os.environ["BUCKET"],
        now,
        *docs,
    )
    # An incomplete GitHub fill cannot distinguish a closed PR from no PR.
    if (url := os.environ.get("EXPERIMENTS_API_URL")) and experiment_facts is not None:
        allowed = {item["identifier"] for item in allowed_issues(key, project, board)}
        users = [entry["userId"] for entry in project["assignees"]]
        exp_s3, exp_bucket = private_store(boto3, EXPERIMENTS)
        try:
            ledger = experiments_source.document(
                experiments_source.reader(url), allowed, users, experiment_facts, now
            )
            publish_experiments(exp_s3, exp_bucket, ledger)
        except Exception as error:
            # An error can include YAML or trial text. Keep it out of the log.
            raise RuntimeError(
                f"experiment publication failed: {type(error).__name__}"
            ) from None


if __name__ == "__main__":
    if sys.argv[1:] == ["--mode", "ingest"]:
        ingest()
    elif sys.argv[1:]:
        sys.exit("usage: runtime [--mode ingest]")
    else:
        main()
