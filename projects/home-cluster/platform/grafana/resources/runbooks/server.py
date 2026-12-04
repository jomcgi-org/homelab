"""Serve reviewed runbooks using the Prometheus read API."""

import json
import math
import operator
import re
import socket
import time
from datetime import UTC, datetime
from html import escape
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, quote, urlencode, urlsplit
from urllib.request import urlopen

BOOKS = {
    p.stem: json.loads(p.read_text()) for p in Path(__file__).parent.glob("*.json")
}
API = "http://prometheus.prometheus.svc:9090/api/v1/"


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

    out = re.sub(r"\{(\w+)\}", sub, text)
    return None if url and missing else out


def link_buttons(book, params):
    links = []
    for item in book.get("links", []):
        href = fill(item["url"], params, url=True)
        if href:
            links.append(
                f'<a class="btn" href="{escape(href)}">{escape(fill(item["label"], params))}</a>'
            )
    return f'<nav class="actions">{"".join(links)}</nav>' if links else ""


def query(expr, history=False):
    params = {"query": expr}
    endpoint = "query"
    if history:
        now = int(time.time())
        endpoint = "query_range"
        params.update(start=now - 3600, end=now, step=60)
    with urlopen(API + endpoint + "?" + urlencode(params), timeout=4) as response:
        return json.load(response)["data"]["result"]


def labels(series):
    return escape(
        ", ".join(f"{k}={v}" for k, v in series["metric"].items() if k != "__name__")
    )


def graph(expr):
    parts = []
    for series in query(expr, history=True):
        points = [
            (int(t), float(v)) for t, v in series["values"] if math.isfinite(float(v))
        ]
        if not points:
            continue
        ts, ys = zip(*points)
        coords = " ".join(
            f"{(t - min(ts)) * 300 / max(1, max(ts) - min(ts)):.1f},{54 - (v - min(ys)) * 50 / (max(ys) - min(ys) or 1):.1f}"
            for t, v in points
        )
        parts.append(
            f'<p class="row"><span>{labels(series)}</span><b>{min(ys):g} to {max(ys):g}</b></p><svg viewBox="0 0 300 60" role="img" aria-label="Past hour"><polyline points="{coords}" fill="none" stroke="var(--ds-series-1)" stroke-width="2" vector-effect="non-scaling-stroke"/></svg>'
        )
    return "".join(parts) or "No samples"


def check(book, expr):
    rows = query(expr)
    compare = {
        "lt": operator.lt,
        "le": operator.le,
        "ge": operator.ge,
        "gt": operator.gt,
    }
    passed = all(
        compare[book["condition"]](float(row["value"][1]), book["limit"])
        for row in rows
    )
    state, text = (
        (("ok", "Pass") if passed else ("err", "Fail"))
        if rows
        else ("warn", "Unknown · no samples")
    )
    return f'<p><span class="chip {state}">{text}</span></p>' + "".join(
        f'<p class="row"><span>{labels(row)}</span><b>{escape(row["value"][1])}</b></p>'
        for row in rows
        if "empty_label" not in book or row["metric"].get(book["empty_label"])
    )


def quota(details):
    usage = query(details["usage"])
    resets = {
        (r["metric"]["grant"], r["metric"]["window"]): datetime.fromtimestamp(
            float(r["value"][1]), UTC
        ).isoformat()
        for r in query(details["resets"])
    }
    return (
        "".join(
            f'<p class="row"><span>{labels(row)}</span><b>{escape(row["value"][1])}% · Reset: {resets.get((row["metric"]["grant"], row["metric"]["window"]), "unreported")}</b></p>'
            for row in usage
        )
        or "No usage reported"
    )


def section(title, render, *args):
    try:
        body = render(*args)
    except (OSError, ValueError, KeyError, OverflowError):
        body = "Live data unavailable"
    return f"<section><h2>{title}</h2>{body}</section>"


# A reviewed action ID selects its preview route and service. Book content and
# alert query parameters cannot supply a destination or command.
ACTIONS = {
    "kagent-revert": (
        "runbook-kagent-revert.grafana.svc",
        "/actions/kagent-revert",
        "Review locked sessions",
    ),
}


def action_buttons(book):
    forms = []
    for action_id in book.get("actions", []):
        service, route, label = ACTIONS[action_id]
        if service_available(service):
            forms.append(
                f'<form method="get" action="{route}"><button>{label}</button></form>'
            )
    return "".join(forms)


def service_available(service):
    try:
        socket.getaddrinfo(service, 8080)
    except OSError:
        return False
    return True


# Tokens copied from projects/design-system/tokens/technical-drawing.css
# (light and dark boundaries). A ConfigMap cannot load files outside this
# directory, so the values are inlined. No web font is fetched: the stack falls
# back to the system fonts the tokens name.
STYLE = """
:root{--ds-surface:#fff;--ds-surface-raised:#f5f6f8;--ds-ink:#26231c;--ds-ink-muted:#625d50;--ds-ink-faint:#6b6658;--ds-line:#d5d7dc;--ds-line-strong:#77766f;--ds-accent:#1f4f9f;--ds-on-accent:#fff;--ds-ok:#0b7f47;--ds-warn:#8a5700;--ds-err:#b42328;--ds-series-1:#0b6bff;color-scheme:light}
@media(prefers-color-scheme:dark){:root{--ds-surface:#181a20;--ds-surface-raised:#1c1e26;--ds-ink:#e8e5dc;--ds-ink-muted:#a5a297;--ds-ink-faint:#9b988e;--ds-line:#393b43;--ds-line-strong:#82847e;--ds-accent:#d3a45f;--ds-on-accent:#181a20;--ds-ok:#6fbf8d;--ds-warn:#d0a050;--ds-err:#ff8377;--ds-series-1:#63a8ff;color-scheme:dark}}
*{box-sizing:border-box}
body{margin:0;background:var(--ds-surface);color:var(--ds-ink);font:1rem/1.55 "Schibsted Grotesk","Avenir Next","Segoe UI",system-ui,sans-serif;overflow-wrap:anywhere}
main{max-width:52rem;margin:auto;padding:24px 16px 60px}
.kicker{font:.75rem/1 ui-monospace,"SF Mono","Cascadia Mono",monospace;letter-spacing:.08em;text-transform:uppercase;color:var(--ds-ink-faint);margin:0 0 12px}
h1{font-size:1.75rem;line-height:1.15;margin:0 0 24px;letter-spacing:-.01em}
h2{font:.75rem/1 ui-monospace,"SF Mono","Cascadia Mono",monospace;letter-spacing:.08em;text-transform:uppercase;color:var(--ds-ink-muted);margin:0;padding:12px 16px;border-bottom:1px solid var(--ds-line)}
section{background:var(--ds-surface-raised);border:1px solid var(--ds-line-strong);margin:0 0 16px}
section>*:not(h2){margin-left:16px;margin-right:16px}
section>h2+*{margin-top:16px}
section>*:last-child{margin-bottom:16px}
p{margin:8px 0}
.row{display:flex;justify-content:space-between;gap:16px;border-bottom:1px solid var(--ds-line);padding-bottom:8px;font:.875rem/1.4 ui-monospace,"SF Mono","Cascadia Mono",monospace}
.row b{font-weight:600;white-space:nowrap}
.chip{display:inline-block;padding:2px 10px;border:1px solid currentColor;font:600 .8125rem/1.5 ui-monospace,"SF Mono","Cascadia Mono",monospace;text-transform:uppercase;letter-spacing:.06em}
.chip.ok{color:var(--ds-ok)}.chip.err{color:var(--ds-err)}.chip.warn{color:var(--ds-warn)}
.actions{display:flex;flex-wrap:wrap;gap:8px;margin:0 0 16px}
.btn,button{display:inline-block;background:var(--ds-accent);color:var(--ds-on-accent);border:1px solid var(--ds-accent);padding:8px 16px;font:600 .9375rem/1.4 inherit;font-family:inherit;text-decoration:none;cursor:pointer}
.btn+.btn,form+.btn{background:transparent;color:var(--ds-accent)}
.btn:hover,button:hover{filter:brightness(1.1)}
.btn:focus-visible,button:focus-visible,a:focus-visible{outline:2px solid var(--ds-accent);outline-offset:2px}
a{color:var(--ds-accent)}
form{display:inline-block;margin:0 8px 16px 0}
pre{white-space:pre-wrap;margin:0;font:.875rem/1.6 ui-monospace,"SF Mono","Cascadia Mono",monospace;color:var(--ds-ink)}
svg{display:block;width:100%;max-width:32rem;height:60px;margin:8px 0;border-bottom:1px solid var(--ds-line)}
.index a{display:block;padding:8px 0;border-bottom:1px solid var(--ds-line);text-decoration:none;font:.9375rem/1.4 ui-monospace,"SF Mono","Cascadia Mono",monospace}
"""


def page(name, kicker, content):
    return (
        '<!doctype html><html lang="en"><meta charset="utf-8">'
        '<meta name="viewport" content="width=device-width,initial-scale=1">'
        f"<title>{escape(name)}</title><style>{STYLE}</style>"
        f'<main><p class="kicker">{escape(kicker)}</p><h1>{escape(name)}</h1>{content}</main>'
    ).encode()


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        url = urlsplit(self.path)
        name = url.path.removeprefix("/")
        if not name:
            title, kicker = "Factory runbooks", "Runbooks"
            content = (
                '<section class="index"><h2>Alerts</h2>'
                + "".join(
                    f'<a href="/{escape(key)}">{escape(key)}</a>'
                    for key in sorted(BOOKS)
                )
                + "</section>"
            )
        elif name in BOOKS:
            book = BOOKS[name]
            params = parse_qs(url.query)
            title, kicker = name, "Runbook"
            content = section("Current check", check, book, bind(book["check"], params))
            content += link_buttons(book, params)
            content += action_buttons(book)
            if "details" in book:
                content += section("Codex grant windows", quota, book["details"])
            content += section("Past hour", graph, bind(book["graph"], params))
            content += (
                "<section><h2>Operator steps</h2><pre>"
                + escape(fill(book["steps"], params))
                + "</pre></section>"
            )
        else:
            self.send_error(404)
            return
        body = page(title, kicker, content)
        self.send_response(200)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(body)


if __name__ == "__main__":
    ThreadingHTTPServer(("", 8080), Handler).serve_forever()
