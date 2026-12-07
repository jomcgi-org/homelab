"""The itsaplan client of feedback filing: create a HOME issue, read states.

The API calls the factory's itsaplan api inside the cluster with the key of
the scoped agent grimoire-feedback. That agent has work_items read and create
in one project, and nothing else. The factory chart's itsaplan bootstrap
mints the key and writes it into the grimoire namespace (HOME-1859).
"""

import os
import re
import time
from dataclasses import dataclass
from typing import Literal

import httpx

IssueState = Literal["open", "completed", "not_planned"]
TIMEOUT = httpx.Timeout(10.0)
# One refresh stops reading after this many seconds; the rest wait for the next.
REFRESH_BUDGET = 15.0
DEFAULT_PROJECT = "HOME"
DEFAULT_WEB_URL = "https://factory-plan.jomcgi.dev/factory"


@dataclass(frozen=True)
class TrackerIssue:
    id: int
    number: int
    key: str


def project_key() -> str:
    return os.environ.get("GRIMOIRE_FEEDBACK_PROJECT", DEFAULT_PROJECT)


def issue_url(number: int) -> str:
    """The issue's page in the itsaplan web app, behind Authentik."""
    base = os.environ.get("ITSAPLAN_WEB_URL", DEFAULT_WEB_URL).rstrip("/")
    return f"{base}/issue/{project_key()}-{number}"


def _key() -> str:
    """Read the key on each call, so a rotated Secret applies without a restart."""
    path = os.environ.get("ITSAPLAN_KEY_FILE")
    if path:
        try:
            with open(path, encoding="utf-8") as handle:
                return handle.read().strip()
        except OSError:
            return ""
    return os.environ.get("ITSAPLAN_KEY", "")


def _client() -> httpx.Client:
    url = os.environ.get("ITSAPLAN_URL", "")
    key = _key()
    if not url or not key:
        raise ValueError("itsaplan is not configured")
    return httpx.Client(
        base_url=url.rstrip("/"),
        headers={"x-api-key": key},
        timeout=TIMEOUT,
        follow_redirects=False,
    )


def _json(response: httpx.Response):
    response.raise_for_status()
    return response.json()


def _project(client: httpx.Client, key: str) -> dict:
    data = _json(client.get(f"/projects/{key}"))
    if not isinstance(data, dict) or data.get("project", {}).get("key") != key:
        raise ValueError("itsaplan returned another project")
    return data


def _label_ids(labels: list[dict], names: list[str]) -> list[int]:
    """Resolve each name exactly, else by one case-insensitive match."""
    ids = []
    for name in names:
        exact = [entry["id"] for entry in labels if entry["name"] == name]
        loose = [
            entry["id"] for entry in labels if entry["name"].lower() == name.lower()
        ]
        found = exact or loose
        if len(found) != 1:
            raise ValueError(f"itsaplan label {name!r} is missing or ambiguous")
        ids.append(found[0])
    return ids


def create_issue(title: str, description: str, labels: list[str]) -> TrackerIssue:
    """Create one issue in the project's backlog column, with the labels.

    The project's labels must exist: the bootstrap creates them. A missing
    label stops the filing, so no issue is created without them.
    """
    key = project_key()
    with _client() as client:
        project = _project(client, key)
        backlog = sorted(
            (c for c in project["columns"] if c["stateType"] == "backlog"),
            key=lambda c: c["position"],
        )
        if not backlog:
            raise ValueError("itsaplan project has no backlog column")
        body = {
            "title": title,
            "description": description,
            "columnId": backlog[0]["id"],
            "labelIds": _label_ids(project["labels"], labels),
        }
        created = _json(client.post(f"/projects/{key}/issues", json=body))
    identifier = created.get("identifier") if isinstance(created, dict) else None
    match = re.fullmatch(rf"{re.escape(key)}-([1-9][0-9]*)", identifier or "")
    issue_id = created.get("id") if isinstance(created, dict) else None
    if not match or not isinstance(issue_id, int) or issue_id <= 0:
        raise ValueError("itsaplan issue response had an unexpected shape")
    return TrackerIssue(id=issue_id, number=int(match.group(1)), key=identifier)


def issue_states(ids: list[int]) -> dict[int, IssueState]:
    """Read each issue's column: Done is completed, Canceled is not_planned.

    An issue that cannot be read (deleted, moved, refused) is left out, so its
    stored state stays and the others still update. A transport error, or the
    time budget, stops the reads and keeps what was read so far.
    """
    if not ids:
        return {}
    states: dict[int, IssueState] = {}
    deadline = time.monotonic() + REFRESH_BUDGET
    with _client() as client:
        columns = {
            c["id"]: c["stateType"] for c in _project(client, project_key())["columns"]
        }
        for issue_id in ids:
            if time.monotonic() > deadline:
                break
            try:
                response = client.get(f"/issues/{issue_id}")
            except httpx.TransportError:
                break
            if not response.is_success:
                continue
            try:
                issue = response.json()
            except ValueError:
                continue
            if not isinstance(issue, dict):
                continue
            kind = columns.get(issue.get("columnId"))
            if kind == "completed":
                states[issue_id] = "completed"
            elif kind == "canceled":
                states[issue_id] = "not_planned"
            else:
                states[issue_id] = "open"
    return states
