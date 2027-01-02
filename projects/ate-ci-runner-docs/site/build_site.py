"""Builds the static documentation site of ate-ci-runner from its Markdown files.

The build stops on a link to a page or a heading that does not exist, on an
image, and on a diagram that it cannot draw. No page has a script or an inline
style, so the policy in _headers allows neither.
"""

from __future__ import annotations

import argparse
import hashlib
import html
import json
import posixpath
import re
import shutil
import tempfile
from dataclasses import dataclass
from functools import cached_property
from pathlib import Path
from urllib.parse import unquote, urlsplit

from markdown_it import MarkdownIt
from markdown_it.token import Token

from diagrams import Renderer, roles_of

ORIGIN = "https://ate-ci-runner.jomcgi.dev"
REPOSITORY = "https://github.com/jomcgi-org/ate-ci-runner"
SOURCE = f"{REPOSITORY}/blob/main"

# Route, Markdown file, name in the navigation, description for a search engine.
PAGES = (
    (
        "/",
        "README.md",
        "Overview",
        "Fork a hot build environment for every CI job and remote exec session.",
    ),
    (
        "/architecture/",
        "ARCHITECTURE.md",
        "Architecture",
        "The controller, the sandbox agent, remote sessions and the snapshot pipeline.",
    ),
    (
        "/security/",
        "SECURITY.md",
        "Security",
        "Trust boundaries, snapshot isolation, credentials and artifact verification.",
    ),
    (
        "/cli/",
        "docs/cli.md",
        "CLI and operations",
        "Subcommands, warm hooks, volumes, egress presets and on-demand refresh.",
    ),
    (
        "/providers/",
        "docs/providers.md",
        "Providers",
        "Webhook jobs, remote exec sessions, user isolation and the HTTP API.",
    ),
    (
        "/api/",
        "docs/api.md",
        "API reference",
        "Requests, responses and failures of the webhook and remote session endpoints.",
    ),
    (
        "/performance/",
        "docs/performance.md",
        "Performance",
        "Measured restore latency, standby pools, tag rotation and Prometheus queries.",
    ),
    (
        "/multi-repo/",
        "docs/multi-repo.md",
        "Sizing and multiple repos",
        "Sizing, and topologies for more than one repository or GitHub organization.",
    ),
)
# A page that the build leaves out while the pinned commit has no such file.
OPTIONAL = {"docs/api.md"}

# The roles of a table, which a browser drops when a phone stacks its cells.
TABLE_ROLES = {
    "thead_open": "rowgroup",
    "tbody_open": "rowgroup",
    "tr_open": "row",
    "th_open": "columnheader",
    "td_open": "cell",
}
# The padding and the two borders of `figure > .scroll` in style.css.
FRAME = 36

HEADERS = """\
# Response headers for every file that Cloudflare serves. A page has no script
# and loads only the files of this site.
/*
  Content-Security-Policy: default-src 'none'; style-src 'self'; font-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'
  X-Content-Type-Options: nosniff
  Referrer-Policy: no-referrer
  Permissions-Policy: camera=(), microphone=(), geolocation=()

# The name of each file here has a hash of its content or a font version.
/assets/*
  Cache-Control: public, max-age=31536000, immutable
"""

ICON = (
    "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 16 16'%3E"
    "%3Crect width='16' height='16' rx='2' fill='%2314181f'/%3E"
    "%3Cpath d='M4 4l4 4-4 4M9 12h4' fill='none' stroke='%23fff' stroke-width='2'/%3E%3C/svg%3E"
)


class SiteError(Exception):
    """A document that the site cannot show as its author meant it."""


@dataclass(frozen=True)
class Heading:
    level: int
    slug: str
    text: str


def plain_text(token: Token) -> str:
    """Returns the words of an inline token, without its marks."""
    return "".join(
        " " if child.type in ("softbreak", "hardbreak") else child.content
        for child in token.children or []
        if child.type in ("text", "code_inline", "softbreak", "hardbreak")
    )


def slug_of(text: str, seen: dict[str, int]) -> str:
    """Returns the id that GitHub gives a heading. `seen` counts each slug."""
    base = re.sub(r"[^\w\- ]", "", text.strip().lower()).replace(" ", "-")
    slug = base
    while slug in seen:
        seen[base] += 1
        slug = f"{base}-{seen[base]}"
    seen[slug] = 0
    return slug


def pages_in(docs: Path) -> tuple[tuple[str, str, str, str], ...]:
    """Returns the rows of PAGES that the documents can fill."""
    return tuple(
        row for row in PAGES if row[1] not in OPTIONAL or (docs / row[1]).exists()
    )


def rewrite(href: str, source: str, routes: dict[str, str]) -> str:
    """Points a link of a Markdown file at the site, or at the file on GitHub."""
    parts = urlsplit(href)
    if parts.scheme in ("http", "https", "mailto"):
        return href
    if parts.scheme or parts.netloc:
        raise SiteError(f"{source}: link with an unknown scheme: {href}")
    fragment = f"#{parts.fragment}" if parts.fragment else ""
    if not parts.path:
        return fragment or routes[source]
    # On GitHub, a path that starts with a slash starts at the repository.
    folder = "" if parts.path.startswith("/") else posixpath.dirname(source)
    path = posixpath.normpath(posixpath.join(folder, parts.path.lstrip("/")))
    if path.startswith(".."):
        raise SiteError(f"{source}: link out of the repository: {href}")
    if path in routes:
        return routes[path] + fragment
    return f"{SOURCE}/{path}{fragment}" if path != "." else REPOSITORY


class Document:
    """One Markdown file as a page. `routes` maps each file of the site."""

    def __init__(self, source: str, text: str, routes: dict[str, str]):
        self.route, self.source, self.routes = routes[source], source, routes
        # Raw HTML stays text, so no document can add a tag to a page.
        self.markdown = MarkdownIt("commonmark", {"html": False}).enable(
            ["table", "strikethrough"]
        )
        self.tokens = self.markdown.parse(text)
        self.headings = self._name_headings()
        self._label_cells()
        self._rewrite()

    def _name_headings(self) -> list[Heading]:
        headings, seen = [], {}
        for token, inline in zip(self.tokens, self.tokens[1:]):
            if token.type == "heading_open":
                text = plain_text(inline)
                heading = Heading(int(token.tag[1:]), slug_of(text, seen), text)
                token.attrSet("id", heading.slug)
                headings.append(heading)
        if [h.level for h in headings].count(1) != 1 or headings[0].level != 1:
            raise SiteError(f"{self.source}: needs one title, before each heading")
        return headings

    def _label_cells(self) -> None:
        """Gives each cell its role, and the name of its column for a phone."""
        names: list[str] = []
        column = 0
        for at, token in enumerate(self.tokens):
            if role := TABLE_ROLES.get(token.type):
                token.attrSet("role", role)
            if token.type == "thead_open":
                names = []
            elif token.type == "tr_open":
                column = 0
            elif token.type == "th_open":
                names.append(plain_text(self.tokens[at + 1]))
                if names[-1]:
                    token.attrSet("scope", "col")
                else:
                    # An empty corner of a table is no header.
                    token.tag = self.tokens[at + 2].tag = "td"
                    token.attrSet("role", "cell")
            elif token.type == "td_open":
                if names[column]:
                    token.attrSet("data-label", names[column])
                column += 1

    def _rewrite(self) -> None:
        for token in self.tokens:
            # The policy allows no inline style, so a class aligns a cell.
            if token.type in ("th_open", "td_open") and "style" in token.attrs:
                align = str(token.attrs.pop("style")).removeprefix("text-align:")
                token.attrSet("class", align)
            for child in token.children or []:
                if child.type == "image":
                    raise SiteError(f"{self.source}: the site has no images yet")
                if child.type == "link_open":
                    child.attrSet(
                        "href",
                        rewrite(str(child.attrs["href"]), self.source, self.routes),
                    )

    @cached_property
    def title(self) -> str:
        return self.headings[0].text

    def links(self) -> list[str]:
        return [
            str(child.attrs["href"])
            for token in self.tokens
            for child in token.children or []
            if child.type == "link_open"
        ]

    def body(self, renderer: Renderer) -> str:
        """Returns the HTML of the document."""
        out, section, drawn = [], self.title, 0
        tokens, options = self.tokens, self.markdown.options
        rules = self.markdown.renderer
        for at, token in enumerate(tokens):
            if token.type == "inline" and tokens[at - 1].type == "heading_open":
                section = plain_text(token)
            if token.type == "fence":
                if token.info.split()[:1] == ["mermaid"]:
                    drawn += 1
                    svg = renderer.draw(token.content, f"d{drawn}")
                    out.append(_figure(svg, token.content, section))
                else:
                    out.append(_code(token))
            elif token.type == "table_open":
                label = html.escape(f"Table: {section}")
                out.append(
                    f'<div class="scroll" role="group" tabindex="0" aria-label="{label}">\n<table role="table">\n'
                )
            elif token.type == "table_close":
                out.append("</table>\n</div>\n")
            elif token.type == "heading_close" and token.tag != "h1":
                slug = tokens[at - 2].attrs["id"]
                label = html.escape(f"Link to {plain_text(tokens[at - 1])}")
                out.append(
                    f' <a class="anchor" href="#{slug}" aria-label="{label}">#</a></{token.tag}>\n'
                )
            elif token.type == "inline":
                out.append(rules.renderInline(token.children, options, {}))
            elif rule := rules.rules.get(token.type):
                out.append(rule(tokens, at, options, {}))
            else:
                out.append(rules.renderToken(tokens, at, options, {}))
        return "".join(out)

    def contents(self) -> str:
        items = "".join(
            f'<li class="level-{h.level}"><a href="#{h.slug}">{html.escape(h.text)}</a></li>'
            for h in self.headings
            if h.level in (2, 3)
        )
        return f"<ul>{items}</ul>" if items else ""


def _code(token: Token) -> str:
    language = html.escape((token.info.split() or ["text"])[0])
    return (
        f'<pre tabindex="0" role="group" aria-label="Code: {language}"><code>'
        f"{html.escape(token.content, quote=False)}</code></pre>\n"
    )


def _figure(svg: str, source: str, section: str) -> str:
    label = html.escape(f"Diagram: {section}")
    svg = svg.replace("<svg ", f'<svg role="img" aria-label="{label}" ', 1)
    width = round(float(re.search(r'<svg [^>]*?\bwidth="([\d.]+)"', svg)[1]))
    return (
        f'<figure><figcaption>{label}<span class="pan pan-{width + FRAME}">'
        "Scroll the diagram sideways to see all of it.</span></figcaption>\n"
        f'<div class="scroll" role="group" tabindex="0" aria-label="{label}">{svg}</div>\n'
        "<details><summary>Mermaid source</summary>"
        f'<pre tabindex="0"><code>{html.escape(source, quote=False)}</code></pre></details></figure>\n'
    )


def pan_rules(bodies: list[str]) -> str:
    """Returns the rules that hide the hint of a diagram where its frame fits.

    Only the build knows the width of a drawing, and a page has no inline style.
    """
    widths = {int(w) for body in bodies for w in re.findall(r'"pan pan-(\d+)"', body)}
    return "".join(
        f"@container figure (min-width: {width}px) {{ .pan-{width} {{ display: none; }} }}\n"
        for width in sorted(widths)
    )


def check_links(documents: list[Document]) -> None:
    """Stops on a link into the site whose page or heading does not exist."""
    anchors = {d.route: {h.slug for h in d.headings} for d in documents}
    broken = []
    for document in documents:
        for href in document.links():
            if not href.startswith(("/", "#")):
                continue
            path, _, fragment = href.partition("#")
            known = anchors.get(path or document.route)
            if known is None or (fragment and unquote(fragment) not in known):
                broken.append(f"{document.source}: {href}")
    if broken:
        raise SiteError("broken links:\n" + "\n".join(broken))


def page(
    title: str,
    description: str,
    body: str,
    stylesheet: str,
    pages: tuple[tuple[str, str, str, str], ...],
    document: Document | None = None,
) -> str:
    """Returns a whole page. The 404 page has no document."""
    route = document.route if document else ""
    current = ' aria-current="page"'
    links = "".join(
        f'<li><a href="{to}"{current if to == route else ""}>{html.escape(name)}</a></li>'
        for to, _, name, _ in pages
    )
    here = next((name for to, _, name, _ in pages if to == route), "Page not found")
    contents = document.contents() if document else ""
    # One `name` lets the browser keep only one of the two panels open.
    menu = (
        '<details class="menu docs" name="menu"><summary>Docs</summary>'
        f'<nav aria-label="Documentation"><ul>{links}</ul></nav></details>'
    )
    aside = ""
    if contents:
        menu += (
            '<details class="menu toc" name="menu"><summary>On this page</summary>'
            f'<nav aria-label="On this page">{contents}</nav></details>'
        )
        aside = (
            '<aside><nav aria-label="On this page"><h2>On this page</h2>'
            f"{contents}</nav></aside>\n"
        )
    source = (
        f'<a href="{SOURCE}/{document.source}">View {document.source} on GitHub</a>'
        if document
        else ""
    )
    canonical = (
        f'<link rel="canonical" href="{ORIGIN}{route}">'
        if document
        else '<meta name="robots" content="noindex">'
    )
    return f"""\
<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{html.escape(title)}</title>
<meta name="description" content="{html.escape(description)}">
{canonical}
<link rel="icon" href="{ICON}">
<link rel="stylesheet" href="{stylesheet}">
</head>
<body>
<a class="skip" href="#content">Skip to content</a>
<header>
<p class="place"><a class="site" href="/">ate-ci-runner</a><span class="here">{html.escape(here)}</span></p>
{menu}
<a class="repository" href="{REPOSITORY}">GitHub</a>
</header>
<div class="layout">
<nav aria-label="Documentation"><ul>{links}</ul></nav>
<main id="content" tabindex="-1">
{body}<footer>{source}<a href="{REPOSITORY}">ate-ci-runner repository</a></footer>
</main>
{aside}</div>
</body>
</html>
"""


def build(
    out: Path,
    docs: Path,
    renderer: Renderer,
    roles: Path,
    style: Path,
    fonts: list[Path],
) -> None:
    pages = pages_in(docs)
    routes = {source: route for route, source, _, _ in pages}
    documents = [
        Document(source, (docs / source).read_text(), routes) for source in routes
    ]
    check_links(documents)
    bodies = [document.body(renderer) for document in documents]

    (out / "assets").mkdir(parents=True)
    (out / "licences").mkdir()
    css = roles.read_text() + style.read_text() + pan_rules(bodies)
    for font in fonts:
        licence = font.suffix == ".txt"
        shutil.copyfile(font, out / ("licences" if licence else "assets") / font.name)
        if not licence and f"/assets/{font.name}" not in css:
            raise SiteError(f"the stylesheet does not use {font.name}")
    for name in re.findall(r'url\("/assets/([^"]+)"\)', css):
        if not (out / "assets" / name).exists():
            raise SiteError(f"the stylesheet names a missing file: {name}")
    digest = hashlib.sha256(css.encode()).hexdigest()[:12]
    stylesheet = f"/assets/style.{digest}.css"
    (out / stylesheet[1:]).write_text(css)

    for document, body, (_, _, name, description) in zip(documents, bodies, pages):
        home = document.route == "/"
        target = out / document.route[1:] / "index.html"
        target.parent.mkdir(exist_ok=True)
        target.write_text(
            page(
                document.title if home else f"{name} | ate-ci-runner",
                description,
                body,
                stylesheet,
                pages,
                document,
            )
        )
    (out / "404.html").write_text(
        page(
            "Page not found | ate-ci-runner",
            "This address has no page.",
            '<h1>Page not found</h1>\n<p>This address has no page. Start at the <a href="/">overview</a>.</p>\n',
            stylesheet,
            pages,
        )
    )
    (out / "_headers").write_text(HEADERS)
    (out / "robots.txt").write_text(
        f"User-agent: *\nAllow: /\n\nSitemap: {ORIGIN}/sitemap.xml\n"
    )
    urls = "".join(
        f"  <url><loc>{ORIGIN}{route}</loc></url>\n" for route in routes.values()
    )
    (out / "sitemap.xml").write_text(
        '<?xml version="1.0" encoding="UTF-8"?>\n'
        '<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n'
        f"{urls}</urlset>\n"
    )


def renderer_of(
    mmdr: Path, theme: Path, roles: Path, label_fonts: list[Path], folder: Path
) -> Renderer:
    """Collects the fonts of the labels in one folder, the only one mmdr reads."""
    for font in label_fonts:
        shutil.copyfile(font, folder / font.name)
    return Renderer(
        mmdr.resolve(),
        json.loads(theme.read_text()),
        roles_of(roles.read_text()),
        folder,
    )


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("out", "mmdr", "theme", "roles", "style"):
        parser.add_argument(f"--{name}", type=Path, required=True)
    for name in ("docs", "fonts", "label-fonts"):
        parser.add_argument(f"--{name}", type=Path, nargs="+", required=True)
    args = parser.parse_args()
    [docs] = {path.parent for path in args.docs if path.name == "README.md"}
    with tempfile.TemporaryDirectory() as folder:
        renderer = renderer_of(
            args.mmdr, args.theme, args.roles, args.label_fonts, Path(folder)
        )
        build(args.out, docs, renderer, args.roles, args.style, args.fonts)


if __name__ == "__main__":
    main()
