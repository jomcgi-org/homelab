"""Exercise the alert page as an operator opening a reviewed action."""

import importlib.util
import runpy
from html.parser import HTMLParser
from http.client import HTTPConnection
from pathlib import Path
from threading import Thread


class Forms(HTMLParser):
    def __init__(self):
        super().__init__()
        self.forms = []

    def handle_starttag(self, tag, attrs):
        if tag == "form":
            self.forms.append(dict(attrs))


def test_reviewed_actions_on_alert_pages(monkeypatch):
    spec = importlib.util.spec_from_file_location(
        "runbooks", Path(__file__).parent / "runbooks/server.py"
    )
    app = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(app)
    assert app.ACTIONS == {}
    assert "KagentSuspendTimedOut" not in app.BOOKS
    assert "KagentSessionsWedged" not in app.BOOKS
    assert "FactoryKagentSendRefused" not in app.BOOKS
    assert "AteActorSuspendFailed" not in app.BOOKS
    assert "IntsecPoolNoAcceptedSend" not in app.BOOKS
    assert "FactoryConnectorNoWriter" not in app.BOOKS
    assert "FactoryConnectorWriterFlapping" not in app.BOOKS
    assert "FactoryReaperMissing" not in app.BOOKS
    assert "FactoryReaperFailing" not in app.BOOKS
    monkeypatch.setattr(app, "service_available", lambda _: True)
    monkeypatch.setattr(app, "query", lambda *args, **kwargs: [])
    with app.ThreadingHTTPServer(("127.0.0.1", 0), app.Handler) as server:
        thread = Thread(target=server.serve_forever)
        thread.start()
        try:

            def forms(name):
                conn = HTTPConnection(*server.server_address, timeout=2)
                try:
                    conn.request("GET", f"/{name}?action=unreviewed&pod=unreviewed")
                    response = conn.getresponse()
                    assert response.status == 200
                    parser = Forms()
                    # The style in the head has the selectors of each state.
                    page = response.read().decode().split("</head>")[1]
                    assert "<h2>Current check</h2>" in page
                    assert "<h2>Past hour</h2>" in page
                    assert 'data-load="failed"' not in page
                    parser.feed(page)
                    return parser.forms
                finally:
                    conn.close()

            for name in app.BOOKS:
                assert forms(name) == [], name
        finally:
            server.shutdown()
            thread.join()


def test_argocd_links_follow_alert_labels(monkeypatch):
    app = runpy.run_path(str(Path(__file__).parent / "runbooks/server.py"))
    book = app["BOOKS"]["ArgoCDAppStuck"]
    page = app["link_buttons"](book, {"name": ["renovate"]})
    assert (
        'href="https://factory-argocd.jomcgi.dev/applications/argocd/renovate"' in page
    )
    assert "?operation=true" in page
    assert "Open renovate in Argo CD" in page
    assert app["fill"](book["steps"], {"name": ["renovate"]}).startswith(
        "Argo CD reports renovate stuck."
    )
    # Without a valid app name only the static documentation link remains.
    for params in ({"name": ['x"><script>']}, {}):
        links = app["link_buttons"](book, params)
        assert links.count("<a ") == 1
        assert (
            'href="https://github.com/jomcgi-org/homelab/blob/main/docs/runbooks/argocd-outofsync.md#activation-and-rollback"'
            in links
        )
        assert "<script>" not in links


def test_a_page_query_selects_the_label_of_the_link():
    bind = runpy.run_path(str(Path(__file__).parent / "runbooks/server.py"))["bind"]
    query = 'up{pod=~"web-.*",pod=~@pod}'
    for params, matcher in (
        ({}, '=~".*"'),
        ({"pod": ["web-1"]}, '="web-1"'),
        # A crafted link stays inside the quotes.
        ({"pod": ['"} or vector(1) #']}, r'="\"} or vector(1) #"'),
    ):
        assert bind(query, params) == 'up{pod=~"web-.*",pod' + matcher + "}"
