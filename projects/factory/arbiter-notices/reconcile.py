"""Run periodically with one durable SQLite journal. See README.md."""

import datetime as dt
import json
import os
import re
import sqlite3
from pathlib import Path
from urllib.parse import urlencode
from urllib.request import Request, urlopen

REPO = "jomcgi-org/homelab"


def timestamp(value):
    return dt.datetime.fromisoformat(value.replace("Z", "+00:00")).timestamp()


def request(url, data=None, headers=None, method=None):
    req = Request(
        url,
        data=None if data is None else json.dumps(data).encode(),
        method=method,
        headers={"Content-Type": "application/json", **(headers or {})},
    )
    with urlopen(req, timeout=30) as response:
        body = response.read()
        return json.loads(body) if body else None


class Services:
    def tracker(self, path, data=None, method=None):
        return request(
            os.environ["TRACKER_API"] + path,
            data,
            {"x-api-key": os.environ["TRACKER_KEY"]},
            method,
        )

    def ticket(self, key, message, description):
        receipt = self.tracker(
            "/projects/HOME/factory-review-followups",
            {
                "key": "arbiter/" + key,
                "title": message,
                "description": description,
                "columnId": int(os.environ["HOME_COLUMN_ID"]),
            },
        )
        issue = int(receipt["id"])
        self.tracker(
            f"/issues/{issue}", {"assigneeUserId": os.environ["JOE_USER_ID"]}, "PATCH"
        )
        return issue

    def notice(self, message):
        request(os.environ["ALERTS_WEBHOOK"], {"content": message})

    def github(self, path, data=None):
        return request(
            "https://api.github.com" + path,
            data,
            {"Authorization": "Bearer " + os.environ["GITHUB_TOKEN"]},
        )

    def pull(self, number):
        return self.github(f"/repos/{REPO}/pulls/{number}")

    def veto(self, issue, merged):
        query = {"order": "desc", "limit": 100, "filter": "comments"}
        while True:
            page = self.tracker(f"/issues/{issue}/feed?" + urlencode(query))
            for item in page["items"]:
                if (
                    item.get("kind") == "comment"
                    and item.get("issueId") == issue
                    and item.get("actorUserId") == os.environ["JOE_USER_ID"]
                    and "editedAt" in item
                    and item["editedAt"] is None
                    and item.get("body") == "/veto"
                    and 0 <= timestamp(item["createdAt"]) - merged < 86400
                ):
                    return True
            if not page.get("nextCursor"):
                return False
            query["cursor"] = json.dumps(page["nextCursor"])

    def revert_body(self, pr):
        return f"Reverts {pr['merge_commit_sha']} from PR #{pr['number']} after a post-merge veto."

    def recover_revert(self, pr):
        # A previous send may have succeeded before its receipt was saved.
        # Inspect the exact actor, repository and merge commit before adopting it.
        query = urlencode(
            {
                "state": "all",
                "base": pr["base"]["ref"],
                "per_page": 100,
                "sort": "created",
                "direction": "desc",
            }
        )
        candidates = self.github(f"/repos/{REPO}/pulls?{query}")
        for candidate in candidates:
            if (
                candidate["user"]["login"] == os.environ["REVERT_LOGIN"]
                and candidate["head"]["repo"]
                and candidate["head"]["repo"]["full_name"] == REPO
                and candidate["base"]["ref"] == pr["base"]["ref"]
                and candidate["body"] == self.revert_body(pr)
            ):
                return int(candidate["number"])
        raise RuntimeError("unconfirmed revert submission")

    def revert(self, pr):
        result = self.github(
            "/graphql",
            {
                "query": "mutation($input: RevertPullRequestInput!) { revertPullRequest(input: $input) { revertPullRequest { number } } }",
                "variables": {
                    "input": {
                        "pullRequestId": pr["node_id"],
                        "body": self.revert_body(pr),
                        "title": f"Revert #{pr['number']} after arbiter veto",
                    }
                },
            },
        )
        return int(result["data"]["revertPullRequest"]["revertPullRequest"]["number"])


def journal(path):
    db = sqlite3.connect(path)
    db.row_factory = sqlite3.Row
    db.execute(
        """CREATE TABLE IF NOT EXISTS decisions
        (key TEXT PRIMARY KEY, pr INTEGER, head TEXT, outcome TEXT, created REAL,
         issue INTEGER, notified INTEGER DEFAULT 0, closed INTEGER DEFAULT 0,
         overturned INTEGER DEFAULT 0, revert_sent INTEGER DEFAULT 0, revert_pr INTEGER)"""
    )
    # Older journals also closed decisions on temporary PR closure.
    if db.execute("PRAGMA user_version").fetchone()[0] == 0:
        with db:
            db.execute(
                "UPDATE decisions SET closed=0 WHERE closed=1 AND revert_pr IS NULL"
            )
            db.execute("PRAGMA user_version=1")
    return db


def ingest(db, key, record):
    if record["arbiter_repository"] != REPO:
        return
    pr, head = record["arbiter_pull_request"], record["arbiter_head"]
    if type(pr) is not int or pr <= 0 or not re.fullmatch("[0-9a-f]{40}", head):
        raise ValueError("invalid arbiter identity")
    with db:
        db.execute(
            "INSERT OR IGNORE INTO decisions(key,pr,head,outcome,created) VALUES(?,?,?,?,?)",
            (key, pr, head, record["outcome"], timestamp(record["arbiter_created_at"])),
        )


def suspended(db):
    return (
        db.execute(
            """SELECT coalesce(sum(overturned),0) FROM
            (SELECT overturned FROM decisions
             ORDER BY created DESC,key DESC LIMIT 10)"""
        ).fetchone()[0]
        >= 2
    )


def deliver(
    db, row, services, now, pr, matches, merged, overturned, blocked, defer_notice
):
    def update(fields, *args):
        with db:
            db.execute(
                f"UPDATE decisions SET {fields} WHERE key=?", (*args, row["key"])
            )

    decision = row["outcome"]
    if decision == "allow_weakening" and blocked:
        decision = "suspended"
    message = f"Arbiter {decision} on https://github.com/{REPO}/pull/{row['pr']} at {row['head']}"
    actionable = not pr["merged_at"] or (merged is not None and now < merged + 86400)
    description = "Reply with exactly /veto within 24 hours after this head merges to open a revert PR."
    if not pr["merged_at"] and not matches:
        message += ". If this exact head merges, its 24-hour veto window opens."
    if not actionable:
        description = "There is no open veto window for this head."
        message += ". " + description
    issue = row["issue"]
    if not issue:
        if defer_notice:
            return
        issue = services.ticket(row["key"], message, description)
        update("issue=?", issue)
    if not row["closed"] and overturned:
        if row["revert_sent"]:
            number = services.recover_revert(pr)
        else:
            update("revert_sent=1")
            number = services.revert(pr)
        update("closed=1,revert_pr=?", number)
    elif pr["merged_at"] and (not matches or now >= merged + 86400):
        update("closed=1")
    if not row["notified"] and not defer_notice:
        services.notice(message)
        update("notified=1")


def poll(db, services, now, publish):
    ready = []
    incomplete = False
    for row in db.execute(
        "SELECT * FROM decisions WHERE closed=0 OR notified=0"
    ).fetchall():
        try:
            pr = services.pull(row["pr"])
            matches = pr["head"]["sha"] == row["head"]
            merged = timestamp(pr["merged_at"]) if matches and pr["merged_at"] else None
            overturned = row["overturned"]
            if (
                not row["closed"]
                and not overturned
                and row["issue"]
                and merged is not None
            ):
                overturned = services.veto(row["issue"], merged)
                if overturned:
                    with db:
                        db.execute(
                            "UPDATE decisions SET overturned=1 WHERE key=?",
                            (row["key"],),
                        )
            ready.append((row, pr, matches, merged, overturned))
        except Exception as exc:
            print(f"arbiter PR {row['pr']} veto scan failed ({type(exc).__name__})")
            incomplete = True

    blocked = suspended(db)
    # A partial scan can establish suspension but cannot safely lift it.
    if blocked or not incomplete:
        publish(blocked)
    failed = incomplete
    for row, pr, matches, merged, overturned in ready:
        defer_notice = (
            incomplete and not blocked and row["outcome"] == "allow_weakening"
        )
        try:
            deliver(
                db,
                row,
                services,
                now,
                pr,
                matches,
                merged,
                overturned,
                blocked,
                defer_notice,
            )
        except Exception as exc:
            print(f"arbiter PR {row['pr']} delivery failed ({type(exc).__name__})")
            failed = True
    return int(failed)


def validate_policy(record):
    if (
        record.get("msg") != "arbiter enabled in observe mode"
        or record.get("veto_window") != "24h0m0s"
        or record.get("overturn_threshold") != 2
        or record.get("overturn_window") != 10
    ):
        raise ValueError("deployed reviewer policy must be 24 hours and 2 of 10")


def main():
    import boto3

    with Path(os.environ["REVIEWER_POLICY_RECORD"]).open() as source:
        validate_policy(json.load(source))
    db = journal(Path(os.environ["JOURNAL"]))
    bucket = boto3.resource(
        "s3",
        endpoint_url=os.environ["AWS_ENDPOINT_URL"],
        region_name=os.environ["AWS_REGION"],
    ).Bucket(os.environ["BUCKET"])

    def publish(blocked):
        bucket.put_object(
            Key="state/arbiter-suspended", Body=json.dumps(blocked).encode()
        )

    for obj in bucket.objects.filter(Prefix="arbiter/"):
        if db.execute("SELECT 1 FROM decisions WHERE key=?", (obj.key,)).fetchone():
            continue
        ingest(db, obj.key, json.load(obj.get()["Body"]))
    return poll(db, Services(), dt.datetime.now(dt.UTC).timestamp(), publish)


if __name__ == "__main__":
    raise SystemExit(main())
