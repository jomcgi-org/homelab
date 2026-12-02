"""Start pr-checks for open pull request heads that never got a run.

BuildBuddy starts pr-checks from GitHub's pull_request webhook. During the
GitHub incident of 2026-12-02 these webhooks arrived up to 44 minutes late,
and GitHub said that it never processed some events. This job runs on a
schedule. It looks at each open pull request from this repository. If the
head has no pr-checks run and no pr-checks commit status from BuildBuddy's
App after QUIET_MINUTES, the job calls BuildBuddy's ExecuteWorkflow once for
that head. The run gets the PR number and base branch that a webhook run gets.

GitHub reads use no token: the repository is public. BuildBuddy calls use
BUILDBUDDY_API_KEY.
"""

import json
import os
import sys
from datetime import datetime, timedelta, timezone
from urllib.error import HTTPError
from urllib.request import HTTPRedirectHandler, Request, build_opener

GITHUB = "https://api.github.com"
# Bounds on what one run reads and starts.
MAX_PULL_PAGES = 3
MAX_INVOCATION_PAGES = 5


class NoRedirect(HTTPRedirectHandler):
    """Refuse redirects: urllib keeps custom headers across hosts."""

    def redirect_request(self, *args):
        return None


def http_client():
    opener = build_opener(NoRedirect)

    def call(method, url, headers, body=None):
        data = None if body is None else json.dumps(body).encode()
        request = Request(url, data=data, headers=headers, method=method)
        with opener.open(request, timeout=30) as reply:
            return json.load(reply)

    return call


def parse_time(value):
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


def candidates(pulls, repo, now, quiet, max_age):
    """Open PRs from this repository that were quiet for `quiet`."""
    for pr in pulls:
        head = pr.get("head") or {}
        # A fork's head is not in this repository, and BuildBuddy runs
        # code from the head with secrets: never start one.
        if (head.get("repo") or {}).get("full_name") != repo:
            continue
        updated = parse_time(pr["updated_at"])
        if updated > now - quiet or updated < now - max_age:
            continue
        yield pr


def has_workflow_run(invocations, action):
    return any(
        i.get("command") == "workflow run" and i.get("pattern") == action
        for i in invocations
    )


def has_status(statuses, action, creator):
    """A status of this name from BuildBuddy's App, never one from any login."""
    return any(
        s.get("context") == action and (s.get("creator") or {}).get("login") == creator
        for s in statuses
    )


class Kicker:
    def __init__(self, call, env):
        self.call = call
        self.repo = env.get("REPO", "jomcgi-org/homelab")
        self.action = env.get("ACTION", "pr-checks")
        self.creator = env.get("STATUS_CREATOR", "buildbuddy-io[bot]")
        self.bb_url = env["BUILDBUDDY_URL"].rstrip("/")
        self.bb_headers = {
            "Content-Type": "application/json",
            "x-buildbuddy-api-key": env["BUILDBUDDY_API_KEY"].strip(),
        }
        self.gh_headers = {
            "Accept": "application/vnd.github+json",
            "User-Agent": "factory-ci-kick",
            "X-GitHub-Api-Version": "2022-11-28",
        }
        self.quiet = timedelta(minutes=int(env.get("QUIET_MINUTES", "45")))
        self.max_age = timedelta(hours=int(env.get("MAX_AGE_HOURS", "24")))
        self.max_kicks = int(env.get("MAX_KICKS", "5"))
        self.dry_run = env.get("DRY_RUN", "false").lower() == "true"

    def github(self, path):
        return self.call("GET", GITHUB + path, self.gh_headers)

    def buildbuddy(self, method, body):
        url = f"{self.bb_url}/api/v1/{method}"
        return self.call("POST", url, self.bb_headers, body)

    def open_pulls(self):
        pulls = []
        for page in range(1, MAX_PULL_PAGES + 1):
            batch = self.github(
                f"/repos/{self.repo}/pulls?state=open&per_page=100&page={page}"
            )
            pulls.extend(batch)
            if len(batch) < 100:
                break
        return pulls

    def invocations(self, sha):
        found, token = [], ""
        for _ in range(MAX_INVOCATION_PAGES):
            body = {"selector": {"commit_sha": sha}}
            if token:
                body["page_token"] = token
            reply = self.buildbuddy("GetInvocation", body)
            found.extend(reply.get("invocation") or [])
            token = reply.get("nextPageToken") or ""
            if not token or has_workflow_run(found, self.action):
                break
        return found

    def needs_run(self, sha):
        if has_workflow_run(self.invocations(sha), self.action):
            return False
        # A queued run has a pending status before BuildBuddy records it.
        statuses = self.github(
            f"/repos/{self.repo}/commits/{sha}/statuses?per_page=100"
        )
        return not has_status(statuses, self.action, self.creator)

    def kick(self, pr):
        body = {
            "repo_url": f"https://github.com/{self.repo}",
            "branch": pr["head"]["ref"],
            "commit_sha": pr["head"]["sha"],
            "action_names": [self.action],
            "async": True,
            # A manual run otherwise gets GIT_PR_NUMBER=0 and the head as its
            # base, so buildbuddy.yaml would skip its PR-only guards.
            "env": {
                "GIT_PR_NUMBER": str(pr["number"]),
                "GIT_BASE_BRANCH": pr["base"]["ref"],
            },
        }
        reply = self.buildbuddy("ExecuteWorkflow", body)
        statuses = reply.get("actionStatuses") or []
        # ExecuteWorkflow answers 200 when an action fails to start.
        failed = [s for s in statuses if (s.get("status") or {}).get("code")]
        if failed or not statuses:
            raise ValueError(f"{self.action} did not start: {failed or reply}")
        return [s.get("invocationId", "") for s in statuses]

    def run(self, now):
        kicked, errors = 0, 0
        try:
            pulls = self.open_pulls()
        except (HTTPError, OSError, ValueError) as e:
            # Unauthenticated reads share 60 requests an hour per egress IP.
            print(f"list open PRs: {type(e).__name__}: {e}", file=sys.stderr)
            return 1
        for pr in candidates(pulls, self.repo, now, self.quiet, self.max_age):
            if kicked >= self.max_kicks:
                print(f"stop: {self.max_kicks} runs started; the rest wait")
                break
            number, sha = pr["number"], pr["head"]["sha"]
            try:
                if not self.needs_run(sha):
                    continue
                if self.dry_run:
                    print(f"#{number} {sha[:12]}: no {self.action}; dry run")
                else:
                    ids = self.kick(pr)
                    print(f"#{number} {sha[:12]}: started {self.action} {ids}")
                kicked += 1
            except (HTTPError, OSError, ValueError, KeyError) as e:
                errors += 1
                print(f"#{number} {sha[:12]}: {type(e).__name__}: {e}", file=sys.stderr)
        print(f"done: {kicked} started, {errors} errors")
        return 1 if errors else 0


def main():
    kicker = Kicker(http_client(), os.environ)
    return kicker.run(datetime.now(timezone.utc))


if __name__ == "__main__":
    sys.exit(main())
