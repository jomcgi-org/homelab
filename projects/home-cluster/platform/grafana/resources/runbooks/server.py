"""Serve reviewed runbooks using the Prometheus read API."""

import json
import math
import operator
import re
import socket
import time
from datetime import UTC, datetime
from html import escape
from http.client import HTTPException
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from itertools import groupby
from pathlib import Path
from urllib.parse import parse_qs, quote, urlencode, urlsplit
from urllib.request import urlopen

BOOKS = {
    p.stem: json.loads(p.read_text()) for p in Path(__file__).parent.glob("*.json")
}
API = "http://prometheus.prometheus.svc:9090/api/v1/"
TIMEOUT = 4
HOUR, STEP = 3600, 60
# The most series that the page draws.
SERIES = 12


def read_style():
    """The house style, or nothing: the page also reads as plain HTML."""
    try:
        return Path(__file__).with_name("style.css").read_text()
    except OSError:
        return ""


STYLE = read_style()


def bind(expr, params):
    def matcher(match):
        values = params.get(match[1])
        if not values:
            return '=~".*"'
        return "=" + json.dumps(values[0], ensure_ascii=False)

    return re.sub(r"=~@(\w+)", matcher, expr)


# Alert labels reach the page as query parameters. A value fills a book
# placeholder only if it looks like a Kubernetes or Argo CD name, so a crafted
# link cannot inject markup, a path or a different host. Book content fixes
# every destination.
PARAM = re.compile(r"[A-Za-z0-9][A-Za-z0-9._:-]{0,127}")


def fill(text, params, url=False):
    """Replace {label} with the alert's value. A URL needs every value."""
    missing = False

    def sub(match):
        nonlocal missing
        value = (params.get(match[1]) or [""])[0]
        if not PARAM.fullmatch(value):
            missing = True
            return f"<{match[1]}>"
        return quote(value, safe="") if url else value

    # A count of a regex in a command, such as {8}, is no placeholder.
    out = re.sub(r"\{([A-Za-z_][A-Za-z0-9_]*)\}", sub, text)
    return None if url and missing else out


# Places where a long text can wrap. A wbr leaves a copy of the text unchanged.
BREAK = re.compile(r"[=,/:_.-]|[^\s=,/:_.-]{24}(?=[^\s=,/:_.-])")
# A label stands beside its value, so on a phone it has room for few characters.
LABEL_BREAK = re.compile(r"[=,/:_.-]|[^\s=,/:_.-]{12}(?=[^\s=,/:_.-])")


def soft(text, places=BREAK):
    """Escape a text, with a wbr at each place where it can wrap."""
    ends = [0, *(match.end() for match in places.finditer(text)), len(text)]
    return "<wbr>".join(escape(text[a:b]) for a, b in zip(ends, ends[1:]))


OPTION = re.compile(r"-+\w[\w-]*=?")


def soft_words(text):
    """Escape a text, with places to wrap only in its long words."""
    return "".join(map(soft_word, re.split(r"(\s+)", text)))


def soft_word(word):
    option = OPTION.match(word)
    # A browser can break a line after the hyphen of an option.
    head = f'<span class="option">{option[0]}</span>' if option else ""
    rest = word[option.end() :] if option else word
    if len(word) <= 24:
        return head + escape(rest)
    return (head and head + "<wbr>") + soft(rest)


def soft_name(name):
    """Escape an alert name, with a place to wrap before each word."""
    return "<wbr>".join(map(escape, re.split(r"(?<=[a-z0-9])(?=[A-Z])", name)))


def link_buttons(book, params):
    links = []
    for item in book.get("links", []):
        href = fill(item["url"], params, url=True)
        if href:
            primary = "" if links else " primary"
            links.append(
                f'<a class="btn{primary}" href="{escape(href)}">'
                f"<span>{soft_words(fill(item['label'], params))}</span></a>"
            )
    return "".join(links)


def query(expr, end=None):
    """The samples of now, or with an end those of the hour before it."""
    params = {"query": expr}
    endpoint = "query"
    if end is not None:
        endpoint = "query_range"
        params.update(start=end - HOUR, end=end, step=STEP)
    with urlopen(API + endpoint + "?" + urlencode(params), timeout=TIMEOUT) as response:
        return json.load(response)["data"]["result"]


def labels(series):
    names = (f"{k}={v}" for k, v in series["metric"].items() if k != "__name__")
    return soft(", ".join(names), LABEL_BREAK)


def number(value):
    """A value with at most four significant digits."""
    exact_value = float(value)
    if not math.isfinite(exact_value):
        return escape(str(value))
    return f"{float(f'{exact_value:.4g}'):g}"


def exact(value):
    """The short form of a value, with the full one in its title."""
    return f'<span title="{escape(str(value))}">{number(value)}</span>'


def moment(seconds, form="%H:%M"):
    time_ = datetime.fromtimestamp(seconds, UTC)
    return f'<time datetime="{time_:%Y-%m-%dT%H:%MZ}">{time_.strftime(form)}</time>'


# The test of each condition, and its words on the page.
CONDITIONS = {
    "lt": (operator.lt, "under"),
    "le": (operator.le, "at most"),
    "ge": (operator.ge, "at least"),
    "gt": (operator.gt, "over"),
}


def keeps(book, value):
    return CONDITIONS[book["condition"]][0](float(value), book["limit"])


def checked(book, value):
    """A value of the check. The short form is never on the other side of the limit."""
    if keeps(book, value) == keeps(book, number(value)):
        return exact(value)
    return f'<span class="full">{escape(str(value))}</span>'


FAILED = '<span class="state" data-state="failed">Failed</span>'


def check(book, expr):
    """The result of the check, and its rule and rows for the page."""
    rows = query(expr)
    if not rows:
        return "Unknown", ""
    passed = all(keeps(book, row["value"][1]) for row in rows)
    # The values that break the rule come first.
    shown = sorted(
        (
            row
            for row in rows
            if "empty_label" not in book or row["metric"].get(book["empty_label"])
        ),
        key=lambda row: keeps(book, row["value"][1]),
    )
    rule = f"{CONDITIONS[book['condition']][1]} {number(book['limit'])}"
    body = f"<p>The check passes when each value is {rule}.</p>"
    if shown:
        body += table(
            ("Series", "Value"),
            (
                (
                    labels(row) or "No label",
                    ("" if keeps(book, row["value"][1]) else FAILED + " ")
                    + checked(book, row["value"][1]),
                )
                for row in shown
            ),
        )
    return "Passed" if passed else "Failed", body


def table(heads, rows):
    """A table with the labels of a series in the first cell of each row."""
    first, *others = heads
    head = f'<th scope="col">{first}</th>' + "".join(
        f'<th scope="col" class="num">{name}</th>' for name in others
    )
    body = "".join(
        f'<tr><th scope="row" class="labels">{name}</th>'
        + "".join(
            f'<td class="num" data-label="{label}">{cell}</td>'
            for label, cell in zip(others, cells)
        )
        + "</tr>"
        for name, *cells in rows
    )
    # On a phone, a row with more than one value is a record.
    stack = " stack" if len(others) > 1 else ""
    return (
        f'<div class="table-wrap"><table class="table{stack}">'
        f"<thead><tr>{head}</tr></thead><tbody>{body}</tbody></table></div>"
    )


def quota(details):
    usage = query(details["usage"])
    resets = {
        (r["metric"]["grant"], r["metric"]["window"]): moment(
            float(r["value"][1]), "%d %b, %H:%M UTC"
        )
        for r in query(details["resets"])
    }
    if not usage:
        return ""
    return table(
        ("Grant window", "Used", "Resets"),
        (
            (
                labels(row),
                exact(row["value"][1]) + "%",
                resets.get((row["metric"]["grant"], row["metric"]["window"]))
                or "unreported",
            )
            for row in usage
        ),
    )


def graph(book, expr, end):
    # The limit is the one of the check, so another query has none.
    limit = book["limit"] if book["graph"] == book["check"] else None
    lines = []
    for series in query(expr, end):
        points = [
            (int(t), float(v)) for t, v in series["values"] if math.isfinite(float(v))
        ]
        if points:
            # The newest sample can be one that the plot cannot show, such as +Inf.
            lines.append((labels(series), points, series["values"][-1]))
    if limit is not None:
        # The series that break the rule come first.
        lines.sort(key=lambda line: keeps(book, line[2][1]))
    figures = "".join(figure(*line, limit, end) for line in lines[:SERIES])
    if len(lines) > 1:
        figures = f'<div class="grid two">{figures}</div>'
    more = len(lines) - SERIES
    if more > 0:
        words = "is" if more == 1 else "are"
        figures += f'<p class="more">{more} more series {words} not shown.</p>'
    return figures


def figure(name, points, newest, limit, end):
    """The past hour of one series. Each word is HTML, so it keeps its size."""
    values = [value for _, value in points]
    low, high = min(values), max(values)
    bottom, top = (low, high) if limit is None else (min(low, limit), max(high, limit))

    def y(value):
        return 96 - (value - bottom) * 92 / (top - bottom) if top > bottom else 50

    path, last = "", None
    for at, value in points:
        place = f"{(at - end + HOUR) * 300 / HOUR:.1f},{y(value):.1f}"
        # A missing sample is a gap. A lone sample is a dot.
        joined = last is not None and at - last <= STEP
        path += f"L{place}" if joined else f"M{place}h0"
        last = at
    last, final = int(newest[0]), number(newest[1])
    # A series that ended in the hour has no value now.
    now = f"now {final}" if end - last <= STEP else f"last {final} at {moment(last)}"
    words = f"lowest {number(low)}, highest {number(high)}, {now}"
    line = ""
    if limit is not None:
        words += f", limit {number(limit)}"
        line = (
            f'<path class="limit" d="M0,{y(limit):.1f}H300" stroke-dasharray="6 4"'
            ' vector-effect="non-scaling-stroke"/>'
        )
    name = f'<span class="labels">{name}</span> ' if name else ""
    return (
        f'<figure class="figure"><figcaption class="claim">{name}{words}</figcaption>'
        '<svg class="plot" viewBox="0 0 300 100" preserveAspectRatio="none"'
        f' fill="none" stroke="currentColor" aria-hidden="true">{line}'
        f'<path class="line" d="{path}" vector-effect="non-scaling-stroke"/></svg>'
        f'<p class="times">{moment(end - HOUR)} {moment(end)}</p></figure>'
    )


def read(render, *args):
    """What render makes from live values, and the cause if they did not come."""
    try:
        return render(*args), ""
    except (OSError, HTTPException, ValueError, KeyError, OverflowError) as error:
        # urlopen puts the time limit of a connection in the reason.
        causes = (error, getattr(error, "reason", None))
        if any(isinstance(cause, TimeoutError) for cause in causes):
            return None, f"Prometheus did not answer in {TIMEOUT} seconds."
        return None, "Prometheus has a fault."


def section(title, body, extra="", load=""):
    """A section. Load is its data state, when it has no data."""
    classes = f"section-body {extra}" if extra else "section-body"
    state = f' data-load="{load}"' if load else ""
    return (
        f'<section class="section"><div class="section-head"><h2>{title}</h2></div>'
        f'<div class="{classes}"{state}>{body}</div></section>'
    )


def live(title, body, cause, empty):
    """A section with live values, or the sentence that says why it has none."""
    if cause:
        body = '<p class="state" data-state="failed">No data</p>'
        return section(title, f'{body}<p class="why">{cause}</p>', load="failed")
    if not body:
        return section(title, f'<p class="why">{empty}</p>', load="empty")
    return section(title, body)


STEP_LINE = re.compile(r"(\d+)\. (.*)")
COMMAND = re.compile(r"\s*(?:[a-z]|[A-Z_]\w*=)")
# An option, a pipe, an assignment or a semicolon at the end.
SHELL = re.compile(r"\s--?[A-Za-z]| \| |\w=|;$")


def is_command(line):
    return bool(
        "`" not in line
        and not line.endswith((".", ":"))
        and COMMAND.match(line)
        and SHELL.search(line)
    )


def code_box(lines):
    # Each line is one element, so a long one wraps with a hanging indent. The
    # line break is inside it: a copy of the box has each line once.
    rows = "\n".join(lines).splitlines(keepends=True)
    return (
        '<div class="code-box"><pre class="code"><code>'
        + "".join(f'<span class="command">{soft_words(row)}</span>' for row in rows)
        + "</code></pre></div>"
    )


def prose(lines):
    def line_html(line):
        if line.count("`") % 2:
            return soft_words(line)
        return "".join(
            f"<code>{soft_words(part)}</code>" if i % 2 else soft_words(part)
            for i, part in enumerate(line.split("`"))
        )

    return "<p>" + "<br>".join(map(line_html, lines)) + "</p>"


def lines_html(lines, step=False):
    """Command lines as code and the others as prose. A step starts in prose."""
    kinds = [is_command(line) for line in lines]
    if step:
        kinds[0] = False
    return "\n".join(
        (code_box if command else prose)([line for _, line in group])
        for command, group in groupby(zip(kinds, lines), key=lambda pair: pair[0])
    )


def block_html(block):
    lines = block.split("\n")
    if any(line.startswith("# ") for line in lines):
        return code_box(lines)
    lead, items = [], []
    for line in lines:
        if match := STEP_LINE.fullmatch(line):
            items.append((match[1], [match[2]]))
        else:
            (items[-1][1] if items else lead).append(line)
    parts = [lines_html(lead)] if lead else []
    if items:
        parts.append(
            "<ol>"
            + "\n".join(
                f'<li value="{number_}">{lines_html(body, step=True)}</li>'
                for number_, body in items
            )
            + "</ol>"
        )
    return "\n".join(parts)


def steps_html(text):
    """The form of the steps. It keeps each character and each line break."""
    parts = re.split(r"(\n\s*\n)", text)
    html = "".join(
        part if i % 2 else block_html(part) for i, part in enumerate(parts) if part
    )
    # Steps with a blank line between them are one list.
    return re.sub(r"</ol>(\s+)<ol>", r"\1", html)


# A reviewed action ID selects its preview route and service. Book content and
# alert query parameters cannot supply a destination or command.
ACTIONS = {}


def action_buttons(book):
    forms = []
    for action_id in book.get("actions", []):
        service, route, label = ACTIONS[action_id]
        if service_available(service):
            forms.append(
                f'<form method="get" action="{route}">'
                f'<button class="btn">{label}</button></form>'
            )
    return "".join(forms)


def service_available(service):
    try:
        socket.getaddrinfo(service, 8080)
    except OSError:
        return False
    return True


def page(name, kicker, facts, content):
    facts = "".join(f"<div><dt>{k}</dt><dd>{v}</dd></div>" for k, v in facts)
    style = f"<style>{STYLE}</style>" if STYLE else ""
    return (
        '<!doctype html><html lang="en"><head><meta charset="utf-8">'
        '<meta name="viewport" content="width=device-width,initial-scale=1">'
        f"<title>{escape(name)}</title>{style}</head>"
        '<body><main class="page"><header class="hero">'
        f'<p class="kicker"><span class="kicker-name">{escape(kicker)}</span></p>'
        f'<h1>{soft_name(name)}</h1><dl class="meta">{facts}</dl></header>'
        f"{content}</main></body></html>"
    ).encode()


def runbook_page(name, params):
    book = BOOKS[name]
    now = int(time.time())
    found, cause = read(check, book, bind(book["check"], params))
    result, rows = found or ("Unknown", "")
    content = live(
        "Current check", rows, cause, "Prometheus has no sample for this check."
    )
    if buttons := link_buttons(book, params) + action_buttons(book):
        content += f'<nav class="actions" aria-label="Actions">{buttons}</nav>'
    steps = steps_html(fill(book["steps"], params))
    content += section("Operator steps", steps, extra="book")
    if "details" in book:
        content += live(
            "Codex grant windows",
            *read(quota, book["details"]),
            "Prometheus has no sample for the grant windows.",
        )
    content += live(
        "Past hour",
        *read(graph, book, bind(book["graph"], params), now),
        "Prometheus has no sample for the past hour.",
    )
    content += (
        '<footer class="foot"><p>Source: Prometheus · '
        f"{moment(now, '%d %b %Y, %H:%M UTC')}</p></footer>"
    )
    facts = (
        ("Check", FAILED if result == "Failed" else result),
        ("Read", moment(now, "%H:%M UTC")),
    )
    return page(name, "Runbook", facts, content)


def first_words():
    """The first word of each name: CNPG, Factory, Node."""
    words = {
        name: re.match(r"[A-Z]+(?=[A-Z][a-z])|[A-Z][a-z]+|.+", name)[0]
        for name in BOOKS
    }
    # CNPGWALArchiveStuck has two acronyms, and the first one is a word of others.
    known = sorted(filter(str.isupper, words.values()), key=len)
    return {
        name: next((other for other in known if word.startswith(other)), word)
        for name, word in words.items()
    }


def index_page():
    words = first_words()
    names = sorted(BOOKS, key=lambda name: (words[name].casefold(), name))
    groups = "".join(
        f'<div class="group"><h3>{escape(first)}</h3><ul class="rows">'
        + "".join(
            f'<li class="row"><a href="/{escape(name)}">'
            f"<span>{soft_name(name)}</span></a></li>"
            for name in group
        )
        + "</ul></div>"
        for first, group in groupby(names, key=words.get)
    )
    facts = (("Alerts", len(BOOKS)),)
    content = section("Alerts", groups, extra="index")
    return page("Factory runbooks", "Runbooks", facts, content)


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        url = urlsplit(self.path)
        name = url.path.removeprefix("/")
        if not name:
            body = index_page()
        elif name in BOOKS:
            body = runbook_page(name, parse_qs(url.query))
        else:
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(body)


if __name__ == "__main__":
    ThreadingHTTPServer(("", 8080), Handler).serve_forever()
