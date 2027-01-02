"""Tests the rules of the build, the diagrams of the real documents and the built site."""

import hashlib
import os
import re
import xml.etree.ElementTree as ElementTree
from html.parser import HTMLParser
from pathlib import Path
from urllib.parse import unquote, urlsplit

import pytest

import build_site
import diagrams
from build_site import Document, SiteError, rewrite, slug_of

DIST = Path(os.environ["SITE_DIST"])
DOCS = {path.name: path for path in map(Path, os.environ["DOCS"].split())}
ROUTES = {
    "/": "README.md",
    "/architecture/": "ARCHITECTURE.md",
    "/security/": "SECURITY.md",
    "/cli/": "docs/cli.md",
    "/providers/": "docs/providers.md",
    # The pinned commit can be older than the API reference.
    **({"/api/": "docs/api.md"} if "api.md" in DOCS else {}),
    "/performance/": "docs/performance.md",
    "/multi-repo/": "docs/multi-repo.md",
}
SOURCES = {source: route for route, source in ROUTES.items()}
BLOB = "https://github.com/jomcgi-org/ate-ci-runner/blob/main/"
SVG = "{http://www.w3.org/2000/svg}"


def text_of(source):
    return DOCS[Path(source).name].read_text()


def mermaid_blocks(source):
    return re.findall(r"^```mermaid\n(.*?)^```", text_of(source), re.S | re.M)


class Page(HTMLParser):
    """The tags, the links and the ids of a page."""

    def __init__(self, html):
        super().__init__()
        self.html, self.tags, self.attributes = html, [], []
        self.links, self.ids = [], []
        self.feed(html)

    def handle_starttag(self, tag, attrs):
        self.tags.append(tag)
        for name, value in attrs:
            self.attributes.append(name)
            if name == "id":
                self.ids.append(value)
            if name in ("href", "src"):
                self.links.append(value)


@pytest.fixture(scope="module")
def site():
    pages = {
        route: Page((DIST / route[1:] / "index.html").read_text()) for route in ROUTES
    }
    return pages | {"404": Page((DIST / "404.html").read_text())}


@pytest.fixture(scope="module")
def renderer(tmp_path_factory):
    return build_site.renderer_of(
        Path(os.environ["MMDR"]),
        Path(os.environ["MERMAID_THEME"]),
        Path(os.environ["ROLES"]),
        list(map(Path, os.environ["LABEL_FONTS"].split())),
        tmp_path_factory.mktemp("fonts"),
    )


def document(text, source="README.md"):
    return Document(source, text, SOURCES)


# Markdown


@pytest.mark.parametrize(
    "heading, slug",
    [
        ("Volumes", "volumes"),
        ("Webhook provider authentication & TLS", "webhook-provider-authentication--tls"),
        ("Controller, refresh, refresh-tag and seed-build", "controller-refresh-refresh-tag-and-seed-build"),
        ("Standby pools (runners.min)", "standby-pools-runnersmin"),
        ("snake_case Ünicode 2", "snake_case-ünicode-2"),
    ],
)  # fmt: skip
def test_slug_is_that_of_github(heading, slug):
    assert slug_of(heading, {}) == slug


def test_repeated_headings_get_a_number():
    page = document("# A\n\n## B\n\n## B\n\n## B 1\n\n## `B`\n")
    assert [h.slug for h in page.headings] == ["a", "b", "b-1", "b-1-1", "b-2"]


@pytest.mark.parametrize(
    "source, href, target",
    [
        ("README.md", "docs/cli.md#volumes", "/cli/#volumes"),
        ("README.md", "ARCHITECTURE.md", "/architecture/"),
        ("docs/cli.md", "../README.md", "/"),
        ("docs/cli.md", "../README.md#install-the-chart", "/#install-the-chart"),
        ("docs/cli.md", "providers.md#http-api", "/providers/#http-api"),
        ("docs/cli.md", "./cli.md", "/cli/"),
        ("docs/cli.md", "/SECURITY.md", "/security/"),
        ("docs/cli.md", "#volumes", "#volumes"),
        ("docs/cli.md", "../pkg/agent/agent.go", BLOB + "pkg/agent/agent.go"),
        ("docs/cli.md", "../pkg/a.go#L3", BLOB + "pkg/a.go#L3"),
        ("README.md", "docs/rendered/", BLOB + "docs/rendered"),
        ("README.md", "LICENSE", BLOB + "LICENSE"),
        ("ARCHITECTURE.md", ".github/workflows/release.yml", BLOB + ".github/workflows/release.yml"),
        ("README.md", "https://ate.dev", "https://ate.dev"),
    ],
)  # fmt: skip
def test_rewrite(source, href, target):
    assert rewrite(href, source, SOURCES) == target


@pytest.mark.parametrize(
    "href", ["../outside.md", "javascript:alert(1)", "//example.com/x", "data:,x"]
)
def test_rewrite_refuses(href):
    with pytest.raises(SiteError):
        rewrite(href, "README.md", SOURCES)


def test_the_api_reference_follows_its_document(tmp_path):
    (tmp_path / "docs").mkdir()
    without = build_site.pages_in(tmp_path)
    (tmp_path / "docs/api.md").write_text("# API\n")
    complete = build_site.pages_in(tmp_path)
    assert complete == build_site.PAGES
    assert [row for row in complete if row not in without] == [
        row for row in complete if row[:3] == ("/api/", "docs/api.md", "API reference")
    ]
    # The link of an older commit goes to GitHub.
    for pages, target in ((without, BLOB + "docs/api.md#a"), (complete, "/api/#a")):
        routes = {source: route for route, source, _, _ in pages}
        assert rewrite("docs/api.md#a", "README.md", routes) == target


def test_broken_links_stop_the_build():
    page = document("# A\n\n[x](#a) [y](#no) [z](docs/cli.md)\n")
    with pytest.raises(SiteError) as error:
        build_site.check_links([page])
    assert str(error.value).splitlines()[1:] == ["README.md: #no", "README.md: /cli/"]


@pytest.mark.parametrize(
    "text, message",
    [
        ("# A\n\n![x](x.png)\n", "no images"),
        ("## B\n\n# A\n", "one title"),
        ("# A\n\n# B\n", "one title"),
    ],
)
def test_refused_documents(text, message):
    with pytest.raises(SiteError, match=message):
        document(text)


def test_body():
    body = document(
        "# A & B\n\nText <script>alert(1)</script>.\n\n## `c`\n\n"
        "| | n |\n| --- | ---: |\n| x | 1 |\n\n```bash\na <b> & c\n```\n"
    ).body(None)
    assert '<h1 id="a--b">A &amp; B</h1>' in body
    assert "&lt;script&gt;alert(1)&lt;/script&gt;" in body
    assert (
        '<h2 id="c"><code>c</code> <a class="anchor" href="#c" aria-label="Link to c">#</a></h2>'
        in body
    )
    # An empty corner is no header, and a class aligns a cell.
    assert (
        '<td role="cell"></td>\n'
        '<th role="columnheader" scope="col" class="right">n</th>' in body
    )
    assert (
        '<td role="cell">x</td>\n<td role="cell" data-label="n" class="right">1</td>'
        in body
    )
    assert "style=" not in body
    assert "<code>a &lt;b&gt; &amp; c\n</code>" in body


def test_a_cell_has_the_name_of_its_own_column():
    body = document(
        '# A\n\n| `a` & "b" | c |\n| --- | --- |\n| 1 | 2 |\n| 3 | |\n\n'
        "| d |\n| --- |\n| 4 |\n"
    ).body(None)
    assert re.findall(r'<td role="cell" data-label="([^"]*)">(.*?)</td>', body) == [
        ("a &amp; &quot;b&quot;", "1"),
        ("c", "2"),
        ("a &amp; &quot;b&quot;", "3"),
        ("c", ""),
        ("d", "4"),
    ]
    for role, count in (("table", 2), ("rowgroup", 4), ("row", 5)):
        assert body.count(f' role="{role}"') == count


# Diagrams


@pytest.mark.parametrize(
    "source, count",
    [("ARCHITECTURE.md", 4), ("SECURITY.md", 1), ("docs/providers.md", 1)],
)
def test_the_pinned_diagrams(renderer, source, count):
    blocks = mermaid_blocks(source)
    assert len(blocks) == count
    for block in blocks:
        svg = ElementTree.fromstring(renderer.draw(block, "d9"))
        assert svg.tag == f"{SVG}svg" and svg.get("viewBox")
        words = "".join("".join(svg.itertext()).split())
        labels = re.findall(r'"([^"]+)"', block) or ["Ready"]
        for label in labels:
            assert "".join(label.replace("<br/>", "").split()) in words
        for element in svg.iter():
            assert not {"style", "font-family"} & set(element.keys())
            for name in ("fill", "stroke"):
                value = element.get(name, "none")
                assert value == "none" or value.startswith("var(--")
            assert element.get("id", "d9-").startswith("d9-")
            # The smallest text of docs/visuals.md.
            assert float(element.get("font-size", "14")) >= 13.99


def test_an_invalid_diagram_stops_the_build(renderer):
    page = document("# A\n\n```mermaid\nflowchart LR\nA --\n```\n")
    with pytest.raises(diagrams.DiagramError, match="mmdr failed"):
        page.body(renderer)


def test_a_colour_without_a_role_stops_the_build(renderer):
    with pytest.raises(diagrams.DiagramError, match="no colour role"):
        renderer.draw("flowchart LR\nA --> B\nstyle A fill:#123456", "d1")


def layout(**changes):
    nodes = [
        {"id": i, "x": x, "y": 0, "width": 50, "height": 40, "hidden": False}
        for i, x in (("a", 0), ("b", 200))
    ]
    edge = {
        "from": "a",
        "to": "b",
        "points": [[50, 20], [200, 20]],
        "label_lines": ["x"],
        "label_anchor": [125, 20],
        "label_width": 60,
        "label_height": 20,
    }
    return {"nodes": nodes, "edges": [edge | changes], "width": 250, "height": 40}


def test_faults_of_a_layout():
    good = (0, False, 0, 0, 10000)
    assert diagrams._faults(layout()) == good
    assert diagrams._faults(layout(label_anchor=[60, 20]))[0] == 1
    assert diagrams._faults(layout(label_anchor=[125, 0]))[0] == 1
    along = layout(points=[[50, 20], [225, 60], [225, 40], [215, 40]])
    assert diagrams._faults(along)[3] == 1


def test_an_edge_along_a_node_goes_into_it():
    points = [(0.0, 0.0), (100.0, 0.0), (100.0, 50.0), (60.0, 50.0)]
    side = diagrams._side((20, 50, 120, 90), points[-2], points[-1])
    assert side == (0, -1)
    assert diagrams._lifted(points, side)[-3:] == [(100, 36), (60, 36), (60, 50)]


# The built site


def test_files():
    files = {str(p.relative_to(DIST)) for p in DIST.rglob("*") if p.is_file()}
    pages = {f"{route[1:]}index.html" for route in ROUTES}
    other = {"404.html", "_headers", "robots.txt", "sitemap.xml"}
    assert pages | other <= files
    rest = sorted(files - pages - other)
    assert [re.sub(r"[0-9a-f]{12}", "HASH", name) for name in rest] == [
        "assets/jetbrains-mono-5.3.1-latin-wght-normal.woff2",
        "assets/source-sans-3-5.3.2-latin-wght-normal.woff2",
        "assets/source-serif-4-5.3.2-latin-opsz-normal.woff2",
        "assets/style.HASH.css",
        "licences/JetBrainsMono-LICENSE.txt",
        "licences/SourceSans3-LICENSE.txt",
        "licences/SourceSerif4-LICENSE.txt",
    ]


def test_every_internal_link_resolves(site):
    checked, broken = 0, []
    for route, page in site.items():
        assert len(page.ids) == len(set(page.ids)), f"{route}: an id is there twice"
        for link in page.links:
            parts = urlsplit(link)
            if parts.scheme in ("https", "data"):
                continue
            checked += 1
            target = site.get(parts.path or route)
            if target is None:
                if not (DIST / parts.path[1:]).is_file() or parts.path[0] != "/":
                    broken.append(f"{route}: {link}")
            elif parts.fragment and unquote(parts.fragment) not in target.ids:
                broken.append(f"{route}: {link}")
    assert not broken
    assert checked > 200


def test_links_to_github_stay_in_the_repository(site):
    links = {link for page in site.values() for link in page.links}
    for name in ("examples/rust-cargo", "charts/ate-ci-runner", "pkg/controller",
                 "seed/apko.yaml", "LICENSE", "docs/rendered"):  # fmt: skip
        assert BLOB + name in links
    for link in links:
        if link.startswith(BLOB):
            assert ".." not in link and not link.endswith("/")
    for route, source in ROUTES.items():
        assert (
            f'<a href="{BLOB}{source}">View {source} on GitHub</a>' in site[route].html
        )
        # The title comes first, and the source is in the footer.
        main = site[route].html.split('<main id="content" tabindex="-1">\n', 1)[1]
        body, footer = main.split("<footer>")
        assert body.startswith("<h1 ")
        assert " on GitHub</a>" not in body and " on GitHub</a>" in footer


def test_each_page_has_its_document(site):
    for route, source in ROUTES.items():
        page = site[route]
        assert page.html.count("<svg ") == len(mermaid_blocks(source))
        # Once in the header and once beside the text. A window shows one of them.
        assert page.html.count('aria-current="page"') == 2
        assert re.search(r'<meta name="description" content="[^"]{40,160}">', page.html)
        assert page.html.count(f'<a href="{route}" aria-current="page">') == 2
        assert f'href="https://ate-ci-runner.jomcgi.dev{route}"' in page.html
        # Fenced lines that start with a hash are no headings.
        prose = re.sub(r"^\s*```.*?^\s*```", "", text_of(source), flags=re.S | re.M)
        headings = len(re.findall(r"^#{1,6} ", prose, re.M))
        body = page.html.split("<main", 1)[1].split("</main>")[0]
        assert len(re.findall(r"<h[1-6] id=", body)) == headings
    assert "/cli/#volumes" in site["/"].links


def test_the_header_reaches_each_page_and_heading(site):
    names = {route: name for route, _, name, _ in build_site.PAGES}
    assert names["/multi-repo/"] == "Sizing and multiple repos"
    for route in ROUTES:
        html = site[route].html
        header, rest = html.split("<header>", 1)[1].split("</header>", 1)
        assert f'<span class="here">{names[route]}</span>' in header
        # One name for both, so the browser closes one when the other opens.
        menus = dict(
            re.findall(
                r'<details class="menu \w+" name="menu"><summary>(.*?)</summary>(.*?)</details>',
                header,
            )
        )
        assert list(menus) == ["Docs", "On this page"]
        assert Page(menus["Docs"]).links == list(ROUTES)
        assert ">Sizing and multiple repos</a>" in menus["Docs"]
        # The header, the left list and the right list cannot differ.
        sections = Page(menus["On this page"]).links
        assert sections == Page(rest.split("<aside>")[1].split("</aside>")[0]).links
        assert sections == [
            f"#{slug}" for slug in re.findall(r'<h[23] id="([^"]+)"', rest)
        ]


def test_each_table_cell_names_its_column(site):
    cells = 0
    for route in ROUTES:
        for table in re.findall(r"<table.*?</table>", site[route].html, re.S):
            head, body = table.split("</thead>")
            assert head.count("<th ") == head.count(' scope="col"')
            columns = [
                re.sub(r"<[^>]+>", "", cell)
                for cell in re.findall(r"<t[hd] [^>]*>(.*?)</t[hd]>", head)
            ]
            for row in re.findall(r"<tr.*?</tr>", body, re.S):
                labels = [
                    (re.findall(r'data-label="([^"]*)"', cell) or [""])[0]
                    for cell in re.findall(r"<td[^>]*>", row)
                ]
                assert labels == columns
                cells += len(labels)
    assert cells > 100
    performance = site["/performance/"].html
    for name in ("Cohort", "Sample", "p50", "p95", "Distribution"):
        assert f'data-label="{name}"' in performance
    assert "/api/" in site
    for name in ("Request", "Success", "Purpose"):
        assert f'data-label="{name}"' in site["/api/"].html


def test_each_diagram_has_a_caption_a_hint_and_its_source(site):
    [style] = DIST.glob("assets/style.*.css")
    css = style.read_text()
    for route, source in ROUTES.items():
        html = site[route].html
        count = len(mermaid_blocks(source))
        assert html.count("<summary>Mermaid source</summary>") == count
        assert "Diagram as text" not in html
        figures = re.findall(
            r'<figure><figcaption>Diagram: [^<]+<span class="pan pan-(\d+)">[^<]+</span>'
            r'</figcaption>\n<div class="scroll" role="group" tabindex="0" [^>]*>'
            r'<svg [^>]*?\bwidth="([\d.]+)"',
            html,
        )
        assert len(figures) == count
        for hint, width in figures:
            assert abs(int(hint) - build_site.FRAME - float(width)) <= 0.5
            assert (
                f"(min-width: {hint}px) {{ .pan-{hint} {{ display: none; }} }}" in css
            )


def test_no_page_needs_more_than_the_policy_allows(site):
    for page in site.values():
        assert not {"script", "style", "iframe", "form", "img", "object"} & set(
            page.tags
        )
        assert "style" not in page.attributes
        assert not [name for name in page.attributes if name.startswith("on")]


def test_stylesheet(site):
    [style] = DIST.glob("assets/style.*.css")
    css = style.read_bytes()
    assert hashlib.sha256(css).hexdigest()[:12] == style.name.split(".")[1]
    for page in site.values():
        assert (
            page.html.count(f'<link rel="stylesheet" href="/assets/{style.name}">') == 1
        )
    text = css.decode()
    assert "color-scheme: light dark;" in text
    assert "http" not in text
    # A link into a page stops below the header, which no Tab in a menu scrolls.
    assert "scroll-padding-top: calc(var(--covered) + 16px);" in text
    assert re.search(r"body > header \{[^}]*position: fixed;", text)
    # style.css takes each colour from the token file.
    assert not re.search(
        r"#[0-9a-fA-F]{3,8}\b", text.split("Survey (docs/visuals.md)")[1]
    )


def test_headers():
    rules = {}
    for line in (DIST / "_headers").read_text().splitlines():
        if line.startswith("/"):
            rules[line] = current = {}
        elif line.startswith("  "):
            name, value = line.strip().split(": ", 1)
            current[name] = value
    assert list(rules) == ["/*", "/assets/*"]
    assert rules["/*"]["Content-Security-Policy"] == (
        "default-src 'none'; style-src 'self'; font-src 'self'; img-src 'self' data:; "
        "base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
    )
    assert rules["/*"]["X-Content-Type-Options"] == "nosniff"
    assert rules["/*"]["Referrer-Policy"] == "no-referrer"
    assert rules["/assets/*"] == {
        "Cache-Control": "public, max-age=31536000, immutable"
    }


def test_not_found_page(site):
    page = site["404"]
    assert "<h1>Page not found</h1>" in page.html
    assert '<meta name="robots" content="noindex">' in page.html
    assert "canonical" not in page.html and "aria-current" not in page.html
    assert set(ROUTES) <= set(page.links)


def test_robots_and_sitemap():
    assert "Sitemap: https://ate-ci-runner.jomcgi.dev/sitemap.xml" in (
        (DIST / "robots.txt").read_text()
    )
    urls = ElementTree.fromstring((DIST / "sitemap.xml").read_text())
    assert [url[0].text for url in urls] == [
        "https://ate-ci-runner.jomcgi.dev" + route for route in ROUTES
    ]
