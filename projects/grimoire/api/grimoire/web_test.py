"""The static Grimoire UI: private caching, CSP and a strict asset fallback."""

from __future__ import annotations

import pytest
from fastapi import FastAPI
from fastapi.testclient import TestClient

from grimoire import web

INDEX = (
    '<!doctype html><html><head><script type="module" crossorigin '
    'src="/assets/index-abc123.js"></script></head>'
    '<body><div id="root"></div></body></html>'
)
STYLE_HASH = "sha256-K63bSR1LetGtaTb/2K6EIsLtf78i2//qEkOoBZCNcBQ="


@pytest.fixture(name="client")
def client_fixture(tmp_path, monkeypatch):
    (tmp_path / "assets").mkdir()
    (tmp_path / "index.html").write_text(INDEX)
    (tmp_path / "assets" / "index-abc123.js").write_text("console.log(1)")
    (tmp_path / "style-hashes.json").write_text(f'["{STYLE_HASH}"]')
    monkeypatch.setenv("GRIMOIRE_FRIENDS_WEB_DIR", str(tmp_path))
    app = FastAPI()
    web.mount_web(app)
    return TestClient(app)


def test_base_path_comes_from_the_bundle():
    assert web.web_base(INDEX) == ""
    assert web.web_base(INDEX.replace("/assets/", "/grimoire/assets/")) == "/grimoire"
    assert (
        web.web_base(INDEX.replace("/assets/", "/grimoire/next/assets/"))
        == "/grimoire/next"
    )
    with pytest.raises(ValueError):
        web.web_base("<html></html>")


@pytest.mark.parametrize(
    "path",
    [
        "/",
        "/sheets",
        "/campaigns/1b2c/session",
    ],
)
def test_app_routes_answer_with_the_private_shell(client, path):
    response = client.get(path)
    assert response.status_code == 200
    assert response.text == INDEX
    assert response.headers["cache-control"] == "private, no-cache"
    assert response.headers["cloudflare-cdn-cache-control"] == "no-store"
    assert response.headers["x-frame-options"] == "DENY"
    policy = response.headers["content-security-policy"]
    assert "script-src 'self';" in policy
    assert f"style-src 'self' '{STYLE_HASH}';" in policy
    assert "unsafe" not in policy


def test_hashed_assets_are_cached_by_the_browser_only(client):
    response = client.get("/assets/index-abc123.js")
    assert response.status_code == 200
    assert response.headers["cache-control"] == ("private, max-age=31536000, immutable")
    assert response.headers["cloudflare-cdn-cache-control"] == "no-store"
    assert response.headers["x-content-type-options"] == "nosniff"


@pytest.mark.parametrize(
    "name", ["missing-123.js", "..%2Findex.html", "%2e%2e%2f%2e%2e%2fetc%2fpasswd"]
)
def test_a_missing_asset_is_a_404_not_the_shell(client, name):
    response = client.get(f"/assets/{name}")
    assert response.status_code == 404
    assert "root" not in response.text
    assert response.headers["cloudflare-cdn-cache-control"] == "no-store"


def test_nothing_is_served_under_the_reserved_prefixes(client):
    """/api and /internal are the API's; /library is the public library's."""
    assert client.get("/api/grimoire/lobby").status_code == 404
    assert client.get("/internal/grimoire-chat/session").status_code == 404
    assert client.get("/library").status_code == 404
    assert client.get("/library/world").status_code == 404
    # Only the segment is reserved.
    assert client.get("/libraryish").status_code == 200
    assert client.post("/").status_code == 405


def test_absent_bundle_registers_nothing(tmp_path, monkeypatch):
    monkeypatch.setenv("GRIMOIRE_FRIENDS_WEB_DIR", str(tmp_path / "missing"))
    app = FastAPI()
    web.mount_web(app)
    assert TestClient(app).get("/").status_code == 404


def test_policy_allows_only_well_formed_style_hashes():
    assert "style-src 'self';" in web.content_security_policy([])
    for bad in ["'unsafe-inline'", "sha256-short", "sha256-" + "A" * 43 + "=' *"]:
        with pytest.raises(ValueError):
            web.content_security_policy([bad])


# Every page the React router serves (web/friends/src/App.tsx), as a browser
# requests it on a reload or from a link.
PAGES = [
    "/",
    "/sheets",
    "/join/accept",
    "/platform",
    "/platform/profile",
    "/feedback",
    "/roadmap",
    "/campaigns/1b2c/session",
    "/campaigns/1b2c/notes",
    "/campaigns/1b2c/journal",
    "/campaigns/1b2c/grants",
    "/campaigns/1b2c/entities/9f",
]


@pytest.mark.parametrize("path", PAGES)
def test_a_page_never_shares_its_path_with_a_route_of_another_method(
    path, tmp_path, monkeypatch
):
    """A GET that only partly matches an earlier route breaks request tracing.

    The OpenTelemetry FastAPI instrumentation walks ``app.routes`` and reads
    ``.path`` from a partial match (right path, wrong method). An included
    router has no ``.path``, so a page whose path is also a POST-only endpoint
    answered 500 in production while every test without tracing passed.
    """
    from starlette.routing import Match

    from grimoire.app_campaign import register

    (tmp_path / "assets").mkdir()
    (tmp_path / "index.html").write_text(INDEX)
    monkeypatch.setenv("GRIMOIRE_FRIENDS_WEB_DIR", str(tmp_path))
    app = FastAPI()
    register(app)
    scope = {"type": "http", "method": "GET", "path": path, "root_path": ""}
    for route in app.routes:
        match, _ = route.matches(scope)
        assert match != Match.PARTIAL, f"{path} partly matches an earlier route"
        if match == Match.FULL:
            return
    pytest.fail(f"no route serves {path}")


def test_an_unknown_route_answers_the_shell_for_the_unknown_route_screen(client):
    """The client router renders its unknown-route screen for this path."""
    response = client.get("/no-such-page/at/all")
    assert response.status_code == 200
    assert response.text == INDEX


@pytest.mark.parametrize(
    "path",
    [
        "/",
        "/no-such-page",
        "/assets/index-abc123.js",
        "/assets/missing-123.js",
        "/assets/",
        "/api/grimoire/lobby",
        "http://testserver//etc/passwd",
    ],
)
def test_every_response_is_private(client, path):
    response = client.get(path)
    assert response.headers["cache-control"].startswith("private,")
    assert response.headers["cloudflare-cdn-cache-control"] == "no-store"
    assert response.headers["x-content-type-options"] == "nosniff"


@pytest.mark.parametrize(
    "path",
    [
        # A captured absolute path: joined to the root, it would drop the root.
        "http://testserver//etc/passwd",
        "/assets//etc/passwd",
        "/assets/%2Fetc%2Fpasswd",
        # Encoded dot segments and slashes.
        "/assets/..%2F..%2F..%2Fetc%2Fpasswd",
        "/assets/%2e%2e",
        "/%2e%2e/%2e%2e/etc/passwd",
        # Backslash and NUL.
        "/assets/..%5Cindex.html",
        "/sheets%5C..",
        "/sheets%00",
        # The shell never answers under the API's prefixes or the library's.
        "/api",
        "/api/grimoire/lobby",
        "/internal/grimoire-chat",
        "/library",
        "/library/world",
    ],
)
def test_a_hostile_path_is_a_404_not_a_file_or_the_shell(client, path):
    response = client.get(path)
    assert response.status_code == 404
    assert "root" not in response.text
    assert "console.log" not in response.text


def test_a_symlink_out_of_the_bundle_is_a_404(tmp_path, monkeypatch):
    bundle = tmp_path / "dist"
    (bundle / "assets").mkdir(parents=True)
    (bundle / "index.html").write_text(INDEX)
    outside = tmp_path / "outside.js"
    outside.write_text("leaked")
    (bundle / "assets" / "leak.js").symlink_to(outside)
    (bundle / "assets" / "inside-1.js").write_text("inside")
    (bundle / "assets" / "alias-1.js").symlink_to(bundle / "assets" / "inside-1.js")
    monkeypatch.setenv("GRIMOIRE_FRIENDS_WEB_DIR", str(bundle))
    app = FastAPI()
    web.mount_web(app)
    client = TestClient(app)
    response = client.get("/assets/leak.js")
    assert response.status_code == 404
    assert "leaked" not in response.text
    assert client.get("/assets/alias-1.js").text == "inside"


def test_a_bundle_for_another_base_fails_at_startup(tmp_path, monkeypatch):
    (tmp_path / "index.html").write_text(INDEX.replace("/assets/", "/moving/assets/"))
    monkeypatch.setenv("GRIMOIRE_FRIENDS_WEB_DIR", str(tmp_path))
    with pytest.raises(ValueError):
        web.mount_web(FastAPI())


def test_the_campaign_app_answers_api_paths_before_the_shell(tmp_path, monkeypatch):
    """The API registers first and the shell last, and never under /api."""
    from fastapi.routing import iter_route_contexts

    from grimoire.app_campaign import register

    (tmp_path / "assets").mkdir()
    (tmp_path / "index.html").write_text(INDEX)
    monkeypatch.setenv("GRIMOIRE_FRIENDS_WEB_DIR", str(tmp_path))
    app = FastAPI()
    register(app)
    client = TestClient(app)
    response = client.get("/api/grimoire/no-such-route")
    assert response.status_code == 404
    assert response.headers["content-type"] == "application/json"
    paths = [context.path or "" for context in iter_route_contexts(app.routes)]
    assert paths[-1] == "/{path:path}"
    assert paths.index("/") > max(
        index for index, path in enumerate(paths) if path.startswith("/api/")
    )
    assert client.get("/sheets").text == INDEX


def test_the_built_bundle_serves_at_the_live_base(monkeypatch):
    """The real Vite build, which Bazel puts in this test's runfiles."""
    import os
    from pathlib import Path

    bundle = (
        Path(os.environ["TEST_SRCDIR"])
        / os.environ["TEST_WORKSPACE"]
        / "projects/grimoire/web/friends/dist"
    )
    monkeypatch.setenv("GRIMOIRE_FRIENDS_WEB_DIR", str(bundle))
    app = FastAPI()
    web.mount_web(app)
    client = TestClient(app)
    shell = client.get("/campaigns/1b2c/session")
    assert shell.status_code == 200
    assert shell.headers["cache-control"] == "private, no-cache"
    script = web._ASSET_BASE.search(shell.text)
    assert script is not None and script.group(1) == "/"
    name = next((bundle / "assets").iterdir()).name
    asset = client.get(f"/assets/{name}")
    assert asset.status_code == 200
    assert asset.headers["cache-control"].startswith("private,")
