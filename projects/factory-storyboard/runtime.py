"""Publish one complete snapshot. A failed source read aborts the cycle."""

import hashlib
import narrative
import json
import logging
import os
from collections import Counter
from datetime import datetime, timedelta, timezone
from urllib.parse import quote
from urllib.request import HTTPRedirectHandler, Request, build_opener

from brief import brief_text, review_findings
from connector_source import (
    delivery,
    messages_view_ready,
    pull_requests,
    reviews,
    reviews_view_ready,
    revert_column_ready,
    run_usage,
    session_messages,
    usage_view_ready,
)
from delivery_stats import delivery_statistics
from publisher import gitleaks, public_issue, public_texts, public_turns, publish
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

# Factory v1 stopped, so the story says that its data is old until HOME-2498 adds v2.
LATE_AFTER = timedelta(hours=48)
LATE_NOTICE = (
    "The newest work in this data is from {date}. "
    "Newer work of the factory is not published here yet."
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
    newest = max(events)
    return LATE_NOTICE.format(date=f"{newest.day} {newest:%B %Y}")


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


def documents(
    cursor,
    key,
    project,
    board,
    scan=gitleaks,
    review_detail=False,
    usage_stats=False,
):
    """Return the snapshot documents, or None if the connector view is absent.

    review_detail adds PR titles and review findings. usage_stats adds the
    token metrics of the coder runs. The site's schema must accept these
    fields before they publish (HOME-965, HOME-1941).
    """
    if not messages_view_ready(cursor):
        # Fail closed: before the factory_v2 (or legacy) migration applies,
        # publish nothing and keep the last manifest.
        LOG.error(
            "storyboard view storyboard_prose_messages is absent: the projection "
            "migration has not applied; this cycle published nothing"
        )
        return None
    revert_ready = revert_column_ready(cursor)
    review_ready = reviews_view_ready(cursor)
    if not review_ready:
        LOG.warning(
            "storyboard views storyboard_pull_requests and storyboard_reviews are "
            "absent or lack review_round: this cycle publishes no pull request or "
            "review events"
        )
    usage_ready = usage_stats and usage_view_ready(cursor)
    if usage_stats and not usage_ready:
        LOG.warning(
            "storyboard view storyboard_run_usage is absent: this cycle publishes "
            "no token usage"
        )
    labels = {entry["id"]: entry["name"] for entry in project["labels"]}
    users = [entry["userId"] for entry in project["assignees"]]
    goal_id = key.lower()
    eligible = []
    for item in sorted(board, key=lambda row: row["identifier"]):
        if item["projectId"] != project["project"]["id"] or item.get("archivedAt"):
            continue
        # The publish rule (publishrule/rule.json) runs here on the board's
        # live labels, before any connector read, so a newly labelled issue
        # stops publishing on the next cycle. A board outside the rule's
        # projects publishes nothing.
        if not public_issue(
            {"project": key, "labels": [labels[i] for i in item["labelIds"]]}
        ):
            continue
        row = delivery(cursor, key, item["id"], revert_ready)
        if not row:
            continue
        if row["issue_key"] != item["identifier"]:
            raise ValueError("connector issue key mismatch")
        # The label gate above runs before these reads too.
        prs, verdicts = (
            (pull_requests(cursor, key, item["id"]), reviews(cursor, key, item["id"]))
            if review_ready
            else ([], [])
        )
        if usage_ready:
            row = dict(row, runs=run_usage(cursor, key, item["id"]))
        eligible.append(
            (item, row, session_messages(cursor, key, item["id"]), prs, verdicts)
        )
    # One scan covers every title, description, PR title and review text.
    # Each issue's texts start at its offset: title, description, then the
    # PR titles and review findings when review_detail is set.
    sources, offsets = [], []
    for item, _, _, prs, verdicts in eligible:
        offsets.append(len(sources))
        sources += [item["title"], brief_text(item.get("description") or "")]
        if review_detail:
            sources += [pr["title"] or "" for pr in prs]
            sources += [review_findings(v["title"], v["summary"]) for v in verdicts]
    texts = public_texts(sources, users, scan)
    # A closed tracker issue settles a work item the connector still holds
    # open, such as an activation follow-up that needs no PR.
    closed = {
        c["id"]: TRACKER_CLOSED[c["stateType"]]
        for c in project.get("columns", [])
        if c.get("stateType") in TRACKER_CLOSED
    }
    rows, issues, sessions, summaries = [], {}, {}, []
    for index, (item, row, messages, prs, verdicts) in enumerate(eligible):
        issue_key = row["issue_key"]
        state = STATES[row["state"]]
        if state not in ("Shipped", "Stopped"):
            state = closed.get(item.get("columnId"), state)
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
        rows.append(
            dict(row, created_at=datetime.fromisoformat(item["createdAt"]), state=state)
        )
        timeline = [
            dict(kind="opened", at=timestamp(item["createdAt"]), text="Issue opened")
        ]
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
        if row["merged_at"]:
            timeline.append(
                dict(
                    kind="merged",
                    at=timestamp(row["merged_at"]),
                    prNumber=row["pr_number"],
                    text="Pull request merged",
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
    stats, charts = delivery_statistics(rows, datetime.now(timezone.utc))
    if usage_ready:
        run_counts, token_charts = usage_statistics(rows)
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
        headline="Factory delivery",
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
                    entry[event["kind"] + "At"] = event["at"]
                entry["updatedAt"] = event["at"]
            entries.append(entry)
        story["issues"] = entries
    return story, goals, issues, sessions


def main():
    logging.basicConfig(format="%(levelname)s %(message)s")
    if not os.environ.get("ITSAPLAN_KEY"):
        # The factory chart's PostSync bootstrap writes the key Secret. A
        # cycle that runs first publishes nothing and keeps the last manifest.
        LOG.warning("itsaplan key not bootstrapped yet; skipping this cycle")
        return
    import boto3
    import psycopg
    from psycopg.rows import dict_row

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
                usage_stats=os.environ.get("PUBLISH_USAGE_STATS") == "true",
            )
    if docs is None:
        return
    s3 = boto3.client("s3", endpoint_url=os.environ["AWS_ENDPOINT_URL"])
    now = datetime.now(timezone.utc)
    if url := os.environ.get("STORYBOARD_AGENT_URL"):
        state_store = boto3.client(
            "s3",
            endpoint_url=os.environ["NARRATIVE_AWS_ENDPOINT_URL"],
            region_name=os.environ["NARRATIVE_AWS_REGION"],
            aws_access_key_id=os.environ["NARRATIVE_AWS_ACCESS_KEY_ID"],
            aws_secret_access_key=os.environ["NARRATIVE_AWS_SECRET_ACCESS_KEY"],
        )
        narrative.refresh(
            s3,
            os.environ["BUCKET"],
            state_store,
            os.environ["NARRATIVE_BUCKET"],
            now,
            docs[0],
            docs[1],
            lambda facts: narrative.invoke(url, facts, now.isoformat()),
            gitleaks,
        )
    # After the narrative, so that no model answer sets the notice.
    story, _, issues, _ = docs
    story["notice"] = late_notice(issues, now)
    publish(
        s3,
        os.environ["BUCKET"],
        now,
        *docs,
    )


if __name__ == "__main__":
    main()
