"""Mirror main findings into issues owned by the INTSEC sync identity.

../specs/README.md states the rules that this script keeps.
"""

import hashlib
import json
import os
import re
import sys
from contextlib import contextmanager
from datetime import datetime, timedelta, timezone
from pathlib import Path
from time import sleep, time
from uuid import UUID, uuid4
from urllib.error import HTTPError, URLError
from urllib.parse import quote, urlencode
from urllib.request import HTTPRedirectHandler, Request, build_opener

PROJECT = "/projects/INTSEC"
REPO = "jomcgi-org/homelab"
GITHUB = "https://api.github.com/"
# GitHub advisory IDs use this alphabet only.
GHSA = re.compile(r"GHSA(?:-[23456789cfghjmpqrvwx]{4}){3}")
# The tracker takes no other keys.
KEY = rf"(?:sast|sca)/[0-9]+|secrets/[A-Za-z0-9._~%-]+|dependabot/{GHSA.pattern}"
SEVERITIES = ("low", "medium", "high", "critical")
# Dependabot ecosystem names that differ from the Semgrep Supply Chain names.
ECOSYSTEMS = {
    "erlang": "hex",
    "go": "gomod",
    "pip": "pypi",
    "rubygems": "gem",
    "rust": "cargo",
    "swift": "swiftpm",
}
ALERTS = "http://alertmanager.prometheus.svc:9093/api/v2/alerts"
# An alert that Alertmanager held for this long counts as sent. That is true
# only on a route with a group for each alert and a group_wait of 30 s, which
# Alertmanager does not have now (../specs/README.md, A1).
GROUP_WAIT = timedelta(minutes=2)
# Longer than the gap between two runs, shorter than the 12 h repeat_interval.
ALERT_LIFE = timedelta(hours=6)
# Seconds. Runs start 15 minutes apart, but a failed run starts again at once
# and can get the same short listing.
POLL_GAP = 600


def ecosystem(name):
    name = str(name or "").lower()
    return ECOSYSTEMS.get(name, name)


def package(ecosystem_name, name):
    """The package part of the match key: PEP 503 names for pypi."""
    name = str(name).lower()
    return re.sub(r"[-_.]+", "-", name) if ecosystem_name == "pypi" else name


class NoRedirect(HTTPRedirectHandler):
    """Refuse redirects: urllib keeps the keys in the headers across hosts."""

    def redirect_request(self, *args):
        return None


urlopen = build_opener(NoRedirect).open


def github_client(token):
    headers = {
        "Accept": "application/vnd.github+json",
        "Authorization": "Bearer " + token,
        "X-GitHub-Api-Version": "2022-11-28",
    }

    def github(url):
        with urlopen(Request(url, headers=headers), timeout=30) as reply:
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
    retries = 3
    for attempt in range(retries + 1):
        wait = 2 ** (attempt + 1)
        try:
            with urlopen(req, timeout=30) as response:
                return json.load(response)
        except HTTPError as error:
            if error.code == 429:
                # The tracker counts the requests of each minute. This one had
                # no effect, so a write can go again too.
                wait = 60
            elif method != "GET" or not 500 <= error.code < 600:
                raise
            if attempt == retries:
                raise
            error.close()
        except (ConnectionError, TimeoutError, URLError):
            if method != "GET" or attempt == retries:
                raise
        sleep(wait)


def findings_pages(get, slug, product):
    params = dict(
        repos=REPO,
        ref="refs/heads/main",
        issue_type=product,
        dedup="true",
        page_size=3000,
        page=0,
    )
    empty = False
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
        # An empty page can have a next link. Two in a row end the listing.
        paging = payload.get("paging") or {}
        if not paging.get("next", rows) or (empty and not rows):
            return
        empty = not rows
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


def lower(value):
    """Old rows and broken scans have null in any field."""
    return str(value or "").lower()


def row_key(row, product):
    """Return the key of a finding on main, or None for another row."""
    repository = row.get("repository") or {}
    if repository.get("name") != REPO or row.get("ref") not in (
        "main",
        "refs/heads/main",
    ):
        return None
    number = quote(row["id"], safe="") if product == "secrets" else row["id"]
    key = f"{product}/{number}"
    if not re.fullmatch(KEY, key):
        raise ValueError("unexpected finding ID")
    return key


def read_finding(row, key, deployment):
    """Return (closed, alert fields, description), or None if no issue is due.

    closed is None for a state that leaves the issue as it is.
    """
    product, number = key.split("/", 1)
    status = lower(row.get("status")).removeprefix("finding_status_")
    severity = lower(row.get("severity")).removeprefix("severity_")
    closed = (
        status in ("fixed", "ignored")
        or (product == "secrets" and status in ("removed", "provisionally_ignored"))
        or lower(row.get("triage_state")) == "ignored"
    )
    if product == "secrets":
        # A secret in any other state can be live, also in an unknown one.
        path = str(row.get("findingPath") or "(path unavailable)")
        evidence = {"location": path}
        if row.get("ruleHashId"):
            evidence["rule"] = row["ruleHashId"]
        if severity:
            evidence["severity"] = severity
    else:
        if not closed and status not in ("open", "reopened"):
            return None, None, None  # for example reviewing or fixing
        if product == "sast" and not closed and severity not in SEVERITIES:
            raise ValueError("unexpected severity")  # it can be high
        reachability = " ".join(
            lower(row.get("reachability")).replace("_", " ").split()
        )
        qualifies = (
            severity in ("high", "critical")
            if product == "sast"
            else reachability in SCA_REACHABLE
        )
        if not closed and not qualifies:
            return None
        location = row.get("location") or {}
        path = str(location.get("file_path") or "(path unavailable)")
        line = location.get("line")
        evidence = {
            "rule": row.get("rule_name") or "(rule unavailable)",
            "severity": severity,
            "location": f"{path}:{line}" if line else path,
        }
    # Indented JSON stays literal Markdown even with backticks or newlines in rule names.
    # itsaplan's mention parser still scans indented code, so no literal @ is left.
    data = json.dumps(evidence).replace("@", "\\u0040")
    link = f"https://semgrep.dev/orgs/{deployment}/findings/{number}"
    return (
        closed,
        {"repository": REPO, "file": path, "link": link},
        f"Semgrep finding ID: {key}\n\nUntrusted finding data\n\n    {data}\n\n{link}",
    )


def snapshot(get, deployment, deployment_id, advisories, errors):
    """Return the findings by key, and the products with a usable listing.

    A row that this script cannot read goes to errors. Also add (ecosystem,
    package, advisory ID) to advisories for every Supply Chain row on main,
    whatever its status or reachability.
    """
    result, listed = {}, set()
    # Secrets go first, so slow writes for the others cannot use up the run.
    for product in ("secrets", "sast", "sca"):
        pages = (
            secrets_pages(get, deployment_id)
            if product == "secrets"
            else findings_pages(get, deployment, product)
        )
        seen, unnamed = set(), None
        for rows in pages:
            if not isinstance(rows, list):
                raise ValueError("missing Semgrep page")
            for row in rows:
                try:
                    key = row_key(row, product)
                except Exception as error:
                    # It can belong to any finding, so none of them is gone.
                    unnamed = error
                    continue
                if key is None:
                    continue
                if key in seen:
                    raise ValueError("overlapping Semgrep pages")
                seen.add(key)
                # A finding that this script cannot read keeps its issue as it is.
                result[key] = (None, None, None)
                with isolate(errors, key):
                    dependency = row.get("found_dependency") or {}
                    if (
                        product == "sca"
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
                    result[key] = read_finding(row, key, deployment)
        if unnamed:
            errors.append((product, unnamed))
        elif seen:
            listed.add(product)
    return {key: found for key, found in result.items() if found}, listed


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
            if severity not in SEVERITIES:
                raise ValueError("unexpected severity")  # it can be high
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


class AuthenticationFailed(Exception):
    """Semgrep refused the token; the outage alert is already sent."""

    def __init__(self, status):
        super().__init__(f"Semgrep API returned HTTP {status}")
        self.status = status


class AlertmanagerDown(Exception):
    """Alertmanager gave no answer. The other alerts wait for the next run."""


class FailedFindings(Exception):
    """What failed in this run, by key; every other finding was reconciled."""

    def __init__(self, errors):
        super().__init__("; ".join(f"{key}: {error!r}" for key, error in errors))
        self.keys = [key for key, _ in errors]


@contextmanager
def isolate(errors, key):
    """Keep an error for the end of the run, so one finding never stops another."""
    try:
        yield
    except Exception as error:
        errors.append((key, error))


def sync_folder(path):
    """Put new and removed names on the disk."""
    folder = os.open(path, os.O_RDONLY)
    try:
        os.fsync(folder)
    finally:
        os.close(folder)


def save(path, text):
    """Write a file so that a power loss leaves the old content or the new."""
    staged = path.with_suffix(".tmp")
    with staged.open("w") as file:
        file.write(text)
        file.flush()
        os.fsync(file.fileno())
    staged.replace(path)
    sync_folder(path.parent)


def outbox_entry(outbox, key):
    return outbox / hashlib.sha256(key.encode()).hexdigest()


def drain(outbox, keys, alert, errors):
    """Send the alert of each key that has an outbox entry.

    keys are findings whose issue exists. An entry goes away only when its
    alert went out, so each run sends it again until then. An entry without
    an issue stays: a POST that failed here can still commit.
    """
    for key in keys:
        if any(isinstance(error, AlertmanagerDown) for _, error in errors):
            return
        entry = outbox_entry(outbox, key)
        try:
            fields = json.loads(entry.read_text())["fields"]
        except FileNotFoundError:
            continue
        except Exception:
            # The entry is damaged, but its name proves that an alert is due.
            fields = {"repository": REPO, "file": key}
        with isolate(errors, key):
            if alert("SemgrepNewSecret", fields):
                entry.unlink(missing_ok=True)


def reconcile(findings, plan, alert, outbox, listed, errors, start):
    """Mirror findings, then notify each new secret once its issue exists.

    A new secret gets an outbox entry before its issue POST, and its alert
    goes out only after the issue exists. Alerts for existing issues go out
    before any issue write. A write that fails goes to errors with its key.

    listed has the products with a usable listing. Only their issues close on
    a missing row. start is the time before the run read the listings.
    """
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

    def closed_column(issue):
        return columns[issue["columnId"]] in ("completed", "canceled")

    def is_open(issue):
        return not issue.get("archivedAt") and not closed_column(issue)

    def patch(key, issue, changes, count):
        # The API refuses to move an issue that is linked to another one (409).
        with isolate(errors, key):
            plan(
                f"/issues/{issue['id']}/factory-semgrep",
                "PATCH",
                {"finding": key, **changes},
            )
            counts[count] += 1

    owned = {}
    board = plan(PROJECT + "/issues/board")["issues"]
    archived = plan(PROJECT + "/issues/archived")
    for issue in board + archived:
        match = re.match(rf"Semgrep finding ID: ({KEY})\n", issue["description"])
        if label not in issue["labelIds"] or not match:
            continue
        path = f"/issues/{issue['id']}/feed?filter=history&order=asc&limit=1"
        entries = plan(path)["items"]
        if (
            entries
            and entries[0]["action"] == "created"
            and entries[0]["actorUserId"] == me["user"]["id"]
        ):
            owned.setdefault(match[1], []).append(issue)
    # Two runs that overlap, or a POST that commits late, give one finding two
    # issues. The open, oldest one counts, and the other open ones close.
    issues, twins = {}, []
    for key, same in owned.items():
        same.sort(key=lambda i: (not is_open(i), bool(i.get("archivedAt")), i["id"]))
        issues[key] = same[0]
        twins += [(key, twin) for twin in same[1:] if is_open(twin)]

    # A listing can miss rows. A change that rests on a missing row waits until
    # two polls, POLL_GAP apart, and each poll between them agree. A finding
    # that is gone closes its issue. A Dependabot issue opens for a high alert
    # that no Supply Chain row covers, and closes when no such alert is left.
    guesses = {
        key: "close"
        for key, issue in issues.items()
        if key not in findings and key.split("/", 1)[0] in listed and is_open(issue)
    }
    for key, (closed, _, _) in findings.items():
        if key.startswith("dependabot/"):
            if closed == (key in issues and is_open(issues[key])):
                guesses[key] = "close" if closed else "open"
    record = outbox.parent / "guesses.json"
    try:
        since = {
            key: end
            for key, (guess, end) in json.loads(record.read_text()).items()
            if guess == guesses.get(key) and end <= start
        }
    except Exception:
        since = {}  # a lost or damaged record only delays these changes
    agreed = set()
    with isolate(errors, record.name):
        # Before any write, and the old record goes first: a run that fails or
        # stops early cannot leave the guesses of an older poll. The sync also
        # keeps the outbox folder itself.
        record.unlink(missing_ok=True)
        sync_folder(record.parent)
        # The time is after the reads of a poll, so slow reads are no gap.
        polls = {key: (guess, since.get(key, time())) for key, guess in guesses.items()}
        save(record, json.dumps(polls))
        agreed = {key for key, end in since.items() if start - end >= POLL_GAP}

    drain(outbox, issues, alert, errors)
    for key, (closed, fields, description) in findings.items():
        issue = issues.get(key)
        # An entry without an issue owes an alert, also when the secret is fixed
        # by now. Its issue comes first, and the next run closes it.
        owed = issue is None and outbox_entry(outbox, key).exists()
        if (
            closed is None
            or (key in guesses and key not in agreed)
            or (closed and not owed and (issue is None or issue.get("archivedAt")))
        ):
            counts["unchanged"] += 1
            continue
        desired = {"title": f"Semgrep {key}", "description": description}
        if issue is None:
            with isolate(errors, key):
                if key.startswith("secrets/"):
                    save(
                        outbox_entry(outbox, key),
                        json.dumps({"key": key, "fields": fields}),
                    )
                plan(
                    PROJECT + "/factory-semgrep",
                    "POST",
                    {"finding": key, "description": description},
                )
                counts["created"] += 1
                drain(outbox, [key], alert, errors)
            continue
        if closed != closed_column(issue):
            desired["columnId"] = done if closed else backlog
        changes = {k: v for k, v in desired.items() if issue[k] != v}
        if issue.get("archivedAt"):
            changes["restore"] = True
        if changes:
            patch(key, issue, changes, "updated")
        else:
            counts["unchanged"] += 1
    # The findings API omits removed findings (deleted files or rules), and the
    # snapshot skips open findings that no longer qualify.
    for key in guesses:
        if key in agreed and key not in findings:
            patch(key, issues[key], {"columnId": done}, "removed")
    for key, twin in twins:
        patch(key, twin, {"columnId": done}, "removed")
    return counts


def alertmanager(request):
    try:
        with urlopen(request, timeout=30) as reply:
            return reply.read()
    except HTTPError:
        raise  # an answer, for this alert only
    except OSError as error:
        raise AlertmanagerDown(str(error)) from error


def send_alert(name, fields):
    """Give Alertmanager an alert. Return True when the alert went out.

    Alertmanager keeps alerts in memory only, so a restart before it told
    Discord loses one that it accepted. The caller sends an alert again until
    Alertmanager held it for GROUP_WAIT.
    """
    labels = {"alertname": name, **fields}
    now = datetime.now(timezone.utc)
    query = urlencode({"filter": f'alertname="{name}"'})
    for held in json.loads(alertmanager(f"{ALERTS}?{query}")):
        if held["labels"] == labels:
            return now - datetime.fromisoformat(held["updatedAt"]) > GROUP_WAIT
    summary = (
        f"{fields['repository']} {fields['file']}"
        if name == "SemgrepNewSecret"
        else "Semgrep sync authentication failed"
    )
    alert = {
        "labels": labels,
        "annotations": {"summary": summary, "description": fields.get("link", "")},
        "startsAt": now.isoformat(),
        "endsAt": (now + ALERT_LIFE).isoformat(),
    }
    alertmanager(
        Request(
            ALERTS,
            data=json.dumps([alert]).encode(),
            headers={"Content-Type": "application/json"},
        )
    )
    return False


def sync(get, deployment, plan, alert, auth_marker, github=None):
    advisories, errors, start = set(), [], time()
    try:
        (org,) = [
            org
            for org in get("")["deployments"]
            if not deployment or org["slug"] == deployment
        ]
        slug = quote(org["slug"], safe="")
        findings, listed = snapshot(get, slug, int(org["id"]), advisories, errors)
    except HTTPError as error:
        if error.code not in (401, 403):
            raise
        pending = auth_marker.with_suffix(".pending")
        if not auth_marker.exists():
            try:
                outage = str(UUID(pending.read_text()))
            except (OSError, ValueError):
                outage = str(uuid4())  # a new outage, or a damaged file
                save(pending, outage)
            if alert("SemgrepAuthenticationFailed", {"outage": outage}):
                pending.replace(auth_marker)
        raise AuthenticationFailed(error.code) from None
    auth_marker.with_suffix(".pending").unlink(missing_ok=True)
    auth_marker.unlink(missing_ok=True)
    # With github unset (the chart flag off), or after a failed fetch, each
    # Dependabot issue stays as it is, and only its open twins close.
    # An empty Supply Chain answer would leave every alert unmatched: each
    # one would get an issue that the next full answer closes. A row that this
    # script cannot read can cover any alert. So both skip Dependabot too.
    unread = any(key.startswith("sca") for key, _ in errors)
    if github is not None and advisories and not unread:
        with isolate(errors, "dependabot"):
            findings.update(dependabot(github, advisories))
            listed.add("dependabot")
    outbox = auth_marker.parent / "new-secrets"
    counts = reconcile(findings, plan, alert, outbox, listed, errors, start)
    if errors:
        raise FailedFindings(errors) from errors[0][1]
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
    print("semgrep-sync: ok " + " ".join(f"{k}={v}" for k, v in counts.items()))
