"""Tests of the GitHub source. All pull requests here are invented."""

from datetime import datetime, timedelta, timezone
from email.message import Message
from http.client import IncompleteRead
from http.server import BaseHTTPRequestHandler, HTTPServer
from io import BytesIO
import json
import random
import re
import ssl
import sys
import threading
import time
import types
from urllib.error import HTTPError, URLError
from urllib.parse import parse_qs, urlsplit
from urllib.request import HTTPSHandler

import pytest

import github_source

NOW = datetime(2026, 12, 20, 12, tzinfo=timezone.utc)
SETTINGS = {
    "GITHUB_REPOSITORY": "example/repo",
    "GITHUB_AUTHORS": "Writer, factory[bot]",
    "GITHUB_SINCE": "2026-12-01",
    "PUBLIC_PROJECT": "HOME",
}
CHOSEN = github_source.settings(SETTINGS)


READ = github_source.READ_EVERY


def stamp(at):
    return at.strftime("%Y-%m-%dT%H:%M:%SZ")


def pull(number=1, /, **changes):
    """One pull request in the form of the GitHub API."""
    return {
        "number": number,
        "state": "open",
        "title": f"Change {number}",
        "body": f"Closes HOME-{number}",
        "draft": False,
        "user": {"login": "writer"},
        "created_at": "2026-12-10T10:00:00Z",
        "updated_at": "2026-12-10T11:00:00Z",
        "merged_at": None,
        "base": {"ref": "main", "repo": {"id": 5}},
        "head": {"ref": "topic", "repo": {"id": 5}},
        **changes,
    }


class Bucket:
    exceptions = types.SimpleNamespace(NoSuchKey=KeyError)

    def __init__(self, state=None):
        self.data = {}
        self.writes = 0
        if state is not None:
            self.data[github_source.STATE_KEY] = json.dumps(state).encode()

    def get_object(self, Bucket, Key):
        return {"Body": BytesIO(self.data[Key])}

    def put_object(self, Bucket, Key, Body, ContentType):
        self.writes += 1
        self.data[Key] = Body

    @property
    def state(self):
        return json.loads(self.data[github_source.STATE_KEY])


class Api:
    """A simulated API: a list of pull requests, and a fault for some requests."""

    def __init__(self, monkeypatch, items=()):
        self.items = list(items)
        self.pages = []
        self.before = lambda: None
        self.fault = lambda: None
        monkeypatch.setattr(github_source, "build_opener", lambda *handlers: self)
        # The CA file has its own tests, and a load for each request is slow.
        monkeypatch.setattr(github_source, "HTTPSHandler", lambda context: None)
        monkeypatch.setattr(github_source, "_trust", lambda: None)

    def open(self, request, timeout):
        query = parse_qs(urlsplit(request.full_url).query)
        assert query["sort"] == ["updated"] and query["direction"] == ["desc"]
        assert query["state"] == ["all"]
        self.before()
        page, size = int(query["page"][0]), int(query["per_page"][0])
        self.pages.append(page)
        body = self.fault()
        if body is None:
            items = sorted(self.items, key=lambda i: i["updated_at"], reverse=True)
            body = json.dumps(items[(page - 1) * size : page * size]).encode()
        response = BytesIO(body)
        response.status = 200
        return response


def counts(pages, pulls, complete):
    return (
        f"GitHub pull requests: {pages} pages read, {pulls} in the state, "
        f"complete {complete}"
    )


def refused(code, **headers):
    message = Message()
    for name, value in headers.items():
        message[name.replace("_", "-")] = str(value)
    return HTTPError("https://example.test", code, "", message, BytesIO(b"SECRET"))


# The first case is TestClosingKeysAndSessionActivation of
# projects/factory/v2/worker/schedules/session_merge_test.go.
@pytest.mark.parametrize(
    "texts, closes, related",
    [
        (
            [
                "Summary\n\n```md\nCloses HOME-999\nActivation: deploy manually\n"
                "```\n\nCloses HOME-10, HOME-11. Refs HOME-12.\nRefs: HOME-13\n"
                "Activation: none.\n"
            ],
            ["HOME-10", "HOME-11"],
            ["HOME-12", "HOME-13"],
        ),
        (["Closes OTHER-3, HOME-4"], ["OTHER-3", "HOME-4"], []),
        (["~~~\nCloses HOME-1\n~~~\nCloses: HOME-2"], ["HOME-2"], []),
        (["```\nCloses HOME-1"], [], []),
        (["Closes HOME-1", "Closes HOME-2\r\n"], ["HOME-1", "HOME-2"], []),
        (["  Closes HOME-1 \t"], ["HOME-1"], []),
        (["Closes HOME-1\nRefs HOME-1\nRefs HOME-2"], ["HOME-1"], ["HOME-2"]),
        (["closes HOME-1"], [], []),
        (["- Closes HOME-1"], [], []),
        (["Closes HOME-1 and more"], [], []),
        (["Closes HOME-0"], [], []),
        (["This closes HOME-1\nFixes HOME-2"], [], []),
        # Go trims U+00A0 from a line and does not match it inside one.
        (["\xa0Closes HOME-1"], ["HOME-1"], []),
        (["Closes\xa0HOME-1"], [], []),
        (["\x1cCloses HOME-1"], [], []),
    ],
)
def test_grammar_of_closing_lines(texts, closes, related):
    assert github_source.closing_keys(*texts) == (closes, related)


def test_each_named_key_counts_in_any_place_and_case():
    text = (
        "Refs HOME-1\n```\nHOME-2\n```\nhttps://plan.test/HOME-3#c and home-4, "
        "x_HOME-5, HOME-06, HOME-7-1, <!-- HOME-8a --> but AHOME-9, HOME-0, OTHER-10"
    )
    assert github_source.named_keys("HOME", "HOME-11", text) == {
        f"HOME-{n}" for n in (1, 2, 3, 4, 5, 6, 7, 8, 11)
    }


def fact(item):
    return github_source._pull(item, CHOSEN)[2]


# invariant: HOME-2722-3
def test_a_source_keeps_its_facts_and_no_text():
    item = pull(
        7,
        title="  A \n title " + "x" * 300,
        body="A private word.\n\nCloses HOME-7, OTHER-2\nRefs HOME-3",
        user={"login": "WRITER"},
        merged_at="2026-12-10T11:00:00Z",
        state="closed",
    )
    assert fact(item) == {
        "title": ("A title " + "x" * 300)[:256],
        "draft": False,
        "openedAt": "2026-12-10T10:00:00Z",
        "mergedAt": "2026-12-10T11:00:00Z",
        "updatedAt": "2026-12-10T11:00:00Z",
        "author": "WRITER",
        "closes": ["HOME-7"],
        "names": ["HOME-3", "HOME-7"],
    }
    assert fact(pull(title="Closes HOME-9", body=None))["closes"] == ["HOME-9"]
    # A lone surrogate is valid JSON and cannot be written as UTF-8.
    assert fact(pull(title="A \ud800"))["title"] == "A ?"


# invariant: HOME-2722-1
@pytest.mark.parametrize(
    "changes",
    [
        {"head": {"repo": {"id": 6}}},
        {"head": {"repo": None}},
        {"user": {"login": "stranger"}},
        {"user": {"login": "writer-2"}},
        {"user": None},
        {"base": {"ref": "release", "repo": {"id": 5}}},
        {"state": "closed"},
        {"state": "closed", "merged_at": "2026-11-30T23:59:59Z"},
        {"body": "Refs HOME-1"},
        {"body": "```\nCloses HOME-1\n```"},
        {"body": "Closes OTHER-1"},
        {"body": None},
    ],
    ids=str,
)
def test_no_other_pull_request_is_a_source(changes):
    assert fact(pull()) is not None
    assert fact(pull(**changes)) is None


def test_the_start_date_is_for_merges():
    """An open pull request can be older. A merge at the start counts."""
    old = "2026-10-01T10:00:00Z"
    assert fact(pull(created_at=old))["openedAt"] == old
    merge = {"state": "closed", "merged_at": CHOSEN.since}
    assert fact(pull(created_at=old, **merge))["mergedAt"] == CHOSEN.since


@pytest.mark.parametrize(
    "changes",
    [
        {"number": "1"},
        {"number": True},
        {"number": 0},
        {"title": None},
        {"title": ["x"]},
        {"body": 3},
        {"draft": "no"},
        {"state": "merged"},
        {"created_at": "2026-12-10"},
        {"updated_at": "2026-13-10T10:00:00Z"},
        {"merged_at": 5},
        {"user": "writer"},
        {"base": None},
        {"head": {}},
    ],
    ids=str,
)
def test_an_unexpected_field_stops_the_read(monkeypatch, caplog, changes):
    api = Api(monkeypatch, [pull()])
    api.fault = lambda: json.dumps([pull(1, **changes)]).encode()
    size = len(api.fault())
    store = Bucket()
    assert github_source.refresh(store, "private", CHOSEN, NOW) is None
    message, count = caplog.messages
    assert count == counts(0, 0, "false")
    assert re.fullmatch(
        rf"GitHub pull requests: wrong form in {size} bytes "
        r"\((ValueError|TypeError|KeyError)\); the last facts stay",
        message,
    )
    assert store.state["pulls"] == {} and store.state["pass"] is None


@pytest.fixture
def server(monkeypatch):
    api = types.SimpleNamespace(requests=[], status=200, headers={}, body=b"[]")

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            api.requests.append((self.path, dict(self.headers)))
            self.send_response(api.status)
            for name, value in api.headers.items():
                self.send_header(name, value)
            self.end_headers()
            try:
                self.wfile.write(api.body)
            except ConnectionError:
                pass

        def log_message(self, *args):
            pass

    with HTTPServer(("127.0.0.1", 0), Handler) as listener:
        threading.Thread(target=listener.serve_forever, daemon=True).start()
        monkeypatch.setattr(
            github_source, "API", f"http://127.0.0.1:{listener.server_port}"
        )
        yield api
        listener.shutdown()


def fetch():
    return github_source.fetch(CHOSEN, 3, NOW, time.monotonic() + 30)


def test_a_request_has_no_credential_and_a_plain_name(server):
    server.body = json.dumps([pull(4)]).encode()
    server.headers = {"Set-Cookie": "a=b"}
    ((number, _, found),) = fetch()
    assert number == 4 and found["closes"] == ["HOME-4"]
    fetch()
    for path, headers in server.requests:
        assert path == (
            "/repos/example/repo/pulls"
            "?state=all&sort=updated&direction=desc&per_page=50&page=3"
        )
        assert {name.lower() for name in headers} == {
            "accept",
            "accept-encoding",
            "connection",
            "host",
            "user-agent",
            "x-github-api-version",
        }
        assert headers["User-Agent"] == "factory-storyboard"


def test_a_request_trusts_the_ca_file_of_botocore(monkeypatch, server):
    context = github_source._trust()
    assert context.cert_store_stats()["x509_ca"] > 50
    assert context.verify_mode == ssl.CERT_REQUIRED and context.check_hostname
    given = []

    def handler(context):
        given.append(context)
        return HTTPSHandler(context=context)

    monkeypatch.setattr(github_source, "_trust", lambda: context)
    monkeypatch.setattr(github_source, "HTTPSHandler", handler)
    fetch()
    assert given == [context]


@pytest.mark.parametrize("body", [None, b""], ids=["absent", "empty"])
def test_a_ca_file_without_a_certificate_stops_the_read(
    monkeypatch, tmp_path, server, body
):
    monkeypatch.setitem(
        sys.modules,
        "botocore",
        types.SimpleNamespace(__file__=str(tmp_path / "__init__.py")),
    )
    if body is not None:
        (tmp_path / "cacert.pem").write_bytes(body)
    with pytest.raises(github_source.Unavailable, match=r"^TLS error \d+ \("):
        fetch()
    assert server.requests == []


def test_the_address_is_the_public_api():
    assert github_source.API == "https://api.github.com"


@pytest.mark.parametrize(
    "status, headers, wait",
    [
        (301, {"Location": "/elsewhere"}, None),
        (500, {}, None),
        (403, {}, None),
        (429, {"Retry-After": "3600"}, timedelta(hours=1)),
        (429, {"Retry-After": "soon"}, None),
        (429, {"Retry-After": "99999999999"}, timedelta(days=1)),
        (
            403,
            {
                "X-RateLimit-Remaining": "0",
                "X-RateLimit-Reset": str(int(NOW.timestamp()) + 1800),
            },
            timedelta(minutes=30),
        ),
        (
            403,
            {
                "X-RateLimit-Remaining": "7",
                "X-RateLimit-Reset": str(int(NOW.timestamp()) + 1800),
            },
            None,
        ),
    ],
)
def test_a_refused_request_gives_its_status_and_wait(server, status, headers, wait):
    server.status, server.headers, server.body = status, headers, b"SECRET"
    with pytest.raises(github_source.Unavailable) as error:
        fetch()
    assert str(error.value) == f"HTTP status {status} (HTTPError)"
    assert error.value.until == (wait and NOW + wait)
    assert len(server.requests) == 1


@pytest.mark.parametrize(
    "body, name",
    [
        (b"{}", "TypeError"),
        (b"<html>", "JSONDecodeError"),
        (b"[3]", "TypeError"),
        (b"[" * 100000, "RecursionError"),
        (b"\xff", "UnicodeDecodeError"),
    ],
    ids=["object", "markup", "number", "deep", "bytes"],
)
def test_a_wrong_body_is_no_answer(server, body, name):
    server.body = body
    with pytest.raises(github_source.Unavailable) as error:
        fetch()
    assert str(error.value) == f"wrong form in {len(body)} bytes ({name})"


def test_an_answer_has_a_limit_of_size_and_time(monkeypatch, server):
    server.body = b" " * 200_000
    with pytest.raises(github_source.Unavailable, match="^time limit of 60 seconds$"):
        github_source.fetch(CHOSEN, 1, NOW, time.monotonic() - 1)
    monkeypatch.setattr(github_source, "MAX_BYTES", 100_000)
    with pytest.raises(github_source.Unavailable, match="^size limit of 100000 bytes$"):
        fetch()


def test_a_page_of_the_longest_texts_fits_in_one_answer(monkeypatch):
    """A character can take six bytes in JSON, and a text has 65,536 at most."""
    count = github_source.PAGE_SIZE
    items = []
    for n in range(1, count + 1):
        line = f"\nCloses HOME-{n}"
        text = "\x01" * (65_536 - len(line)) + line
        # The other fields of a pull request have about 20 KB.
        items.append(pull(n, title="\x01" * 256, body=text, links="x" * 20_000))
    assert len(items[0]["body"]) == 65_536
    size = len(json.dumps(items).encode())
    assert count * 65_000 * 6 < size < github_source.MAX_BYTES
    api = Api(monkeypatch, items)
    facts = github_source.refresh(Bucket(), "private", CHOSEN, NOW)
    assert [f["closes"] for f in facts] == [[f"HOME-{n}"] for n in range(1, count + 1)]
    assert api.pages == [1, 2]


def test_a_lost_connection_gives_its_kind_and_no_text(monkeypatch, server):
    """A server without TLS, no server, and no answer in time."""
    monkeypatch.setattr(
        github_source, "API", github_source.API.replace("http", "https")
    )
    with pytest.raises(github_source.Unavailable, match=r"^TLS error \d+ \(SSL\w+\)$"):
        fetch()
    api = Api(monkeypatch)
    denied = ssl.SSLCertVerificationError(1, "SECRET")
    denied.verify_code = 20
    for error, reason in [
        (URLError(denied), "TLS error 20 (SSLCertVerificationError)"),
        (URLError(TimeoutError("SECRET")), "time limit of 15 seconds (TimeoutError)"),
        (TimeoutError("SECRET"), "time limit of 15 seconds (TimeoutError)"),
        (
            URLError(ConnectionRefusedError(111, "SECRET")),
            "connection error 111 (ConnectionRefusedError)",
        ),
        (IncompleteRead(b"SECRET"), "connection error 0 (IncompleteRead)"),
    ]:

        def fail(error=error):
            raise error

        api.fault = fail
        with pytest.raises(github_source.Unavailable) as lost:
            fetch()
        assert str(lost.value) == reason


def random_change(rng, items, at):
    """Change one pull request, or open a new one, at a time."""
    if rng.random() < 0.2:
        items.append(
            pull(len(items) + 1, created_at=stamp(at), updated_at=stamp(at), draft=True)
        )
        return
    item = rng.choice(items)
    item["updated_at"] = stamp(at)
    change = rng.choice(["merge", "close", "reopen", "title", "text", "ready"])
    if change == "merge":
        item.update(state="closed", merged_at=stamp(at))
    elif change == "close" and not item["merged_at"]:
        item["state"] = "closed"
    elif change == "reopen" and not item["merged_at"]:
        item["state"] = "open"
    elif change == "title":
        item["title"] = f"Title {rng.random()}"
    elif change == "text":
        item["body"] = rng.choice(["No key", f"Closes HOME-{item['number']}"])
    elif change == "ready":
        item["draft"] = False


FAULTS = {
    "limit": lambda: refused(429, Retry_After=1200),
    "timeout": lambda: TimeoutError("SECRET"),
    "body": lambda: b'{"message": "SECRET"}',
}


@pytest.mark.parametrize("fault", FAULTS)
@pytest.mark.parametrize("stop", range(1, 40, 3))
def test_no_change_is_lost(monkeypatch, caplog, fault, stop):
    """Pull requests change before each request, and one request in stop fails."""
    rng = random.Random(f"{fault}-{stop}")
    monkeypatch.setattr(github_source, "PAGE_SIZE", 10)
    clock = NOW
    items = [
        pull(n, updated_at=stamp(NOW - timedelta(hours=n * 2))) for n in range(1, 321)
    ]
    api = Api(monkeypatch, items)
    items = api.items
    quiet = False
    requests = 0

    def before():
        nonlocal clock, requests
        requests += 1
        if quiet:
            return
        for _ in range(rng.randrange(3)):
            # Two changes can have the same second.
            clock += timedelta(seconds=rng.randrange(3))
            random_change(rng, items, clock)

    def failing():
        if quiet or requests % (stop + 1):
            return None
        answer = FAULTS[fault]()
        if isinstance(answer, bytes):
            return answer
        raise answer

    api.before, api.fault = before, failing
    store = Bucket()
    last_read = None
    for cycle in range(400):
        # The last two passes meet no change and no fault.
        quiet = cycle > 330
        clock += timedelta(minutes=5)
        count = requests
        started = clock
        facts = github_source.refresh(store, "private", CHOSEN, started)
        assert requests - count <= github_source.MAX_REQUESTS
        if requests > count:
            if last_read:
                assert started - last_read >= timedelta(minutes=15)
            last_read = started
    assert store.state["complete"] and store.state["pass"] is None
    truth = {}
    for item in items:
        if item["updated_at"] >= CHOSEN.since and (found := fact(item)):
            truth[item["number"]] = found
    assert len(truth) > 50
    assert {f.pop("number"): f for f in facts} == truth
    assert "SECRET" not in caplog.text


def test_the_first_fill_continues_and_then_the_facts_count(monkeypatch, caplog):
    monkeypatch.setattr(github_source, "PAGE_SIZE", 10)
    monkeypatch.setattr(github_source, "MAX_REQUESTS", 3)
    items = [pull(n, updated_at=stamp(NOW - timedelta(hours=n))) for n in range(1, 56)]
    # This one did not change since the start date.
    items.append(pull(99, updated_at="2026-11-30T23:59:59Z"))
    api = Api(monkeypatch, items)
    store = Bucket()
    assert github_source.refresh(store, "private", CHOSEN, NOW) is None
    assert api.pages == [1, 2, 3] and not store.state["complete"]
    # A cycle before the 15 minutes end sends no request and writes nothing.
    writes = store.writes
    early = NOW + timedelta(minutes=14, seconds=59)
    assert github_source.refresh(store, "private", CHOSEN, early) is None
    assert len(api.pages) == 3 and store.writes == writes
    # Each later read starts with the last page of the read before.
    later = NOW + timedelta(minutes=15)
    assert github_source.refresh(store, "private", CHOSEN, later) is None
    assert api.pages[3:] == [3, 4, 5] and not store.state["complete"]
    facts = github_source.refresh(store, "private", CHOSEN, NOW + timedelta(minutes=30))
    assert api.pages[6:] == [5, 6]
    assert [f["number"] for f in facts] == list(range(1, 56))
    assert store.state["cursor"] == items[0]["updated_at"]
    # The next read asks for the first page only.
    github_source.refresh(store, "private", CHOSEN, NOW + timedelta(minutes=45))
    assert api.pages[8:] == [1]
    # Each cycle has one line, also a cycle that sends no request.
    assert caplog.messages == [
        counts(3, 30, "false"),
        counts(0, 30, "false"),
        counts(3, 50, "false"),
        counts(2, 55, "true"),
        counts(1, 55, "true"),
    ]
    assert {r.levelname for r in caplog.records} == {"INFO"}


@pytest.mark.parametrize("gone", [1, 7, 10])
def test_a_read_of_the_fill_starts_one_page_early(monkeypatch, gone):
    """Up to one page of pull requests leaves the list between two reads."""
    monkeypatch.setattr(github_source, "PAGE_SIZE", 10)
    monkeypatch.setattr(github_source, "MAX_REQUESTS", 3)
    items = [pull(n, updated_at=stamp(NOW - timedelta(hours=n))) for n in range(1, 56)]
    api = Api(monkeypatch, items)
    store = Bucket()
    assert github_source.refresh(store, "private", CHOSEN, NOW) is None
    del api.items[:gone]
    at, facts = NOW, None
    while facts is None:
        at += timedelta(minutes=15)
        facts = github_source.refresh(store, "private", CHOSEN, at)
    # The reader keeps the facts that it has of those that left.
    assert [f["number"] for f in facts] == list(range(1, 56))


def test_a_read_that_gets_one_page_still_gets_further(monkeypatch):
    monkeypatch.setattr(github_source, "PAGE_SIZE", 10)
    items = [pull(n, updated_at=stamp(NOW - timedelta(hours=n))) for n in range(1, 36)]
    api = Api(monkeypatch, items)
    api.fault = lambda: None if len(api.pages) % 2 else b""
    store = Bucket()
    reads = 0
    while github_source.refresh(store, "private", CHOSEN, NOW + reads * READ) is None:
        reads += 1
    assert api.pages == [1, 2, 2, 3, 3, 4, 4, 5, 5]


def test_a_time_after_now_hides_no_later_change(monkeypatch):
    api = Api(monkeypatch, [pull(1, updated_at="2099-01-01T00:00:00Z")])
    store = Bucket()
    github_source.refresh(store, "private", CHOSEN, NOW)
    assert store.state["cursor"] == stamp(NOW)
    api.items.append(pull(2, updated_at=stamp(NOW + timedelta(minutes=1))))
    facts = github_source.refresh(store, "private", CHOSEN, NOW + timedelta(minutes=15))
    assert [f["number"] for f in facts] == [1, 2]


@pytest.mark.parametrize("fault", FAULTS)
def test_a_fault_keeps_the_facts_and_the_wait(monkeypatch, caplog, fault):
    api = Api(monkeypatch, [pull(1)])
    store = Bucket()
    before = github_source.refresh(store, "private", CHOSEN, NOW)

    def failing():
        answer = FAULTS[fault]()
        if isinstance(answer, bytes):
            return answer
        raise answer

    api.fault = failing
    later = NOW + timedelta(minutes=15)
    assert github_source.refresh(store, "private", CHOSEN, later) == before
    first, message, count = caplog.messages
    assert first == counts(2, 1, "true")
    assert "SECRET" not in message and message.endswith("; the last facts stay")
    assert count == counts(0, 1, "true")
    # The limit asks for 20 minutes. The other faults wait for the next read.
    api.fault = lambda: None
    wait = 20 if fault == "limit" else 15
    count = len(api.pages)
    for minutes, sent in [(wait - 1, False), (wait, True)]:
        at = later + timedelta(minutes=minutes)
        assert github_source.refresh(store, "private", CHOSEN, at) == before
        assert (len(api.pages) > count) is sent


def test_a_cycle_that_dies_in_a_read_still_waits(monkeypatch):
    class Killed(BaseException):
        pass

    def die():
        raise Killed

    api = Api(monkeypatch, [pull(1)])
    api.fault = die
    store = Bucket()
    with pytest.raises(Killed):
        github_source.refresh(store, "private", CHOSEN, NOW)
    api.fault = lambda: None
    github_source.refresh(store, "private", CHOSEN, NOW + timedelta(minutes=5))
    assert len(api.pages) == 1


def test_other_settings_start_the_fill_again(monkeypatch, caplog):
    api = Api(monkeypatch, [pull(1), pull(2, user={"login": "factory[bot]"})])
    store = Bucket()
    assert len(github_source.refresh(store, "private", CHOSEN, NOW)) == 2
    fewer = github_source.settings({**SETTINGS, "GITHUB_AUTHORS": "writer"})
    # The facts of the old settings do not count, and the wait still holds.
    count = len(api.pages)
    early = NOW + timedelta(minutes=5)
    assert github_source.refresh(store, "private", fewer, early) is None
    assert len(api.pages) == count
    facts = github_source.refresh(store, "private", fewer, NOW + timedelta(minutes=15))
    assert [f["number"] for f in facts] == [1]
    assert "settings changed" in caplog.text


def good_state(monkeypatch):
    Api(monkeypatch, [pull(1)])
    store = Bucket()
    github_source.refresh(store, "private", CHOSEN, NOW)
    return store.state


@pytest.mark.parametrize(
    "change",
    [
        lambda s: s.update(version=2),
        lambda s: s.pop("version"),
        lambda s: s.update(complete="yes"),
        lambda s: s.update(cursor="yesterday"),
        lambda s: s.update(nextRead="2026-12-20T12:00:00"),
        lambda s: s.update({"pass": {"page": 0, "newest": s["cursor"]}}),
        lambda s: s.update(pulls=[]),
        lambda s: s["pulls"].update(x=s["pulls"]["1"]),
        lambda s: s["pulls"]["1"].update(title=None),
        lambda s: s["pulls"]["1"].pop("names"),
        lambda s: s["pulls"]["1"].update(names=[]),
        lambda s: s["pulls"]["1"].update(mergedAt="soon"),
    ],
)
def test_a_damaged_state_fails_the_cycle(monkeypatch, change):
    state = good_state(monkeypatch)
    assert github_source.refresh(Bucket(state), "private", CHOSEN, NOW)
    change(state)
    store = Bucket(state)
    with pytest.raises(github_source.StateError, match="github-pulls.json is not"):
        github_source.refresh(store, "private", CHOSEN, NOW)
    assert store.writes == 0


@pytest.mark.parametrize("body", [b"", b"{", b"[]", b"null", b"\xff"])
def test_a_state_that_is_no_object_fails_the_cycle(monkeypatch, body):
    Api(monkeypatch, [pull(1)])
    store = Bucket()
    store.data[github_source.STATE_KEY] = body
    with pytest.raises(github_source.StateError, match="is not valid"):
        github_source.refresh(store, "private", CHOSEN, NOW)


def test_the_last_facts_need_no_request_and_no_write(monkeypatch, caplog):
    api = Api(monkeypatch, [pull(1), pull(2)])
    store = Bucket()
    facts = github_source.refresh(store, "private", CHOSEN, NOW)
    pages, writes = list(api.pages), store.writes
    caplog.clear()
    assert github_source.last_facts(store, "private", CHOSEN) == facts
    assert [fact["number"] for fact in facts] == [1, 2]
    assert (api.pages, store.writes, caplog.messages) == (pages, writes, [])


@pytest.mark.parametrize(
    "fault", ["absent", "damaged", "not complete", "other settings", "no answer"]
)
def test_the_last_facts_are_not_known(monkeypatch, caplog, fault):
    state = good_state(monkeypatch)
    if fault == "not complete":
        state["complete"] = False
    elif fault == "other settings":
        state["settings"]["since"] = "2026-12-02T00:00:00Z"
    elif fault == "damaged":
        del state["pulls"]["1"]["names"]
    store = Bucket(None if fault == "absent" else state)
    if fault == "no answer":

        def lost(**kwargs):
            raise ConnectionError("lost")

        monkeypatch.setattr(store, "get_object", lost)
    caplog.clear()
    assert github_source.last_facts(store, "private", CHOSEN) is None
    assert store.writes == 0 and caplog.messages == []


@pytest.mark.parametrize("operation", ["get_object", "put_object"])
def test_a_store_error_fails_the_cycle(monkeypatch, operation):
    api = Api(monkeypatch, [pull(1)])
    store = Bucket()

    def lost(**kwargs):
        raise ConnectionError("lost")

    monkeypatch.setattr(store, operation, lost)
    with pytest.raises(github_source.StateError, match="the store of the GitHub"):
        github_source.refresh(store, "private", CHOSEN, NOW)
    assert api.pages == []


# invariant: HOME-2722-2
def test_a_pull_request_that_names_another_issue_gives_nothing():
    facts = [
        dict(fact(pull(1, body=body)), number=number)
        for number, body in enumerate(
            [
                "Closes HOME-1",
                "Closes HOME-1, HOME-2",
                "Closes HOME-1\nRefs HOME-3",
                "Closes HOME-2\n\n`home-3`",
            ],
            1,
        )
    ]

    def numbers(*allowed):
        work = github_source.public_work(facts, set(allowed))
        return {key: [p["number"] for p in pulls] for key, pulls in work.items()}

    assert numbers("HOME-1", "HOME-2", "HOME-3") == {
        "HOME-1": [1, 2, 3],
        "HOME-2": [2, 4],
    }
    assert numbers("HOME-1", "HOME-2") == {"HOME-1": [1, 2], "HOME-2": [2]}
    assert numbers("HOME-1") == {"HOME-1": [1]}
    assert numbers() == {}


@pytest.mark.parametrize("name", SETTINGS)
@pytest.mark.parametrize("value", [None, "", " "])
def test_a_missing_setting_has_its_name(name, value):
    environ = {k: v for k, v in SETTINGS.items() if k != name}
    if value is not None:
        environ[name] = value
    with pytest.raises(RuntimeError, match=f"{name} is not set"):
        github_source.settings(environ)


@pytest.mark.parametrize(
    "name, value",
    [
        ("GITHUB_REPOSITORY", "repo"),
        ("GITHUB_REPOSITORY", "a/b?c=d"),
        ("GITHUB_AUTHORS", " , "),
        ("GITHUB_SINCE", "December"),
    ],
)
def test_a_wrong_setting_has_its_name(name, value):
    with pytest.raises(RuntimeError, match=name):
        github_source.settings({**SETTINGS, name: value})


def test_experiment_branches_refill_and_never_reopen_closed_work(monkeypatch):
    old = good_state(monkeypatch)
    del old["experimentPulls"], old["experimentsComplete"]
    old["cursor"] = "2026-12-19T00:00:00Z"
    store = Bucket(old)
    closed = "2026-12-11T10:00:00Z"
    head = {"ref": "factory/exp-home-2-abc", "repo": {"id": 5}}
    fresh_story = pull(
        10,
        updated_at="2026-12-19T06:00:00Z",
        merged_at="2026-12-19T06:00:00Z",
        body="Closes HOME-10",
    )
    items = [
        fresh_story,
        pull(2, head=head, body="Refs HOME-2"),
        pull(3, head=head, state="closed", closed_at=closed),
        pull(
            4, head=head, state="closed", merged_at=closed, closed_at=closed, body=None
        ),
        pull(5, head={**head, "repo": {"id": 6}}, body=None),
        pull(6, head=head, user={"login": "stranger"}, body=None),
    ]
    Api(monkeypatch, items)
    # Before nextRead, the story stays live and experiments wait for the backfill.
    previous, filling = github_source.refresh(
        store, "private", CHOSEN, NOW, with_experiments=True
    )
    assert previous[0]["number"] == 1 and filling is None
    # On the first upgraded read, the story cursor stays incremental and picks up
    # the new story PR immediately while the separate backfill pass completes.
    current, complete = github_source.refresh(
        store, "private", CHOSEN, NOW + READ, with_experiments=True
    )
    assert current == complete
    assert any(p["number"] == 10 for p in current)
    facts = [p for p in current if "headRefName" in p]
    assert [(p["number"], p["state"]) for p in facts] == [
        (2, "open"),
        (3, "closed"),
        (4, "merged"),
    ]
    assert all(p["headRefName"] == head["ref"] for p in facts)
    assert [p["names"] for p in facts] == [["HOME-2"], ["HOME-2", "HOME-3"], ["HOME-2"]]
    assert facts[1]["closedAt"] == closed and facts[2]["mergedAt"] == closed
    assert facts[0]["createdAt"] == items[1]["created_at"]
    assert github_source.public_work(facts, {"HOME-2", "HOME-3"}) == {}
    assert github_source.last_facts(store, "private", CHOSEN) == current


def test_experiment_backfill_spans_cycles_without_stalling_story_updates(monkeypatch):
    monkeypatch.setattr(github_source, "MAX_REQUESTS", 2)
    monkeypatch.setattr(github_source, "PAGE_SIZE", 1)
    old = good_state(monkeypatch)
    del old["experimentPulls"], old["experimentsComplete"]
    old["cursor"] = "2026-12-19T00:00:00Z"
    store = Bucket(old)
    head = {"ref": "factory/exp-home-2-abc", "repo": {"id": 5}}
    page1 = pull(
        10,
        updated_at="2026-12-19T06:00:00Z",
        merged_at="2026-12-19T06:00:00Z",
        body="Closes HOME-10",
    )
    page2 = pull(
        2,
        updated_at="2026-12-12T10:00:00Z",
        head=head,
        state="closed",
        merged_at="2026-12-12T10:00:00Z",
        closed_at="2026-12-12T10:00:00Z",
        body=None,
    )
    Api(monkeypatch, [page1, page2])
    # First cycle: story pass sees page1 immediately and reaches floor on page2;
    # backfill starts on page1 and spans into the next cycle.
    monkeypatch.setattr(github_source, "MAX_REQUESTS", 3)
    story1, exp1 = github_source.refresh(
        store, "private", CHOSEN, NOW + READ, with_experiments=True
    )
    assert any(p["number"] == 10 for p in story1)
    assert exp1 is None
    # Second cycle: a brand-new PR arrives on page1; the story sees it right away
    # while the backfill finishes on the remaining pages.
    page0 = pull(
        11,
        updated_at="2026-12-19T07:00:00Z",
        merged_at="2026-12-19T07:00:00Z",
        body="Closes HOME-11",
    )
    Api(monkeypatch, [page0, page1, page2])
    monkeypatch.setattr(github_source, "MAX_REQUESTS", 6)
    story2, exp2 = github_source.refresh(
        store, "private", CHOSEN, NOW + READ + READ, with_experiments=True
    )
    assert any(p["number"] == 11 for p in story2)
    assert exp2 == story2
    assert any(p["number"] == 2 and p.get("headRefName") == head["ref"] for p in exp2)
