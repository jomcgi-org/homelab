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


@router.get("/{path:path}", include_in_schema=False)
def web(path: str):
    root = os.environ.get("GRIMOIRE_WEB_DIR")
    # The fallback never answers under /api: an unknown API path is a JSON 404.
    if not root or path == "api" or path.startswith("api/"):
        raise HTTPException(status_code=404)
    if ".." in path.split("/"):
        raise HTTPException(status_code=404)
    file = Path(root) / path
    if path and path != "index.html" and file.is_file():
        return FileResponse(file)
    if path.startswith("assets/"):
        raise HTTPException(status_code=404)
    site_key = escape(os.environ.get("TURNSTILE_SITE_KEY", ""), quote=True)
    shell = (Path(root) / "index.html").read_text()
    return HTMLResponse(
        shell.replace(
            SITE_KEY_SLOT, f'name="turnstile-site-key" content="{site_key}"'
        ),
        status_code=200 if VIEWS.fullmatch(path) else 404,
    )
