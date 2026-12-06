"""The campaign and operator API. No workload serves this app yet.

It is separate from the corpus app (``grimoire.app``), which admits a reader
through Turnstile. Every route here needs a verified human identity, and the
app does not depend on a gateway for that. The alias review routes take a
bearer token of an operator. Each other route, the four library reads
included, uses ``grimoire.access.get_authenticated_identity``. Two routes are
open by design, because the join-link
token in the body is the authority: ``POST /join-links/inspect`` and
``POST /join-links/enroll``.

The app also serves the friends bundle under ``/grimoire`` when the bundle is
present (``grimoire.web``). The bundle holds no campaign data, and those
routes check no identity. Every response of the bundle is private.

With ``GRIMOIRE_CHAT_ENABLED=true`` the app also mounts the private chat
routes under ``/internal/grimoire-chat`` (package ``grimoire_chat``). The flag
is off by default.
"""

import os

from fastapi import FastAPI

from auth.api import auth_error_handler
from auth.errors import AuthError


def register(app: FastAPI) -> None:
    """Register the API routers, then the friends bundle under /grimoire."""
    from grimoire.feedback import router as feedback_router
    from grimoire.router import router
    from grimoire.web import mount_web

    app.include_router(router)
    app.include_router(feedback_router)
    if os.getenv("GRIMOIRE_CHAT_ENABLED", "") == "true":
        # grimoire_chat imports this package, so the import stays lazy: the
        # chat library is a separate Bazel target with no cycle back here.
        import grimoire_chat

        grimoire_chat.register(app)
    # The anonymous join landing (HOME-1833) registers here, before the web
    # app: its catch-all would otherwise answer /grimoire/join.
    mount_web(app)


app = FastAPI(openapi_url=None)
app.add_exception_handler(AuthError, auth_error_handler)
register(app)
