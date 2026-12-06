"""The campaign and operator API. No workload serves this app yet.

It is separate from the corpus app (``grimoire.app``), which admits a reader
through Turnstile. Every route here needs a verified human identity, and the
app does not depend on a gateway for that. The alias review routes take a
bearer token of an operator. Each other route, the four library reads
included, uses ``grimoire.access.get_authenticated_identity``. Two routes are
open by design, because the join-link
token in the body is the authority: ``POST /join-links/inspect`` and
``POST /join-links/enroll``.
"""

from fastapi import FastAPI

from auth.api import auth_error_handler
from auth.errors import AuthError


def register(app: FastAPI) -> None:
    """Register the campaign router and the feedback router."""
    from grimoire.feedback import router as feedback_router
    from grimoire.router import router

    app.include_router(router)
    app.include_router(feedback_router)


app = FastAPI(openapi_url=None)
app.add_exception_handler(AuthError, auth_error_handler)
register(app)
