import os
import re
from pathlib import Path

import httpx
import pytest
from fastapi import HTTPException
from fastapi.responses import HTMLResponse
from fastapi.testclient import TestClient
from grimoire import corpus_web
from grimoire.admission import COOKIE, signed_expiry
from grimoire.app import app

VIEW_PATHS = [
    "/",
    "/library",
    "/world",
    "/entities",
    "/explore",
    "/book/fixture-book",
    "/book/fixture-book/c/fixture-chunk",
    "/entity/fixture-person",
    "/adventure/fixture-adventure",
]
SHELL = (
    '<!doctype html><meta name="turnstile-site-key" content="" />'
    '<script type="module" src="/assets/index-fixture.js"></script>'
)


def built_bundle() -> Path:
    """The real Vite build, which Bazel puts in this test's runfiles."""
    return (
        Path(os.environ["TEST_SRCDIR"])
        / os.environ["TEST_WORKSPACE"]
        / "projects/grimoire/web/corpus/dist"
    )


@pytest.fixture
def bundle(tmp_path, monkeypatch):
    (tmp_path / "assets").mkdir()
    (tmp_path / "index.html").write_text(SHELL)
    (tmp_path / "assets/index-fixture.js").write_text("export {};")
    (tmp_path / "favicon.svg").write_text("<svg/>")
    monkeypatch.setenv("GRIMOIRE_WEB_DIR", str(tmp_path))
    monkeypatch.setenv("TURNSTILE_SITE_KEY", 'site"<key>')
    return tmp_path


@pytest.fixture
def client():
    with TestClient(app, base_url="https://testserver") as client:
        yield client


@pytest.mark.parametrize("path", VIEW_PATHS)
def test_view_paths_get_the_shell_without_admission(bundle, client, path):
    response = client.get(path)
    assert response.status_code == 200
    assert response.headers["content-type"].startswith("text/html")
    assert response.headers["cache-control"] == "private, no-store"
    assert 'content="site&quot;&lt;key&gt;"' in response.text
    assert "/assets/index-fixture.js" in response.text


@pytest.mark.parametrize(
    "path", ["/api", "/api/", "/api/unknown", "/api/grimoire/unknown", "/api/x/y"]
)
def test_unknown_api_path_is_json_404(bundle, client, monkeypatch, path):
    monkeypatch.setenv("GRIMOIRE_ADMISSION_KEY", "test")
    client.cookies.set(COOKIE, signed_expiry(9999999999, "test"))
    response = client.get(path)
    assert response.status_code == 404
    assert response.headers["content-type"] == "application/json"
    assert response.json() == {"detail": "Not Found"}
    assert "<!doctype" not in response.text


def test_api_routes_still_require_admission(bundle, client, monkeypatch):
    monkeypatch.setenv("GRIMOIRE_ADMISSION_KEY", "test")
    assert client.get("/api/grimoire/books").status_code == 401


def test_files_and_unknown_paths(bundle, client):
    asset = client.get("/assets/index-fixture.js")
    assert asset.status_code == 200 and asset.text == "export {};"
    assert client.get("/favicon.svg").text == "<svg/>"
    # A missing asset is not the shell: a stale chunk must fail loudly.
    assert client.get("/assets/missing.js").status_code == 404
    assert client.get("/assets/missing.js").json() == {"detail": "Not Found"}
    # The shell renders the not-found page, with the status to match.
    unknown = client.get("/chat")
    assert unknown.status_code == 404 and "<!doctype" in unknown.text
    # index.html is only served through a view path, with the key filled in.
    assert 'content=""' not in client.get("/index.html").text


def raw_get(client, raw_path: str):
    """GET a path exactly as written: no client-side normalisation."""
    url = httpx.URL("https://testserver/").copy_with(raw_path=raw_path.encode())
    return client.get(url)


def test_no_path_leaves_the_bundle(bundle, client):
    """No request reads a file outside the bundle, with or without admission."""
    marker = "outside-bytes"
    outside = bundle.parent / "outside.txt"
    outside.write_text(marker)
    (bundle / "assets/link.js").symlink_to(outside)
    (bundle / "linked").symlink_to(bundle.parent, target_is_directory=True)
    absolute = str(outside)
    assert absolute.startswith("/")
    requests = [
        # A double slash captures an absolute path.
        "/" + absolute,
        "//" + absolute.lstrip("/"),
        "/%2F" + absolute.lstrip("/"),
        "/%2f" + absolute.lstrip("/").replace("/", "%2F"),
        # Symlinks inside the bundle that point outside.
        "/assets/link.js",
        "/linked/outside.txt",
        # Dot segments, plain and percent-encoded, with encoded slashes.
        "/assets/../../outside.txt",
        "/../outside.txt",
        "/%2e%2e/outside.txt",
        "/assets/%2e%2e/%2e%2e/outside.txt",
        "/assets/%2E%2E%2F%2E%2E%2Foutside.txt",
        "/assets%2F..%2F..%2Foutside.txt",
        "/..%2Foutside.txt",
        "/assets/..%5C..%5Coutside.txt",
        "/assets/link.js%00",
    ]
    for raw in requests:
        response = raw_get(client, raw)
        assert response.status_code == 404, raw
        assert marker.encode() not in response.content, raw
        assert response.headers["cache-control"] == "private, no-store", raw


@pytest.mark.parametrize(
    "path",
    [
        "/etc/hostname",
        "/proc/self/environ",
        "OUTSIDE",
        "assets/link.js",
        "linked/outside.txt",
        "../outside.txt",
        "assets/../../outside.txt",
        "assets\\..\\..\\outside.txt",
        "assets/link.js\x00",
        "\x00",
    ],
)
def test_no_captured_path_leaves_the_bundle(bundle, path):
    """The route function itself, for paths a client or proxy could capture."""
    marker = "outside-bytes"
    outside = bundle.parent / "outside.txt"
    outside.write_text(marker)
    (bundle / "assets/link.js").symlink_to(outside)
    (bundle / "linked").symlink_to(bundle.parent, target_is_directory=True)
    if path == "OUTSIDE":
        path = str(outside)
    try:
        response = corpus_web.web(path)
    except HTTPException as error:
        assert error.status_code == 404
        return
    # Otherwise only the not-found shell: never a file response.
    assert isinstance(response, HTMLResponse)
    assert response.status_code == 404
    assert marker.encode() not in response.body


def test_only_regular_files_of_the_bundle_are_served(bundle, client):
    (bundle / "assets/inner.js").symlink_to(bundle / "assets/index-fixture.js")
    # A symlink that stays inside the bundle is a bundle file.
    assert client.get("/assets/inner.js").text == "export {};"
    # A directory is not a file: the shell answers, or JSON under assets/.
    assert client.get("/assets/").status_code == 404
    assert client.get("/assets").status_code == 404
    assert "<!doctype" in client.get("/assets").text


def test_response_headers(bundle, client):
    shell = client.get("/library")
    asset = client.get("/assets/index-fixture.js")
    icon = client.get("/favicon.svg")
    for response in (shell, asset, icon, client.get("/chat")):
        assert response.headers["x-content-type-options"] == "nosniff"
    # Only a hashed asset may be cached; a missing one may not.
    assert asset.headers["cache-control"] == "public, max-age=31536000, immutable"
    assert icon.headers["cache-control"] == "private, no-store"
    assert shell.headers["cache-control"] == "private, no-store"
    missing = client.get("/assets/missing.js")
    assert missing.headers["cache-control"] == "private, no-store"


def test_no_bundle_configured(client, monkeypatch):
    monkeypatch.delenv("GRIMOIRE_WEB_DIR", raising=False)
    response = client.get("/library")
    assert response.status_code == 404
    assert response.json() == {"detail": "Not Found"}


@pytest.mark.parametrize("path", VIEW_PATHS)
def test_built_bundle_serves_each_view_path(client, monkeypatch, path):
    monkeypatch.setenv("GRIMOIRE_WEB_DIR", str(built_bundle()))
    monkeypatch.setenv("TURNSTILE_SITE_KEY", "fixture-site")
    response = client.get(path)
    assert response.status_code == 200
    assert 'name="turnstile-site-key" content="fixture-site"' in response.text
    scripts = re.findall(r'<script type="module"[^>]* src="([^"]+)"', response.text)
    assert scripts and all(src.startswith("/assets/") for src in scripts)
    for src in scripts:
        script = client.get(src)
        assert script.status_code == 200
        assert "javascript" in script.headers["content-type"]


def test_built_bundle_holds_no_hub_image_or_proxy_url():
    """The hub signed imgproxy URLs under /img/ and proxied reads under
    /app/grimoire/api. The bundle uses /api/grimoire for both."""
    files = [path for path in built_bundle().rglob("*") if path.is_file()]
    assert any(path.suffix == ".js" for path in files)
    text = "\n".join(
        path.read_text(errors="ignore")
        for path in files
        if path.suffix in {".js", ".css", ".html", ".svg", ".json"}
    )
    assert "/img/" not in text
    assert "imgproxy" not in text
    assert "/app/grimoire/api" not in text
    assert "/api/grimoire" in text
    assert "/api/grimoire/admission" in text
