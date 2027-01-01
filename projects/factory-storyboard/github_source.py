"""Read the pull requests that GitHub shows to everyone.

The facts stay in one JSON object in a private bucket. The title and the text
of a pull request name its issues; the text itself is never kept. Each field of
an answer is untrusted input.
"""

from collections import defaultdict
from dataclasses import asdict, dataclass
from datetime import date, datetime, timedelta, timezone
from http.client import HTTPException
import json
import logging
from pathlib import Path
import re
import ssl
import time
from urllib.error import HTTPError
from urllib.request import (
    HTTPRedirectHandler,
    HTTPSHandler,
    Request,
    build_opener,
)

LOG = logging.getLogger(__name__)
# The root logger of the publisher shows warnings only.
LOG.setLevel(logging.INFO)

API = "https://api.github.com"
STATE_KEY = "github-pulls.json"
STATE_VERSION = 1
READ_EVERY = timedelta(minutes=15)
MAX_WAIT = timedelta(days=1)
MAX_REQUESTS = 10
PAGE_SIZE = 50
# The longest text has 65,536 characters. A character can take six bytes in
# JSON, so such a text has 393 KB. A page of 50 has 19.7 MB of them, and this
# limit of 33.5 MB leaves 277 KB for the other fields of each pull request.
# The sum uses two facts about GitHub: the limit of a text is in characters,
# and a character outside the first plane comes as four bytes of UTF-8.
MAX_BYTES = 32 * 1024 * 1024
MAX_TITLE = 256
MAX_NUMBER = 2**53 - 1
REQUEST_SECONDS = 15
READ_SECONDS = 60
# Each pass reads a little past its cursor. Two changes can have the same
# second, and GitHub can show a change some time after its update time.
OVERLAP = timedelta(minutes=10)

# The grammar of ClosingKeys in projects/factory/v2/worker/schedules/
# session_merge.go. The classes are those of Go: its \s has no \v, and its
# TrimSpace has no \x1c to \x1f.
_S = r"[\t\n\f\r ]"
_KEY = r"[A-Z][A-Z0-9]*-[1-9][0-9]*"
_CLOSES = re.compile(
    rf"Closes:?{_S}+({_KEY}(?:{_S}*,{_S}*{_KEY})*)\.?(?:{_S}+(Refs\b.*))?", re.ASCII
)
_REFS = re.compile(rf"Refs:?{_S}")
_KEYS = re.compile(rf"\b{_KEY}\b", re.ASCII)
_GO_SPACE = (
    "\t\n\v\f\r \x85\xa0\u1680\u2000\u2001\u2002\u2003\u2004"
    "\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"
)
_EXPERIMENT = re.compile(r"factory/exp-(home-[1-9][0-9]*)-[a-f0-9]+")
_TIME = re.compile(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z")


class StateError(RuntimeError):
    """The private state cannot be read or written, so the cycle fails."""


class Unavailable(Exception):
    """GitHub gave no usable answer. It never carries text of the answer.

    The reason is a kind of failure, a number and the class of the error.
    """

    def __init__(self, reason, until=None):
        super().__init__(reason)
        self.until = until


@dataclass(frozen=True)
class Settings:
    repository: str
    project: str
    authors: tuple
    since: str


def settings(environ):
    """Read the settings. A missing or a wrong one fails the cycle by name."""

    def text(name):
        value = environ.get(name, "").strip()
        if not value:
            raise RuntimeError(f"{name} is not set")
        return value

    repository = text("GITHUB_REPOSITORY")
    if not re.fullmatch(r"[A-Za-z0-9-]+/[A-Za-z0-9._-]+", repository):
        raise RuntimeError("GITHUB_REPOSITORY is not owner/name")
    authors = {login.strip().lower() for login in text("GITHUB_AUTHORS").split(",")}
    if not authors - {""}:
        raise RuntimeError("GITHUB_AUTHORS has no login")
    try:
        since = date.fromisoformat(text("GITHUB_SINCE"))
    except ValueError:
        raise RuntimeError("GITHUB_SINCE is not a date") from None
    return Settings(
        repository=repository,
        project=text("PUBLIC_PROJECT"),
        authors=tuple(sorted(authors - {""})),
        since=f"{since.isoformat()}T00:00:00Z",
    )


def closing_keys(*texts):
    """Return the keys that `Closes` lines name, and the other `Refs` keys."""
    closes, refs = [], []
    for text in texts:
        fenced = False
        for line in text.replace("\r\n", "\n").split("\n"):
            line = line.strip(_GO_SPACE)
            if line.startswith(("```", "~~~")):
                fenced = not fenced
            elif fenced:
                continue
            elif match := _CLOSES.fullmatch(line):
                closes += _KEYS.findall(match[1])
                refs += _KEYS.findall(match[2] or "")
            elif _REFS.match(line):
                refs += _KEYS.findall(line)
    closes = list(dict.fromkeys(closes))
    return closes, [key for key in dict.fromkeys(refs) if key not in closes]


def named_keys(project, *texts):
    """Return each key of the project that a text names in any place or case."""
    pattern = re.compile(
        rf"(?<![A-Za-z0-9]){re.escape(project)}-0*([1-9][0-9]*)", re.ASCII | re.I
    )
    return {f"{project}-{n}" for text in texts for n in pattern.findall(text)}


def _typed(value, *kinds):
    if type(value) not in kinds:
        raise TypeError("unexpected type")
    return value


def _utc(value):
    """Check a time of GitHub. All have one form, so they compare as text."""
    if not _TIME.fullmatch(_typed(value, str)):
        raise ValueError("unexpected time")
    datetime.fromisoformat(value)
    return value


def _pull(item, chosen):
    """Return the number, the update time and the fact, or None for no source."""
    number = _typed(item["number"], int)
    if not 1 <= number <= MAX_NUMBER or item["state"] not in ("open", "closed"):
        raise ValueError("unexpected pull request")
    title = _typed(item["title"], str)
    text = _typed(item["body"], str, type(None)) or ""
    draft = _typed(item.get("draft", False), bool)
    opened, updated = _utc(item["created_at"]), _utc(item["updated_at"])
    merged = None if item["merged_at"] is None else _utc(item["merged_at"])
    # GitHub gives null for a deleted account and for a deleted fork.
    author = "" if item["user"] is None else _typed(item["user"]["login"], str)
    base, head = item["base"], item["head"]["repo"]
    home = _typed(base["repo"]["id"], int)
    own = head is not None and _typed(head["id"], int) == home
    closes = [
        key
        for key in closing_keys(title, text)[0]
        if key.startswith(chosen.project + "-")
    ]
    branch = item["head"].get("ref", "")
    experiment = _EXPERIMENT.fullmatch(branch) if chosen.project == "HOME" else None
    # Closed experiments stay out of the story's list of open and merged work.
    if not (merged >= chosen.since if merged else item["state"] == "open"):
        closes = []
    # invariant: HOME-2722-1
    if not (
        _typed(base["ref"], str) == "main"
        and own
        and author.lower() in chosen.authors
        and (closes or experiment)
    ):
        return number, updated, None
    # A lone surrogate is valid JSON, but no public object can hold it.
    title = title.encode("utf-8", "replace").decode()
    names = named_keys(chosen.project, title, text) | set(closes)
    extra = {}
    if experiment:
        names.add(experiment[1].upper())
        extra = dict(
            headRefName=branch,
            state="merged" if merged else item["state"],
            createdAt=opened,
            closedAt=_utc(item["closed_at"]) if item.get("closed_at") else None,
        )
    # The text gives its issue keys only.
    # invariant: HOME-2722-3
    return (
        number,
        updated,
        dict(
            title=" ".join(title.split())[:MAX_TITLE],
            draft=draft,
            openedAt=opened,
            mergedAt=merged,
            updatedAt=updated,
            author=author,
            closes=closes,
            names=sorted(names),
            **extra,
        ),
    )


class _NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def _trust():
    """Return a TLS context that checks the certificate and the host name.

    The image of the publisher has no CA certificates of the system. botocore
    has a CA file, and the publisher needs that package for its buckets.
    """
    import botocore

    return ssl.create_default_context(
        cafile=Path(botocore.__file__).with_name("cacert.pem")
    )


def _until(headers, now):
    """Return the time before which GitHub wants no request, if it gave one."""

    def number(name):
        value = headers.get(name) or ""
        return int(value) if re.fullmatch(r"[0-9]{1,11}", value) else None

    if (seconds := number("retry-after")) is not None:
        until = now + timedelta(seconds=min(seconds, MAX_WAIT.total_seconds()))
    elif number("x-ratelimit-remaining") == 0 and (
        reset := number("x-ratelimit-reset")
    ):
        until = datetime.fromtimestamp(reset, timezone.utc)
    else:
        return None
    return min(until, now + MAX_WAIT)


def _lost(error):
    """Name the kind of a failed connection. The text of the error stays out."""
    # urllib wraps the error of a connection.
    cause = getattr(error, "reason", None)
    if isinstance(cause, Exception):
        error = cause
    if isinstance(error, TimeoutError):
        kind = f"time limit of {REQUEST_SECONDS} seconds"
    else:
        number = getattr(error, "verify_code", None) or getattr(error, "errno", None)
        # The CA file is the only file that a connection reads.
        tls = isinstance(error, (ssl.SSLError, FileNotFoundError))
        kind = f"{'TLS' if tls else 'connection'} error {number or 0}"
    return Unavailable(f"{kind} ({type(error).__name__})")


def fetch(chosen, page, now, deadline):
    """Return one page of pull requests, the last changed first."""
    request = Request(
        f"{API}/repos/{chosen.repository}/pulls?state=all&sort=updated"
        f"&direction=desc&per_page={PAGE_SIZE}&page={page}",
        headers={
            "Accept": "application/vnd.github+json",
            "User-Agent": "factory-storyboard",
            "X-GitHub-Api-Version": "2022-11-28",
        },
    )
    body = bytearray()
    try:
        opener = build_opener(_NoRedirect(), HTTPSHandler(context=_trust()))
        with opener.open(request, timeout=REQUEST_SECONDS) as response:
            if response.status != 200:
                raise Unavailable(f"HTTP status {response.status}")
            while chunk := response.read1(65536):
                body += chunk
                if len(body) > MAX_BYTES:
                    raise Unavailable(f"size limit of {MAX_BYTES} bytes")
                if time.monotonic() > deadline:
                    raise Unavailable(f"time limit of {READ_SECONDS} seconds")
    except HTTPError as error:
        with error:
            raise Unavailable(
                f"HTTP status {error.code} (HTTPError)", _until(error.headers, now)
            ) from None
    except (OSError, HTTPException) as error:
        raise _lost(error) from None
    try:
        return [_pull(item, chosen) for item in _typed(json.loads(body), list)]
    except (ValueError, TypeError, KeyError, AttributeError, RecursionError) as error:
        name = type(error).__name__
        raise Unavailable(f"wrong form in {len(body)} bytes ({name})") from None


def _record_pulls(state, pulls, floor):
    for number, updated, fact in pulls:
        key = str(number)
        known = state["pulls"].get(key) or state["experimentPulls"].get(key)
        if updated < floor or (known and updated < known["updatedAt"]):
            continue
        state["pulls"].pop(key, None)
        state["experimentPulls"].pop(key, None)
        if fact:
            # Older publishers require a Closes line on each entry in pulls.
            table = "pulls" if fact["closes"] else "experimentPulls"
            state[table][key] = fact


def _read_backfill(state, chosen, now, deadline, budget):
    """Continue the one-time experiment backfill without moving the story cursor."""
    backfill = state.get("experimentPass")
    if backfill is None or budget <= 0:
        return 0, None
    first, floor = backfill["page"], backfill["floor"]
    for page in range(first, first + budget):
        if time.monotonic() > deadline:
            return page - first, None
        try:
            pulls = fetch(chosen, page, now, deadline)
        except Unavailable as fault:
            return page - first, fault
        _record_pulls(state, pulls, floor)
        if not pulls or pulls[-1][1] < floor:
            state["experimentPass"] = None
            state["experimentsComplete"] = True
            return page - first + 1, None
        state["experimentPass"] = dict(page=max(page, first + 1), floor=floor)
    return budget, None


def _read(state, chosen, now):
    """Read at most ten pages, and go on where the last read stopped.

    Return the number of pages, and the fault that stopped the read or None.

    A pass goes from the newest change down to the cursor. A pull request that
    changes meanwhile moves to the top, so the others only move down and the
    pass meets each of them. The next pass gets the one that changed.

    Pull requests can also leave the list, and then the later ones move up. So
    a read starts one page early, with the last page of the read before. This
    covers one page of pull requests that leave between two reads. It does not
    cover more of them, or one that leaves between two requests of a read. A
    read that got one page only goes on with the next page, so that each read
    gets further.
    """
    deadline = time.monotonic() + READ_SECONDS
    cursor = datetime.fromisoformat(state["cursor"])
    floor = max(chosen.since, _stamp(cursor - OVERLAP))
    current = state["pass"] or dict(page=1, newest=None)
    first, newest = current["page"], current["newest"]
    for page in range(first, first + MAX_REQUESTS):
        if time.monotonic() > deadline:
            return page - first, None
        try:
            pulls = fetch(chosen, page, now, deadline)
        except Unavailable as fault:
            return page - first, fault
        if newest is None:
            # A time after now would hide each later change.
            newest = min(pulls[0][1], _stamp(now)) if pulls else state["cursor"]
            newest = max(newest, state["cursor"])
        _record_pulls(state, pulls, floor)
        if not pulls or pulls[-1][1] < floor:
            state.update(
                {
                    "cursor": newest,
                    "pass": None,
                    "complete": True,
                }
            )
            if state.get("experimentPass") is None:
                state["experimentsComplete"] = True
            used = page - first + 1
            extra, fault = _read_backfill(
                state, chosen, now, deadline, MAX_REQUESTS - used
            )
            return used + extra, fault
        state["pass"] = dict(page=max(page, first + 1), newest=newest)
    return MAX_REQUESTS, None


def _stamp(at):
    return at.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def _all_pulls(state):
    return _typed(state["pulls"], dict) | _typed(state.get("experimentPulls", {}), dict)


def _check(state):
    """Raise for a state that this code did not write."""
    if state["version"] != STATE_VERSION:
        raise ValueError("unknown version")
    _typed(state["settings"], dict)
    _typed(state["complete"], bool)
    _utc(state["cursor"])
    if datetime.fromisoformat(state["nextRead"]).tzinfo is None:
        raise ValueError("time without a zone")
    if state["pass"] is not None:
        _utc(state["pass"]["newest"])
        if _typed(state["pass"]["page"], int) < 1:
            raise ValueError("unknown page")
    _typed(state.get("experimentsComplete", False), bool)
    if state.get("experimentPass") is not None:
        _utc(state["experimentPass"]["floor"])
        if _typed(state["experimentPass"]["page"], int) < 1:
            raise ValueError("unknown backfill page")
    for number, fact in _all_pulls(state).items():
        if not re.fullmatch(r"[1-9][0-9]{0,15}", number):
            raise ValueError("unknown number")
        _typed(fact["title"], str)
        _typed(fact["author"], str)
        _typed(fact["draft"], bool)
        for name in ("openedAt", "updatedAt"):
            _utc(fact[name])
        if fact["mergedAt"] is not None:
            _utc(fact["mergedAt"])
        keys = [_typed(key, str) for key in _typed(fact["names"], list)]
        if "headRefName" in fact:
            match = _EXPERIMENT.fullmatch(fact["headRefName"])
            if not match or match[1].upper() not in keys:
                raise ValueError("unknown experiment branch")
            if fact["state"] not in ("merged", "closed", "open"):
                raise ValueError("unknown experiment state")
            _utc(fact["createdAt"])
            if fact["closedAt"] is not None:
                _utc(fact["closedAt"])
        elif not fact["closes"]:
            raise ValueError("no issue")
        if not set(keys).issuperset(_typed(fact["closes"], list)):
            raise ValueError("unknown keys")


def _stored(store, bucket):
    """Return the state of the bucket, or None when it has none."""
    try:
        body = store.get_object(Bucket=bucket, Key=STATE_KEY)["Body"].read()
    except store.exceptions.NoSuchKey:
        return None
    except Exception as error:
        raise StateError("the store of the GitHub state did not answer") from error
    try:
        state = json.loads(body)
        _check(state)
    except (ValueError, TypeError, KeyError, AttributeError, RecursionError):
        raise StateError(f"the GitHub state {STATE_KEY} is not valid") from None
    return state


def _wanted(chosen):
    """Return the settings in the form that the state holds."""
    return json.loads(json.dumps(asdict(chosen)))


def _load(store, bucket, chosen):
    state = _stored(store, bucket)
    wanted = _wanted(chosen)
    if state is not None:
        if state["settings"] == wanted:
            if "experimentPulls" not in state:
                # Keep the incremental story cursor moving while backfilling older
                # experiment pull requests in a separate pass.
                state.update(
                    {
                        "experimentPulls": {},
                        "experimentsComplete": False,
                        "experimentPass": (
                            dict(page=1, floor=chosen.since)
                            if state["complete"]
                            else None
                        ),
                    }
                )
            return state
        # Other settings choose other pull requests, so the fill starts again.
        LOG.warning("the GitHub settings changed: the fill of the state starts again")
    return {
        "version": STATE_VERSION,
        "settings": wanted,
        "cursor": chosen.since,
        "complete": False,
        "pass": None,
        "nextRead": state["nextRead"] if state else chosen.since,
        "pulls": {},
        "experimentPulls": {},
        "experimentsComplete": False,
        "experimentPass": None,
    }


def _save(store, bucket, state):
    try:
        store.put_object(
            Bucket=bucket,
            Key=STATE_KEY,
            Body=json.dumps(state, sort_keys=True).encode(),
            ContentType="application/json",
        )
    except Exception as error:
        raise StateError("the store of the GitHub state took no write") from error


def _facts(state):
    # invariant: HOME-2722-4
    if not state["complete"]:
        return None
    return [
        dict(fact, number=number)
        for number, fact in sorted((int(n), f) for n, f in _all_pulls(state).items())
    ]


def last_facts(store, bucket, chosen):
    """Return the facts of the last read, or None when they are not known.

    It sends no request to GitHub, writes no state and logs nothing. A state
    that is absent, damaged, not complete or of other settings gives None.
    """
    try:
        state = _stored(store, bucket)
    except StateError:
        return None
    if state is None or state["settings"] != _wanted(chosen):
        return None
    return _facts(state)


def refresh(store, bucket, chosen, now, *, with_experiments=False):
    """Return facts after the first fill, optionally with the experiment index."""
    state = _load(store, bucket, chosen)
    pages = 0
    if now >= datetime.fromisoformat(state["nextRead"]):
        # Before the first request, so a cycle that dies cannot read each time.
        state["nextRead"] = (now + READ_EVERY).isoformat()
        _save(store, bucket, state)
        pages, fault = _read(state, chosen, now)
        if fault:
            LOG.warning("GitHub pull requests: %s; the last facts stay", fault)
            if fault.until:
                state["nextRead"] = max(now + READ_EVERY, fault.until).isoformat()
        _save(store, bucket, state)
    # One line in each cycle, with counts only.
    LOG.info(
        "GitHub pull requests: %d pages read, %d in the state, complete %s",
        pages,
        len(_all_pulls(state)),
        str(state["complete"]).lower(),
    )
    facts = _facts(state)
    if with_experiments:
        return facts, facts if state["experimentsComplete"] else None
    return facts


# invariant: HOME-2722-2
def public_work(facts, allowed):
    """Return the pull requests that close each issue, by issue key.

    A pull request that names one issue which is not in allowed gives nothing
    to any issue. allowed holds the keys that pass the publish rule on the live
    labels of this cycle.
    """
    work = defaultdict(list)
    for pull in facts:
        if allowed.issuperset(pull["names"]):
            for key in pull["closes"]:
                work[key].append(pull)
    return work
