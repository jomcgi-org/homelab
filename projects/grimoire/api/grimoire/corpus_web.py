"""The corpus views: the client-side bundle of projects/grimoire/web/corpus.

GRIMOIRE_WEB_DIR names the built bundle. Every view path gets the same HTML
shell, and the bundle's router picks the view. The shell holds no corpus
content: each view reads /api/grimoire after the Turnstile gate.
"""

import os
import re
from html import escape
from pathlib import Path

from fastapi import APIRouter, HTTPException
from fastapi.responses import FileResponse, HTMLResponse

router = APIRouter()

# The view paths of the "Page ownership" table in ARCHITECTURE.md.
VIEWS = re.compile(
    r"(|library|world|entities|explore|book/[^/]+|book/[^/]+/c/[^/]+"
    r"|entity/[^/]+|adventure/[^/]+)/?"
)
# index.html leaves this attribute empty for the public Turnstile site key.
SITE_KEY_SLOT = 'name="turnstile-site-key" content=""'


NOSNIFF = {"X-Content-Type-Options": "nosniff"}
# Vite names every file under assets/ by a hash of its content.
IMMUTABLE = {"Cache-Control": "public, max-age=31536000, immutable"}


def bundle_file(root: Path, path: str) -> Path | None:
    """The regular file of the bundle that `path` names, or None.

    `root` is resolved. The candidate is resolved too, so neither `..` nor a
    symlink reaches a file outside the bundle.
    """
    candidate = (root / path).resolve()
    if (
        candidate.is_relative_to(root)
        and candidate != root / "index.html"
        and candidate.is_file()
    ):
        return candidate
    return None


@router.get("/{path:path}", include_in_schema=False)
def web(path: str):
    root = os.environ.get("GRIMOIRE_WEB_DIR")
    # The fallback never answers under /api: an unknown API path is a JSON 404.
    if not root or path == "api" or path.startswith("api/"):
        raise HTTPException(status_code=404)
    # `//etc/hosts` captures an absolute path, and joining one to the root
    # drops the root. No bundle path has a backslash or a NUL either.
    if path.startswith("/") or "\\" in path or "\x00" in path:
        raise HTTPException(status_code=404)
    root = Path(root).resolve()
    file = bundle_file(root, path)
    if file and path.startswith("assets/"):
        return FileResponse(file, headers=NOSNIFF | IMMUTABLE)
    if file:
        return FileResponse(file, headers=NOSNIFF)
    if path.startswith("assets/"):
        raise HTTPException(status_code=404)
    site_key = escape(os.environ.get("TURNSTILE_SITE_KEY", ""), quote=True)
    shell = (root / "index.html").read_text()
    return HTMLResponse(
        shell.replace(SITE_KEY_SLOT, f'name="turnstile-site-key" content="{site_key}"'),
        status_code=200 if VIEWS.fullmatch(path) else 404,
        headers=NOSNIFF,
    )
