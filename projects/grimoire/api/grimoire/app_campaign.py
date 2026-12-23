"""The campaign and operator API. No workload serves this app yet.

It is separate from the corpus app (``grimoire.app``), which admits a reader
through Turnstile. Every route here needs a verified human identity, and the
app does not depend on a gateway for that. The alias review routes take a
bearer token of an operator. Each other route, the four library reads
included, uses ``grimoire.access.get_authenticated_identity``. Two routes are
open by design, because the join-link
token in the body is the authority: ``POST /join-links/inspect`` and
``POST /join-links/enroll``.

The corpus explorer of the friends app (``grimoire.corpus_friends``) reads the
shared corpus under ``/api/grimoire/corpus`` with the same identity check.

The app also serves the friends bundle at the root when the bundle is
present (``grimoire.web``). The bundle holds no campaign data, and those
routes check no identity. Every response of the bundle is private.

With ``GRIMOIRE_CHAT_ENABLED=true`` the app also mounts the private chat
routes under ``/internal/grimoire-chat`` (package ``grimoire_chat``). The flag
is off by default.

The anonymous join landing (``grimoire.join_landing``) answers ``GET`` and
``POST /join`` with no identity. Its two endpoints under
``/join/accept`` need an identity. It registers before the bundle.
"""

import os

from fastapi import FastAPI, Request
from fastapi.responses import JSONResponse
from sqlalchemy.exc import DataError

from auth.api import auth_error_handler
from auth.errors import AuthError


def _invalid_text_handler(_request: Request, exc: DataError) -> JSONResponse:
    """Map PostgreSQL invalid_text_representation (e.g. malformed UUID) to 404."""
    sqlstate = getattr(exc.orig, "sqlstate", None) or getattr(exc.orig, "pgcode", None)
    if sqlstate == "22P02":
        return JSONResponse({"detail": "not found"}, status_code=404)
    raise exc


def register(app: FastAPI) -> None:
    """Register the API routers, the join landing, then the friends bundle."""
    from grimoire.corpus_friends import router as corpus_router
    from grimoire.feedback import router as feedback_router
    from grimoire.join_landing import router as join_landing_router
    from grimoire.router import router
    from grimoire.web import mount_web

    app.add_exception_handler(DataError, _invalid_text_handler)
    app.include_router(router)
    app.include_router(feedback_router)
    app.include_router(corpus_router)
    if os.getenv("GRIMOIRE_CHAT_ENABLED", "") == "true":
        # grimoire_chat imports this package, so the import stays lazy: the
        # chat library is a separate Bazel target with no cycle back here.
        import grimoire_chat

        grimoire_chat.register(app)
    # The anonymous join landing registers before the web app: its catch-all
    # would otherwise answer /join.
    app.include_router(join_landing_router)
    mount_web(app)


# FastAPI parses a body before it checks the caller's identity, and parsed JSON
# can take 40 times its size in memory. The app's largest bodies, a note of 20,000
# characters or one clue for each character, stay far below this limit. A route
# that takes a file sets its own limit.
MAX_BODY_BYTES = 1024 * 1024

app = FastAPI(openapi_url=None, max_body_size=MAX_BODY_BYTES)
app.add_exception_handler(AuthError, auth_error_handler)
register(app)
