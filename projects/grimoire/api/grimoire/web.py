"""Serve the friends Grimoire UI: static files built by ``web/friends``.

The UI is a client-only React app, so serving it is file delivery plus one
rule: any path under its base that is not a built asset answers with
``index.html``, and the client router takes it from there. The base path is
read from the built ``index.html`` itself, so the server can never disagree
with the bundle about where it lives.

Every response is private, so a shared cache must never hold a copy. No edge
gate is in front of this app yet: the bundle routes check no identity, and the
bundle holds no campaign data.

The live base is the root of grimoire.jomcgi.dev (the "Page ownership" table
of ARCHITECTURE.md). The bundle's default build uses that base, and a bundle
built for another base fails at startup. The shell never answers a path under
``/api``, ``/internal`` or ``/library``: the first two are the API's, and the
public library takes ``/library`` on the same host later.
"""

from __future__ import annotations

import json
import logging
import os
import re
from pathlib import Path

from fastapi import APIRouter, FastAPI, HTTPException
from fastapi.responses import FileResponse, Response

logger = logging.getLogger("grimoire.web")

# The root, spelled as a prefix: "" + "/assets/...".
BASE = ""

_ASSET_BASE = re.compile(r'(?:src|href)="(/(?:[A-Za-z0-9_-]+/)*)assets/')
# First path segments the shell never claims (see the module docstring).
_NOT_APP = frozenset({"api", "internal", "library"})
_ASSET_NAME = re.compile(r"^[A-Za-z0-9._-]+$")

_STYLE_HASH = re.compile(r"^sha256-[A-Za-z0-9+/]{43}=$")


def content_security_policy(style_hashes: list[str]) -> str:
    """No inline script. Inline style only for the sheets the bundle lists.

    The component library injects one fixed sheet at runtime. The bundle ships
    its hash in ``style-hashes.json`` (kept current by ``src/csp.test.tsx``),
    so the policy names exactly that text and nothing else. Images also load
    from the API (handouts) and as blob: upload previews.
    """
    for value in style_hashes:
        if not _STYLE_HASH.match(value):
            raise ValueError(f"invalid style hash {value!r}")
    style = " ".join(["'self'", *(f"'{value}'" for value in style_hashes)])
    return "; ".join(
        [
            "default-src 'none'",
            "script-src 'self'",
            f"style-src {style}",
            "img-src 'self' blob: data:",
            "font-src 'self'",
            "connect-src 'self'",
            "media-src 'self' blob:",
            "form-action 'self'",
            "base-uri 'none'",
            "frame-ancestors 'none'",
        ]
    )


_PRIVATE = {
    # A 404 too: the shell and asset headers below replace this value.
    "Cache-Control": "private, no-store",
    "Cloudflare-CDN-Cache-Control": "no-store",
    "X-Content-Type-Options": "nosniff",
}
_SHELL_HEADERS = {
    **_PRIVATE,
    # Revalidate on every load so a deploy takes effect on the next reload.
    "Cache-Control": "private, no-cache",
    "Referrer-Policy": "same-origin",
    "X-Frame-Options": "DENY",
}
_ASSET_HEADERS = {
    **_PRIVATE,
    # File names carry a content hash, so a browser may keep them for good.
    "Cache-Control": "private, max-age=31536000, immutable",
}


def dist_dir() -> Path:
    return Path(
        os.environ.get(
            "GRIMOIRE_FRIENDS_WEB_DIR",
            str(Path(__file__).resolve().parents[2] / "web" / "friends" / "dist"),
        )
    )


def web_base(index_html: str) -> str:
    """The path prefix the bundle was built for, without a trailing slash.

    A bundle built for the root gives "".
    """
    match = _ASSET_BASE.search(index_html)
    if match is None:
        raise ValueError("index.html references no asset under a base path")
    return match.group(1).rstrip("/")


def bundle_asset(assets: Path, name: str) -> Path | None:
    """The regular file under ``assets`` that ``name`` names, or None.

    ``assets`` is resolved. The candidate is resolved too, so neither ``..``
    nor a symlink reaches a file outside the bundle.
    """
    if not _ASSET_NAME.match(name) or name in (".", ".."):
        return None
    candidate = (assets / name).resolve()
    if candidate.is_relative_to(assets) and candidate.is_file():
        return candidate
    return None


def build_router(directory: Path) -> APIRouter:
    directory = directory.resolve()
    index = (directory / "index.html").read_bytes()
    base = web_base(index.decode())
    if base != BASE:
        raise ValueError(f"the bundle is built for {base!r}, not {BASE!r}")
    assets = directory / "assets"
    hashes = directory / "style-hashes.json"
    shell_headers = {
        **_SHELL_HEADERS,
        "Content-Security-Policy": content_security_policy(
            json.loads(hashes.read_text()) if hashes.is_file() else []
        ),
    }
    router = APIRouter(include_in_schema=False)

    def shell(path: str = "") -> Response:
        # Nothing under assets/ is an app route, however the path is spelled.
        if path == "assets" or path.startswith("assets/"):
            raise HTTPException(404, "asset not found", headers=_PRIVATE)
        # No app route starts with a reserved segment or a slash, holds a
        # backslash or NUL, or has a dot segment.
        if (
            path.split("/", 1)[0] in _NOT_APP
            or path.startswith("/")
            or "\\" in path
            or "\x00" in path
            or {".", ".."} & set(path.split("/"))
        ):
            raise HTTPException(404, "not found", headers=_PRIVATE)
        return Response(index, media_type="text/html", headers=shell_headers)

    @router.get(f"{base}/assets/{{name}}")
    def asset(name: str) -> FileResponse:
        # A missing asset is a 404, never the HTML shell: a script tag that
        # receives HTML fails in a way that hides the real cause.
        path = bundle_asset(assets, name)
        if path is None:
            raise HTTPException(404, "asset not found", headers=_PRIVATE)
        return FileResponse(path, headers=_ASSET_HEADERS)

    router.add_api_route(base or "/", shell, methods=["GET"])
    router.add_api_route(f"{base}/{{path:path}}", shell, methods=["GET"])
    logger.info("Serving the Grimoire web app at %s/ from %s", base, directory)
    return router


def mount_web(app: FastAPI) -> None:
    """Register the UI when its bundle is present (it is absent in most tests)."""
    directory = dist_dir()
    if (directory / "index.html").is_file():
        app.include_router(build_router(directory))
    elif os.environ.get("GRIMOIRE_BROWSER_ORIGIN"):
        # The gateway routes the UI here, so a missing bundle is an outage.
        logger.error("Grimoire web bundle not found at %s", directory)
