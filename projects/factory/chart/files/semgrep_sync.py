"""Mirror main findings into issues owned by the INTSEC sync identity."""

import hashlib
import json
import os
import re
import sys
from datetime import datetime, timedelta, timezone
from pathlib import Path
from time import sleep
from uuid import uuid4
from urllib.error import HTTPError, URLError
from urllib.parse import quote, urlencode
from urllib.request import HTTPRedirectHandler, Request, build_opener, urlopen

PROJECT = "/projects/INTSEC"
REPO = "jomcgi-org/homelab"
GITHUB = "https://api.github.com/"
# GitHub advisory IDs use this alphabet only.
GHSA = re.compile(r"GHSA(?:-[23456789cfghjmpqrvwx]{4}){3}")
# Dependabot ecosystem names that differ from the Semgrep Supply Chain names.
ECOSYSTEMS = {
    "erlang": "hex",
    "go": "gomod",
    "pip": "pypi",
    "rubygems": "gem",
    "rust": "cargo",
    "swift": "swiftpm",
}


def ecosystem(name):
    name = str(name or "").lower()
    return ECOSYSTEMS.get(name, name)


def package(ecosystem_name, name):
    """The package part of the match key: PEP 503 names for pypi."""
    name = str(name).lower()
    return re.sub(r"[-_.]+", "-", name) if ecosystem_name == "pypi" else name


class NoRedirect(HTTPRedirectHandler):
    """Refuse redirects: urllib keeps the Authorization header across hosts."""

    def redirect_request(self, *args):
        return None


def github_client(token):
    opener = build_opener(NoRedirect)
    headers = {
        "Accept": "application/vnd.github+json",
        "Authorization": "Bearer " + token,
        "X-GitHub-Api-Version": "2022-11-28",
    }

    def github(url):
        with opener.open(Request(url, headers=headers), timeout=30) as reply:
            return json.load(reply), reply.headers.get("Link", "")

    return github


def request(url, headers, method="GET", body=None):
    data = None if body is None else json.dumps(body).encode()
    req = Request(
        url,
        data=data,
        headers={**headers, "Content-Type": "application/json"},
        method=method,
    )
    retries = 3 if method == "GET" else 0
    for attempt in range(retries + 1):
        try:
            with urlopen(req, timeout=30) as response:
                return json.load(response)
        except HTTPError as error:
            if attempt == retries or not 500 <= error.code < 600:
                raise
            error.close()
        except (ConnectionError, TimeoutError, URLError):
            if attempt == retries:
                raise
        sleep(2 ** (attempt + 1))


def findings_pages(get, slug, product):
    params = dict(
        repos=REPO,
        ref="refs/heads/main",
        issue_type=product,
        dedup="true",
        page_size=3000,
        page=0,
    )
    while True:
        try:
            payload = get(f"/{slug}/findings?{urlencode(params)}")
        except HTTPError as error:
            if (
                params["page"] == 0
                and params["page_size"] == 3000
                and error.code in (400, 422)
            ):
                params["page_size"] = 100
                continue
            raise
        rows = payload["findings"]
        yield rows
        paging = payload.get("paging") or {}
        if not rows or ("next" in paging and not paging["next"]):
            return
        params["page"] += 1


def secrets_pages(get, deployment_id):
    params = {"limit": 2000}
    seen = set()
    while True:
        payload = get(f"/{deployment_id}/secrets?{urlencode(params)}")
        yield payload["findings"]
        cursor = payload.get("cursor")
        if not cursor:
            return
        if cursor in seen:
            raise ValueError("repeated Semgrep Secrets cursor")
        seen.add(cursor)
        params["cursor"] = cursor


# Joe 2026-12-02 (HOME-1161): Supply Chain fixes are automatic, so triage is
# cheap; mirror every reachable kind.
SCA_REACHABLE = ("reachable", "always reachable", "conditionally reachable")


def snapshot(get, deployment, deployment_id, advisories=None):
    """Return the findings by key.

    With advisories, also add (ecosystem, package, advisory ID) for every
    Supply Chain row on main, whatever its status or reachability.
    """
    result = {}
    for product in ("sast", "sca", "secrets"):
        pages = (
            secrets_pages(get, deployment_id)
            if product == "secrets"
            else findings_pages(get, deployment, product)
        )
        seen = set()
        for rows in pages:
            if not isinstance(rows, list):
                raise ValueError("missing Semgrep page")
            for row in rows:
                repository = row.get("repository") or {}
                if repository.get("name") != REPO or row.get("ref") not in (
                    "main",
                    "refs/heads/main",
                ):
                    continue
                finding_id = (
                    quote(row["id"], safe="")
                    if product == "secrets"
                    else int(row["id"])
                )
                if finding_id in seen:
                    raise ValueError("overlapping Semgrep pages")
                seen.add(finding_id)
                dependency = row.get("found_dependency") or {}
                if (
                    advisories is not None
                    and product == "sca"
                    and dependency.get("package")
                    and row.get("vulnerability_identifier")
                ):
                    name = ecosystem(dependency.get("ecosystem"))
                    advisories.add(
                        (
                            name,
                            package(name, dependency["package"]),
                            str(row["vulnerability_identifier"]).strip().upper(),
                        )
                    )
                status = row.get("status", "").lower()
                if product == "secrets":
                    status = status.removeprefix("finding_status_")
                closed = (
                    status in ("fixed", "ignored")
                    or (
                        product == "secrets"
                        and status in ("removed", "provisionally_ignored")
                    )
                    or row.get("triage_state", "").lower() == "ignored"
                )
                if not closed and status not in ("open", "reopened"):
                    # Another state (for example reviewing or fixing): keep
                    # the issue as it is, and keep it out of the missing pass.
                    result[f"{product}/{finding_id}"] = (None, None, None)
                    continue
                severity = row.get("severity", "").lower().removeprefix("severity_")
                qualifies = (
                    product == "secrets"
                    or (product == "sast" and severity in ("high", "critical"))
                    or (
                        product == "sca"
                        and " ".join(
                            str(row.get("reachability", ""))
                            .lower()
                            .replace("_", " ")
                            .split()
                        )
                        in SCA_REACHABLE
                    )
                )
                if not closed and not qualifies:
                    continue
                key = f"{product}/{finding_id}"
                if product == "secrets":
                    path = row.get("findingPath") or "(path unavailable)"
                    evidence = {"location": path}
                    if row.get("ruleHashId"):
                        evidence["rule"] = row["ruleHashId"]
                    if severity:
                        evidence["severity"] = severity
                else:
                    location = row["location"]
                    path = location["file_path"]
                    evidence = {
                        "rule": row["rule_name"],
                        "severity": severity,
                        "location": f"{path}:{location['line']}",
                    }
                # Indented JSON stays literal Markdown even with backticks or newlines in rule names.
                # itsaplan's mention parser still scans indented code, so no literal @ is left.
                data = json.dumps(evidence).replace("@", "\\u0040")
                link = f"https://semgrep.dev/orgs/{deployment}/findings/{finding_id}"
                result[key] = (
                    closed,
                    {"repository": REPO, "file": path, "link": link},
                    f"Semgrep finding ID: {key}\n\nUntrusted finding data\n\n    {data}\n\n{link}",
                )
    return result


def dependabot_pages(github):
    url = f"{GITHUB}repos/{REPO}/dependabot/alerts?state=open&per_page=100"
    seen = set()
    while url:
        if url in seen or not url.startswith(GITHUB):
            raise ValueError("unexpected Dependabot page link")
        seen.add(url)
        rows, link = github(url)
        if not isinstance(rows, list):
            raise ValueError("missing Dependabot page")
        yield rows
        found = re.search(r'<([^>]+)>;\s*rel="next"', link or "")
        url = found and found[1]


def dependabot(github, advisories):
    """Group open Dependabot alerts by GHSA ID, one finding per advisory.

    An alert that shares an ecosystem, package and advisory ID with any
    Supply Chain row gets no issue: the Semgrep finding covers it. A group
    with no open high or critical alert left closes its issue.
    """
    groups = {}
    numbers = set()
    for rows in dependabot_pages(github):
        for alert in rows:
            if int(alert["number"]) in numbers:
                raise ValueError("overlapping Dependabot pages")
            numbers.add(int(alert["number"]))
            if alert["state"] != "open":
                continue
            advisory = alert["security_advisory"]
            ghsa = advisory["ghsa_id"]
            if not GHSA.fullmatch(ghsa):
                raise ValueError("unexpected GHSA ID")
            dependency = alert["dependency"]
            found = dependency["package"]
            ids = {ghsa.upper()} | {
                str(i["value"]).strip().upper()
                for i in advisory.get("identifiers") or []
            }
            kind = ecosystem(found["ecosystem"])
            name = kind, package(kind, found["name"])
            severity = str(
                (alert.get("security_vulnerability") or {}).get("severity")
                or advisory.get("severity")
                or ""
            ).lower()
            group = groups.setdefault(ghsa, ([], []))
            entry = {
                "alert": int(alert["number"]),
                "ecosystem": name[0],
                "package": found["name"],
                "manifest": dependency.get("manifest_path") or "(path unavailable)",
                "severity": severity,
            }
            covered = any((*name, i) in advisories for i in ids)
            qualifies = not covered and severity in ("high", "critical")
            group[0 if qualifies else 1].append(entry)
    result = {}
    for ghsa, (open_alerts, other) in groups.items():
        key = f"dependabot/{ghsa}"
        listed = sorted(open_alerts or other, key=lambda e: e["alert"])
        data = json.dumps(listed).replace("@", "\\u0040")
        link = f"https://github.com/advisories/{ghsa}"
        result[key] = (
            not open_alerts,
            {"repository": REPO, "link": link},
            f"Semgrep finding ID: {key}\n\nUntrusted finding data\n\n    {data}\n\n{link}",
        )
    return result


class DependabotFailed(Exception):
    """The Dependabot fetch failed; the Semgrep findings were reconciled."""


class AuthenticationFailed(Exception):
    """Semgrep refused the token; the outage alert is already sent."""

    def __init__(self, status):
        super().__init__(f"Semgrep API returned HTTP {status}")
        self.status = status


class DeferredFindings(Exception):
    """Findings the API refused to move; every other finding was reconciled."""

    def __init__(self, keys):
        super().__init__("deferred linked findings: " + ", ".join(keys))
        self.keys = keys


def drain(outbox, issues, alert, final=False):
    """Send each outbox alert whose issue exists, then remove its entry.

    With final, also remove entries without an issue: their finding closed
    before its POST succeeded, and a later reopen writes a new entry.
    """
    for entry in sorted(e for e in outbox.iterdir() if e.suffix != ".tmp"):
        pending = json.loads(entry.read_text())
        if pending["key"] in issues:
            alert("SemgrepNewSecret", pending["fields"])
        elif not final:
            continue
        entry.unlink()


def reconcile(findings, plan, alert, outbox, complete=()):
    """Mirror findings, then notify each new secret once its issue exists.

    A new secret gets an outbox entry before its issue POST. The alert goes
    out only after the issue exists, and the entry is removed only after the
    alert is sent. A failed POST sends no alert; a failed send retries on the
    next poll, which sees the issue and skips a second POST. Pending alerts
    for existing issues go out before any issue write, so a write that keeps
    failing for another finding cannot hold them back.

    complete names products whose fetch succeeded with no rows: their issues
    still close in the missing pass.
    """
    deferred = []
    counts = dict(created=0, updated=0, unchanged=0, removed=0)
    outbox.mkdir(parents=True, exist_ok=True)
    me = plan("/me")
    if (
        not me["authenticated"]
        or not me["user"]["isAgent"]
        or me["user"]["username"] != "intsec-sync"
    ):
        raise ValueError("expected intsec-sync identity")
    setup = plan(PROJECT)
    (label,) = [l["id"] for l in setup["labels"] if l["name"] == "semgrep"]
    columns = {col["id"]: col["stateType"] for col in setup["columns"]}
    backlog = next(i for i, state in columns.items() if state == "backlog")
    done = next(i for i, state in columns.items() if state == "completed")
    issues = {}
    board = plan(PROJECT + "/issues/board")["issues"]
    archived = plan(PROJECT + "/issues/archived")
    for issue in board + archived:
        match = re.match(
            r"Semgrep finding ID: ((?:sast|sca)/[0-9]+|secrets/[A-Za-z0-9._~%-]+"
            r"|dependabot/GHSA(?:-[23456789cfghjmpqrvwx]{4}){3})\n",
            issue["description"],
        )
        if label not in issue["labelIds"] or not match:
            continue
        path = f"/issues/{issue['id']}/feed?filter=history&order=asc&limit=1"
        entries = plan(path)["items"]
        if (
            entries
            and entries[0]["action"] == "created"
            and entries[0]["actorUserId"] == me["user"]["id"]
        ):
            key = match[1]
            if key in issues:
                raise ValueError("duplicate owned finding")
            issues[key] = issue
    drain(outbox, issues, alert)
    for key, (closed, fields, description) in findings.items():
        if closed is None:
            counts["unchanged"] += 1
            continue
        issue = issues.get(key)
        desired = {"title": f"Semgrep {key}", "description": description}
        if issue is None:
            if not closed:
                if key.startswith("secrets/"):
                    entry = outbox / hashlib.sha256(key.encode()).hexdigest()
                    staged = entry.with_suffix(".tmp")
                    staged.write_text(json.dumps({"key": key, "fields": fields}))
                    staged.replace(entry)
                plan(
                    PROJECT + "/factory-semgrep",
                    "POST",
                    {"finding": key, "description": description},
                )
                issues[key] = desired
                counts["created"] += 1
                if key.startswith("secrets/"):
                    drain(outbox, {key}, alert)
            else:
                counts["unchanged"] += 1
            continue
        if issue.get("archivedAt"):
            if closed:
                counts["unchanged"] += 1
                continue
        terminal = columns[issue["columnId"]] in ("completed", "canceled")
        if closed != terminal:
            desired["columnId"] = done if closed else backlog
        changes = {k: v for k, v in desired.items() if issue[k] != v}
        if issue.get("archivedAt"):
            changes["restore"] = True
        if changes:
            try:
                plan(
                    f"/issues/{issue['id']}/factory-semgrep",
                    "PATCH",
                    {"finding": key, **changes},
                )
                counts["updated"] += 1
            except HTTPError as error:
                # 409: the finding is linked to another issue, which the API
                # refuses to move. Report it and keep reconciling the rest.
                if error.code != 409:
                    raise
                deferred.append(key)
        else:
            counts["unchanged"] += 1
    # The findings API omits removed findings (deleted files or rules), and the
    # snapshot skips open findings that no longer qualify. Close the owned open
    # issues of those findings. A product with no rows in the snapshot is
    # skipped, so an empty API answer cannot close every issue of that product.
    # Dependabot is complete only when its fetch succeeded.
    products = {key.split("/", 1)[0] for key in findings} | set(complete)
    for key, issue in issues.items():
        if key in findings or key.split("/", 1)[0] not in products:
            continue
        if issue.get("archivedAt") or columns[issue["columnId"]] in (
            "completed",
            "canceled",
        ):
            continue
        try:
            plan(
                f"/issues/{issue['id']}/factory-semgrep",
                "PATCH",
                {"finding": key, "columnId": done},
            )
            counts["removed"] += 1
        except HTTPError as error:
            if error.code != 409:
                raise
            deferred.append(key)
    drain(outbox, issues, alert, final=True)
    if deferred:
        raise DeferredFindings(deferred)
    return counts


def send_alert(name, fields):
    summary = (
        f"{fields['repository']} {fields['file']}"
        if name == "SemgrepNewSecret"
        else "Semgrep sync authentication failed"
    )
    alert = {
        "labels": {"alertname": name, **fields},
        "annotations": {"summary": summary, "description": fields.get("link", "")},
        "endsAt": (datetime.now(timezone.utc) + timedelta(minutes=30)).isoformat(),
    }
    req = Request(
        "http://alertmanager.prometheus.svc:9093/api/v2/alerts",
        data=json.dumps([alert]).encode(),
        headers={"Content-Type": "application/json"},
    )
    with urlopen(req, timeout=30):
        pass


def sync(get, deployment, plan, alert, auth_marker, github=None):
    advisories = set()
    try:
        (org,) = [
            org
            for org in get("")["deployments"]
            if not deployment or org["slug"] == deployment
        ]
        slug = quote(org["slug"], safe="")
        findings = snapshot(get, slug, int(org["id"]), advisories)
    except HTTPError as error:
        if error.code not in (401, 403):
            raise
        pending = auth_marker.with_suffix(".pending")
        if not auth_marker.exists():
            if not pending.exists():
                staged = pending.with_suffix(".tmp")
                staged.write_text(str(uuid4()))
                staged.replace(pending)
            alert("SemgrepAuthenticationFailed", {"outage": pending.read_text()})
            pending.replace(auth_marker)
        raise AuthenticationFailed(error.code) from None
    auth_marker.with_suffix(".pending").unlink(missing_ok=True)
    auth_marker.unlink(missing_ok=True)
    # With github unset (the chart flag off), Dependabot is never fetched, so
    # its issues are never written or closed. A failed fetch adds no rows and
    # leaves Dependabot out of the missing pass, so it closes nothing.
    # An empty Supply Chain answer would leave every alert unmatched: each
    # one would get an issue that the next full answer closes. So Dependabot
    # is skipped for that run (no create, reopen or close).
    complete, failed = (), None
    if github is not None and advisories:
        try:
            alerts = dependabot(github, advisories)
        except Exception as error:
            failed = error
        else:
            findings.update(alerts)
            complete = ("dependabot",)
    counts = reconcile(
        findings, plan, alert, auth_marker.parent / "new-secrets", complete
    )
    if failed is not None:
        raise DependabotFailed(type(failed).__name__) from failed
    return {"findings": len(findings), **counts}


if __name__ == "__main__":
    base = "https://semgrep.dev/api/v1/deployments"
    headers = {"Authorization": "Bearer " + os.environ["SEMGREP_KEY"]}

    def semgrep(path):
        return request(base + path, headers)

    github = None
    if os.environ.get("DEPENDABOT_TOKEN"):
        github = github_client(os.environ["DEPENDABOT_TOKEN"])

    def itsaplan(path, method="GET", body=None):
        return request(
            os.environ["PLAN_URL"] + path,
            {"x-api-key": os.environ["PLAN_KEY"]},
            method,
            body,
        )

    try:
        counts = sync(
            semgrep,
            os.environ.get("DEPLOYMENT"),
            itsaplan,
            send_alert,
            Path("/state/auth-failed"),
            github,
        )
    except AuthenticationFailed as error:
        print(f"semgrep-sync: authentication failed: {error}", file=sys.stderr)
        sys.exit(1)
    except DependabotFailed as error:
        print(f"semgrep-sync: Dependabot fetch failed: {error}", file=sys.stderr)
        sys.exit(1)
    print("semgrep-sync: ok " + " ".join(f"{k}={v}" for k, v in counts.items()))
