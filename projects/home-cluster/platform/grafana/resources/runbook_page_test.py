"""Check what an operator reads on a runbook page, with made-up values."""

import importlib.util
import re
import shutil
from html.parser import HTMLParser
from http.client import HTTPConnection, IncompleteRead
from pathlib import Path
from threading import Thread
from urllib.error import HTTPError, URLError
from urllib.parse import parse_qs, quote, urlsplit

import pytest
import yaml

HERE = Path(__file__).absolute().parent
FOLDER = HERE / "runbooks"
FAILED = '<span class="state" data-state="failed">Failed</span>'
NOW = 1_798_203_900  # 2026-12-25 13:05 UTC


def load(folder):
    spec = importlib.util.spec_from_file_location("runbooks", folder / "server.py")
    app = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(app)
    return app


APP = load(FOLDER)
NAMES = sorted(APP.BOOKS)
BOOK = {"condition": "lt", "limit": 90, "check": "a", "graph": "a", "steps": "Look."}


@pytest.fixture(autouse=True)
def clock(monkeypatch):
    monkeypatch.setattr(APP.time, "time", lambda: NOW + 0.5)


def rows(*values, **labels):
    return [
        {"metric": {"pod": f"pod-{i}"} | labels, "value": [NOW, value]}
        for i, value in enumerate(values)
    ]


def history(*series, end=NOW):
    """One series for each list. None is a missing sample."""
    return [
        {
            "metric": {"pod": f"pod-{i}"},
            "values": [
                [end - 60 * (len(values) - 1 - k), value]
                for k, value in enumerate(values)
                if value is not None
            ],
        }
        for i, values in enumerate(series)
    ]


def answer(monkeypatch, now=(), past=()):
    """Make Prometheus give these samples, or raise this error."""

    def query(expr, end=None):
        result = now if end is None else past
        if isinstance(result, Exception):
            raise result
        return list(result)

    monkeypatch.setattr(APP, "query", query)


def render(monkeypatch, book=None, params=None, **samples):
    answer(monkeypatch, **samples)
    monkeypatch.setitem(APP.BOOKS, "DemoAlert", BOOK | (book or {}))
    return APP.runbook_page("DemoAlert", params or {}).decode()


def section(page, title):
    """The state and the content of a section."""
    match = re.search(
        rf"<h2>{title}</h2></div>"
        r'<div class="section-body[^"]*"(?: data-load="(\w+)")?>(.*?)</div></section>',
        page,
        re.S,
    )
    return match[1], match[2]


def fact(page, name):
    return re.search(rf"<dt>{name}</dt><dd>(.*?)</dd>", page)[1]


class Text(HTMLParser):
    """The text that a reader sees, with the marks of a book put back."""

    def __init__(self):
        super().__init__()
        self.open, self.out, self.commands = [], [], []

    def handle_starttag(self, tag, attrs):
        if tag == "br":
            self.out.append("\n")
        if tag in ("br", "wbr"):
            return
        self.open.append(tag)
        attrs = dict(attrs)
        if tag == "li":
            self.out.append(attrs["value"] + ". ")
        if tag == "code" and "pre" not in self.open:
            self.out.append("`")
        if attrs.get("class") == "command":
            self.commands.append("")

    def handle_endtag(self, tag):
        if tag == "code" and "pre" not in self.open:
            self.out.append("`")
        assert self.open.pop() == tag

    def handle_data(self, data):
        # A browser shows this line break as a space.
        assert "p" not in self.open or "\n" not in data
        if "pre" in self.open:
            self.commands[-1] += data
        self.out.append(data)


def read_text(html):
    text = Text()
    text.feed(html)
    text.close()
    assert not text.open
    return "".join(text.out), [line.removesuffix("\n") for line in text.commands]


# The result of the check


@pytest.mark.parametrize(
    ("values", "head", "marks"),
    [(["10", "89.9"], "Passed", 0), (["10", "90", "95"], FAILED, 2)],
)
def test_a_check_with_values(monkeypatch, values, head, marks):
    page = render(monkeypatch, now=rows(*values), past=history(["1", "2"]))
    assert fact(page, "Check") == head
    state, body = section(page, "Current check")
    assert state is None
    assert "<p>The check passes when each value is under 90.</p>" in body
    assert body.count("<tr>") == 1 + len(values)
    assert body.count(FAILED) == marks


def test_the_mark_stands_before_the_value_that_breaks_the_rule(monkeypatch):
    page = render(monkeypatch, now=rows("10", "95"))
    cells = re.findall(r"<td .*?>(.*?)</td>", section(page, "Current check")[1])
    # It also comes first, so a phone shows it with no scroll.
    assert cells == [
        f'{FAILED} <span title="95">95</span>',
        '<span title="10">10</span>',
    ]


def test_a_check_with_no_sample(monkeypatch):
    page = render(monkeypatch)
    assert fact(page, "Check") == "Unknown"
    assert section(page, "Current check") == (
        "empty",
        '<p class="why">Prometheus has no sample for this check.</p>',
    )


LATE = "Prometheus did not answer in 4 seconds."
FAULT = "Prometheus has a fault."


@pytest.mark.parametrize(
    ("error", "cause"),
    [
        (TimeoutError("late"), LATE),
        (URLError(TimeoutError("late")), LATE),
        (URLError(ConnectionRefusedError(111, "refused")), FAULT),
        (HTTPError("http://a", 503, "unavailable", {}, None), FAULT),
        (IncompleteRead(b"half"), FAULT),
        (ValueError("no JSON"), FAULT),
        (KeyError("data"), FAULT),
    ],
)
def test_a_read_that_failed(monkeypatch, error, cause):
    details = {"usage": "u", "resets": "r"}
    page = render(monkeypatch, {"details": details}, now=error, past=error)
    assert fact(page, "Check") == "Unknown"
    for title in ("Current check", "Codex grant windows", "Past hour"):
        assert section(page, title) == (
            "failed",
            '<p class="state" data-state="failed">No data</p>'
            f'<p class="why">{cause}</p>',
        )
    # The page never shows the text of an error or a status code.
    text = re.sub(r"<style>.*?</style>", "", page, flags=re.S)
    assert not re.search("503|refused|unavailable|half|JSON|late", text)
    assert "<p>Look.</p>" in page


@pytest.mark.parametrize(
    ("condition", "words"),
    [("lt", "under"), ("le", "at most"), ("ge", "at least"), ("gt", "over")],
)
def test_the_rule_in_words(monkeypatch, condition, words):
    book = {"condition": condition, "limit": 0.5}
    page = render(monkeypatch, book, now=rows("0.5"))
    assert f"The check passes when each value is {words} 0.5." in page
    # The value is the limit.
    assert fact(page, "Check") == ("Passed" if condition in ("le", "ge") else FAILED)


@pytest.mark.parametrize(("value", "head"), [("1", "Passed"), ("95", FAILED)])
def test_a_row_without_its_label_counts_but_does_not_show(monkeypatch, value, head):
    page = render(monkeypatch, {"empty_label": "job"}, now=rows(value))
    assert fact(page, "Check") == head
    assert "<table" not in section(page, "Current check")[1]


@pytest.mark.parametrize(
    ("condition", "limit", "value", "cell"),
    [
        # The short form is on the other side of the limit, so the full one shows.
        ("le", 86400, "86402", f'{FAILED} <span class="full">86402</span>'),
        ("lt", 90, "89.999", '<span class="full">89.999</span>'),
        ("ge", 0.95, "0.94999", f'{FAILED} <span class="full">0.94999</span>'),
        ("gt", 90, "90.001", '<span class="full">90.001</span>'),
        # The short form is on the same side.
        ("le", 86400, "86512", f'{FAILED} <span title="86512">86510</span>'),
        ("le", 86400, "12345", '<span title="12345">12340</span>'),
        ("lt", 90, "NaN", f'{FAILED} <span title="NaN">NaN</span>'),
        ("lt", 90, "+Inf", f'{FAILED} <span title="+Inf">+Inf</span>'),
    ],
)
def test_a_value_shows_on_its_side_of_the_limit(
    monkeypatch, condition, limit, value, cell
):
    book = {"condition": condition, "limit": limit}
    page = render(monkeypatch, book, now=rows(value))
    body = section(page, "Current check")[1]
    assert re.findall(r"<td .*?>(.*?)</td>", body) == [cell]


def test_the_head_and_the_foot(monkeypatch):
    page = render(monkeypatch, now=rows("1"))
    assert "<h1>Demo<wbr>Alert</h1>" in page
    assert fact(page, "Read") == '<time datetime="2026-12-25T13:05Z">13:05 UTC</time>'
    assert (
        '<p>Source: Prometheus · <time datetime="2026-12-25T13:05Z">'
        "25 Dec 2026, 13:05 UTC</time></p></footer>" in page
    )


def test_the_order_of_the_page(monkeypatch):
    links = [{"label": name, "url": f"https://a.example/{name}"} for name in "ab"]
    book = {"links": links, "details": {"usage": "u", "resets": "r"}}
    page = render(monkeypatch, book, now=rows("1", grant="g", window="w"))
    parts = (
        "<h1>",
        "<h2>Current check",
        '<a class="btn primary" href="https://a.example/a">',
        '<a class="btn" href="https://a.example/b">',
        "<h2>Operator steps",
        "<h2>Codex grant windows",
        "<h2>Past hour",
        "<footer",
    )
    places = [page.index(part) for part in parts]
    assert places == sorted(places)


def test_the_grant_windows(monkeypatch):
    def query(expr, end=None):
        value = {"usage": "41.2371", "resets": str(NOW + 3600)}.get(expr)
        found = rows(value, grant="a", window="week") if value else []
        return found + (rows("7", grant="b", window="week") if expr == "usage" else [])

    monkeypatch.setattr(APP, "query", query)
    details = {"usage": "usage", "resets": "resets"}
    monkeypatch.setitem(APP.BOOKS, "DemoAlert", BOOK | {"details": details})
    page = APP.runbook_page("DemoAlert", {}).decode()
    cells = re.findall(r"<td .*?>(.*?)</td>", section(page, "Codex grant windows")[1])
    assert cells == [
        '<span title="41.2371">41.24</span>%',
        '<time datetime="2026-12-25T14:05Z">25 Dec, 14:05 UTC</time>',
        '<span title="7">7</span>%',
        "unreported",
    ]


# Texts that wrap


def pieces(html):
    """The parts of a text between two places where it can wrap."""
    return re.split(r"<wbr>|\s", html)


@pytest.mark.parametrize("value", ["x" * 60, "a-b_c.d/e:f,g=h" * 4, "<&" * 30])
def test_a_long_label_can_wrap_and_stays_the_same(value):
    html = APP.labels({"metric": {"__name__": "up", "pod": value}})
    text, _ = read_text(html)
    assert text == f"pod={value}"
    assert set(re.findall("<.*?>", html)) == {"<wbr>"}
    # The room of a label beside its value at 320 px.
    assert max(len(read_text(piece)[0]) for piece in pieces(html)) <= 12


def test_a_label_can_wrap_after_each_sign():
    html = APP.labels({"metric": {"a_b": "c/d:e.f-g", "h": "i"}})
    parts = ["a_", "b=", "c/", "d:", "e.", "f-", "g,", " h=", "i"]
    assert html.split("<wbr>") == parts


@pytest.mark.parametrize("name", NAMES)
def test_a_title_has_no_long_run(name):
    html = APP.soft_name(name)
    assert html.replace("<wbr>", "") == name
    assert max(map(len, html.split("<wbr>"))) <= 14


@pytest.mark.parametrize(
    ("value", "short"),
    [
        ("97.33333333", "97.33"),
        ("0.0042", "0.0042"),
        ("0.00421234", "0.004212"),
        ("1234", "1234"),
        ("90.0", "90"),
        ("0", "0"),
        ("86400", "86400"),
        ("1200000000", "1.2e+09"),
        ("-3.14159", "-3.142"),
        ("NaN", "NaN"),
        ("+Inf", "+Inf"),
    ],
)
def test_a_number_is_short_and_its_title_is_exact(value, short):
    assert APP.exact(value) == f'<span title="{value}">{short}</span>'


# The steps


@pytest.mark.parametrize("params", [{}, {"namespace": ["demo"], "node": ["a.b-c"]}])
@pytest.mark.parametrize("name", NAMES)
def test_the_steps_keep_each_character_and_line(monkeypatch, name, params):
    answer(monkeypatch)
    page = APP.runbook_page(name, params).decode()
    text, _ = read_text(section_steps(page))
    assert text == APP.fill(APP.BOOKS[name]["steps"], params)


def section_steps(page):
    start = page.index('<div class="section-body book">') + 31
    return page[start : page.index("</div></section>", start)]


COUNTS = ("{8}", "{4}", "{12}")
COUNT_BOOKS = ("NodeDiskCritical", "NodeDiskFilling", "NodeDiskPressure")


@pytest.mark.parametrize("params", [{}, {"node": ["demo"], "8": ["x"]}])
@pytest.mark.parametrize("name", COUNT_BOOKS)
def test_a_regex_count_stays_as_the_book_has_it(monkeypatch, name, params):
    answer(monkeypatch)
    text, _ = read_text(section_steps(APP.runbook_page(name, params).decode()))
    for count in COUNTS:
        in_book = APP.BOOKS[name]["steps"].count(count)
        assert text.count(count) == in_book > 0


@pytest.mark.parametrize("name", COUNT_BOOKS)
def test_a_link_cannot_fill_a_regex_count(monkeypatch, name):
    answer(monkeypatch)
    pages = [get(path)[2].decode() for path in (f"/{name}", f"/{name}?8=x&4=y&12=z")]
    assert section_steps(pages[0]) == section_steps(pages[1])


@pytest.mark.parametrize("name", NAMES)
def test_a_brace_group_is_a_placeholder_or_stays(monkeypatch, name):
    answer(monkeypatch)
    text, _ = read_text(section_steps(APP.runbook_page(name, {}).decode()))
    for group in re.findall(r"\{[^{}]*\}", APP.BOOKS[name]["steps"]):
        # The pattern is a literal, so a change of the server cannot change it.
        assert re.fullmatch(r"\{[A-Za-z_][A-Za-z0-9_]*\}", group) or group in text


@pytest.mark.parametrize("name", NAMES)
def test_no_command_has_a_backtick(name):
    # Neither pattern of a command reads a quote or a backtick.
    lines = APP.BOOKS[name]["steps"].split("\n")
    wrong = [x for x in lines if "`" in x and APP.is_command(x.replace("`", "'"))]
    assert not wrong, (
        "The page shows a line with a backtick as prose, and a copy of it has no "
        f"backtick. Write $(...) in the command: {wrong}"
    )


class Asked(dict):
    """Label values that keep the names that fill asks for."""

    def __init__(self):
        super().__init__()
        self.names = []

    def get(self, name):
        self.names.append(name)


@pytest.mark.parametrize("name", NAMES)
def test_a_book_has_each_placeholder_except_a_number(name):
    book = APP.BOOKS[name]
    links = [link[key] for link in book.get("links", []) for key in ("label", "url")]
    for text in (book["steps"], *links):
        asked = Asked()
        APP.fill(text, asked)
        # The pattern of the time when a count was a placeholder too.
        names = re.findall(r"\{(\w+)\}", text)
        assert asked.names == [n for n in names if not re.fullmatch("[0-9]+", n)]


def commands(name):
    return read_text(APP.steps_html(APP.BOOKS[name]["steps"]))[1]


@pytest.mark.parametrize("name", ["NodeDiskCritical", "NodeDiskFilling"])
def test_rule_2_a_block_with_a_comment_is_one_box(name):
    html = APP.steps_html(APP.BOOKS[name]["steps"])
    blocks = [
        block for block in APP.BOOKS[name]["steps"].split("\n\n") if block[:2] == "# "
    ]
    assert len(blocks) == html.count("<pre") == 4
    assert commands(name) == "\n".join(blocks).split("\n")


@pytest.mark.parametrize(
    ("name", "line", "command"),
    [
        ("AlertRelayDown", "kubectl -n prometheus describe deployment alert-relay", 1),
        ("PodsUnschedulable", "export KUBECONFIG=~/.kube/factory-sessions.yaml", 1),
        # No option, no pipe and no assignment.
        ("NodeDriveHealthMissing", "systemctl status udisks2", 0),
        # An assignment is in it, but it ends as a sentence.
        ("CloudflareCredentialRefused", "factory-cloudflare-api-token: ", 0),
    ],
)
def test_rule_3_command_lines(name, line, command):
    lines = APP.BOOKS[name]["steps"].split("\n")
    (line,) = (other for other in lines if other.startswith(line))
    assert (line in commands(name)) == bool(command)


def test_rule_3_lines_that_follow_each_other_are_one_box():
    html = APP.steps_html(APP.BOOKS["PodsUnschedulable"]["steps"])
    assert html.count("<pre") == 1
    assert html.count('class="command"') == 4


@pytest.mark.parametrize(
    ("name", "steps"), [("SandboxCPUThrottled", 3), ("BosunArchiveWritesLost", 5)]
)
def test_rule_4_steps_are_one_list_with_the_numbers_of_the_book(name, steps):
    html = APP.steps_html(APP.BOOKS[name]["steps"])
    assert html.count("<ol>") == 1
    numbers = re.findall(r'<li value="(\d+)">', html)
    assert numbers == [str(number) for number in range(1, steps + 1)]


def test_rule_4_a_step_holds_its_lines():
    html = APP.steps_html(APP.BOOKS["BosunArchiveWritesLost"]["steps"])
    second = html.split("<li ")[2]
    assert "Check that it has a primary.</p>\n<div" in second
    assert "get cluster factory-db</span></code></pre></div></li>" in second


@pytest.mark.parametrize(
    ("name", "lines"),
    [
        ("FactoryConnectorStalled", 5),
        ("CNPGBackupRetentionExceeded", 5),
    ],
)
def test_rule_5_lines_of_prose_are_one_paragraph(name, lines):
    html = APP.steps_html(APP.BOOKS[name]["steps"])
    assert html.count("<p>") == 1
    assert html.count("<br>") == lines - 1


@pytest.mark.parametrize(
    ("name", "code"),
    [
        ("FactoryCodexQuotaLow", "connector cancel"),
        ("NodeDiskPressure", "df -h /"),
    ],
)
def test_rule_6_a_text_between_backticks_is_code(name, code):
    html = re.sub("<wbr>|</?span.*?>", "", APP.steps_html(APP.BOOKS[name]["steps"]))
    assert f"<code>{code}</code>" in html


def test_rule_6_a_line_with_an_odd_backtick_stays():
    assert APP.steps_html("Use `a` or `b.") == "<p>Use `a` or `b.</p>"


# The graph


def figures(monkeypatch, *series, **book):
    page = render(monkeypatch, book, past=history(*series))
    return section(page, "Past hour")


def test_a_graph_with_a_limit(monkeypatch):
    _, body = figures(monkeypatch, ["40", "80", "60"])
    assert "lowest 40, highest 80, now 60, limit 90</figcaption>" in body
    # The range holds the limit: 90 is at the top and 40 at the bottom.
    assert 'class="limit" d="M0,4.0H300"' in body
    assert 'd="M290.0,96.0h0L295.0,22.4L300.0,59.2"' in body
    assert "<text" not in body
    assert re.findall(r"<time .*?>(.*?)</time>", body) == ["12:05", "13:05"]


def test_a_graph_of_another_query_has_no_limit(monkeypatch):
    _, body = figures(monkeypatch, ["40", "80"], graph="b")
    assert "lowest 40, highest 80, now 80</figcaption>" in body
    assert "limit" not in body


def test_a_missing_sample_is_a_gap(monkeypatch):
    _, body = figures(monkeypatch, ["1", "1", None, "NaN", "1"], graph="b")
    assert 'd="M280.0,50.0h0L285.0,50.0M300.0,50.0h0"' in body


def test_a_series_that_ended_has_no_value_now(monkeypatch):
    page = render(monkeypatch, past=history(["1", "2"], end=NOW - 1200))
    body = section(page, "Past hour")[1]
    assert "highest 2, last 2 at <time" in body
    assert ">12:45</time>" in body


@pytest.mark.parametrize("newest", ["+Inf", "NaN"])
def test_the_value_of_now_is_the_newest_sample(monkeypatch, newest):
    _, body = figures(monkeypatch, ["1", "2"], ["2", "1", newest])
    captions = re.findall(r"</span> (.*?)</figcaption>", body)
    # It breaks the rule, so its graph comes first.
    assert captions == [
        f"lowest 1, highest 2, now {newest}, limit 90",
        "lowest 1, highest 2, now 2, limit 90",
    ]


def test_a_graph_with_many_series(monkeypatch):
    values = [["95", "10"]] * 27 + [["10", "95"]] * 3
    _, body = figures(monkeypatch, *values)
    names = re.findall(r'class="labels">(.*?)</span>', body)
    assert len(names) == body.count("<svg") == 12
    # The series that break the rule now come first.
    assert [name.replace("<wbr>", "") for name in names[:4]] == [
        "pod=pod-27",
        "pod=pod-28",
        "pod=pod-29",
        "pod=pod-0",
    ]
    assert body.endswith('<p class="more">18 more series are not shown.</p>')


@pytest.mark.parametrize("series", [[], [["NaN", "NaN"]]])
def test_a_graph_with_no_sample(monkeypatch, series):
    assert figures(monkeypatch, *series) == (
        "empty",
        '<p class="why">Prometheus has no sample for the past hour.</p>',
    )


def test_a_graph_whose_read_failed(monkeypatch):
    page = render(monkeypatch, now=rows("1"), past=TimeoutError())
    assert section(page, "Past hour")[0] == "failed"
    assert fact(page, "Check") == "Passed"


def test_the_graph_asks_for_the_hour_before_the_page(monkeypatch):
    asked = []

    def urlopen(url, timeout):
        asked.append((urlsplit(url).path, parse_qs(urlsplit(url).query), timeout))
        raise TimeoutError

    monkeypatch.setattr(APP, "urlopen", urlopen)
    monkeypatch.setitem(APP.BOOKS, "DemoAlert", BOOK)
    APP.runbook_page("DemoAlert", {})
    hour = {"start": [str(NOW - 3600)], "end": [str(NOW)], "step": ["60"]}
    assert asked == [
        ("/api/v1/query", {"query": ["a"]}, 4),
        ("/api/v1/query_range", {"query": ["a"]} | hour, 4),
    ]


# The index


def test_the_index_has_each_book_in_the_group_of_its_first_word():
    page = APP.index_page().decode()
    groups = {
        first: re.findall(r'<li class="row"><a href="/(\w+)">', names)
        for first, names in re.findall(r"<h3>(\w+)</h3>(.*?)</ul>", page)
    }
    assert sorted(name for names in groups.values() for name in names) == NAMES
    assert all(name.startswith(word) for word in groups for name in groups[word])
    assert {"CNPG", "Factory", "Node"} <= set(groups)
    assert "CNPGWALArchiveStuck" in groups["CNPG"]


# The safety of the page


def get(path):
    with APP.ThreadingHTTPServer(("127.0.0.1", 0), APP.Handler) as server:
        thread = Thread(target=server.serve_forever)
        thread.start()
        try:
            conn = HTTPConnection(*server.server_address, timeout=5)
            conn.request("GET", path)
            response = conn.getresponse()
            return response.status, dict(response.getheaders()), response.read()
        finally:
            conn.close()
            server.shutdown()
            thread.join()


@pytest.mark.parametrize("path", ["/", "/ArgoCDAppStuck"])
def test_the_answer_of_the_server(monkeypatch, path):
    answer(monkeypatch)
    status, headers, _ = get(path)
    assert status == 200
    assert set(headers) == {"Server", "Date", "Content-Type", "Cache-Control"}
    assert headers["Cache-Control"] == "no-store"
    assert get("/Unknown")[0] == get("/style.css")[0] == 404


@pytest.mark.parametrize(
    "value", ["<script>alert(1)</script>", '"onclick="x', "../../secrets", "a b"]
)
def test_a_crafted_value_does_not_reach_the_page(monkeypatch, value):
    answer(monkeypatch)
    for name in ("ArgoCDAppStuck", "CNPGPrimaryMissing", "NodeDriveFailing"):
        keys = ("name", "namespace", "cluster", "node", "device", "extra")
        query = "&".join(f"{key}={quote(value)}" for key in keys)
        page = get(f"/{name}?{query}")[2]
        assert page == get(f"/{name}")[2]


def test_a_label_of_prometheus_is_escaped(monkeypatch):
    bad = '<script>"x"</script>'
    page = render(
        monkeypatch,
        now=rows("1", job=bad),
        past=[{"metric": {"job": bad}, "values": [[NOW, "1"]]}],
    )
    assert "<script" not in page
    assert page.count("&lt;script&gt;&quot;x&quot;&lt;") == 2


# The style


def test_the_page_loads_nothing_from_another_place(monkeypatch):
    page = render(monkeypatch, now=rows("1", "95"), past=history(["1", "2"]))
    for html in (page, APP.index_page().decode()):
        assert not re.search(r"<(script|link|img|iframe|object|base|meta http)", html)
        assert not re.search(r"\s(src|on\w+|style)=", html)
        assert "@import" not in html
        urls = re.findall(r"url\((.*?)\)", html)
        assert all(url.startswith('"data:') for url in urls)


def own_rules():
    """The selector and the declarations of each rule after the block."""
    block, own = APP.STYLE.split("/* kit-block:end */")
    assert "/* kit-block:begin base " in block
    own = re.sub(r"/\*.*?\*/", "", own, flags=re.S)
    return [
        (" ".join(selector.split()), re.findall(r"([\w-]+):\s*([^;]+);", body))
        for selector, body in re.findall(r"([^{}]+)\{([^{}]*)\}", own)
    ]


def test_the_steps_keep_their_spaces_and_wrap():
    rules = {selector: dict(body) for selector, body in own_rules()}
    assert rules[".book p"] == {"white-space": "pre-wrap"}
    assert rules[".book .code"] == {"overflow": "visible"}
    code = rules[".book .code code"]
    assert code["white-space"] == "pre-wrap"
    assert code["width"] == "auto"
    # No other rule of the page gives a part a scroll of its own.
    for selector, body in own_rules():
        for name, value in body:
            if name in ("overflow", "overflow-x", "overflow-y"):
                assert value == "visible", selector


def test_the_page_rules_use_the_roles_of_the_block():
    declarations = [pair for _, body in own_rules() for pair in body]
    assert declarations
    paint = re.compile("color|background|border|outline|stroke|fill|shadow")
    for name, value in declarations:
        rest = re.sub(r"calc\(.*\)|var\(--[\w-]+\)", "", value).split()
        assert not re.search(r"#|\b(rgb|hsl|hwb|lab|lch|oklab|oklch|color)", value)
        if paint.search(name) and name not in (
            "stroke-width",
            "stroke-linecap",
            "stroke-linejoin",
        ):
            assert set(rest) <= {"solid"}, (name, value)
        if name.startswith("font"):
            assert "calc" not in value, value
            # A weight, a line height, and a size that is large enough.
            for part in rest:
                size = re.fullmatch(r"([\d.]+)rem", part)
                assert part == "/" or re.fullmatch(r"[\d.]+", part) or size, value
                assert not size or float(size[1]) >= 0.875, value


@pytest.mark.parametrize("style", [None, ""])
def test_a_page_without_its_style_still_reads(monkeypatch, tmp_path, style):
    for name in ("server.py", "BosunArchiveWritesLost.json"):
        shutil.copy(FOLDER / name, tmp_path / name)
    if style is not None:
        (tmp_path / "style.css").write_text(style)
    app = load(tmp_path)
    monkeypatch.setattr(app, "query", lambda *args: [])
    page = app.runbook_page("BosunArchiveWritesLost", {}).decode()
    assert "<style" not in page
    text, _ = read_text(section_steps(page))
    assert text == app.BOOKS["BosunArchiveWritesLost"]["steps"]
    assert "<h1>" in app.index_page().decode()


def test_the_config_map_ships_each_file():
    generators = yaml.safe_load((HERE / "kustomization.yaml").read_text())
    files = next(
        generator["files"]
        for generator in generators["configMapGenerator"]
        if generator["name"] == "runbooks"
    )
    books = [f"runbooks/{name}.json" for name in NAMES]
    assert sorted(files) == sorted(["runbooks/server.py", "runbooks/style.css", *books])
    size = sum((HERE / file).stat().st_size for file in files)
    assert size < 1024 * 1024
