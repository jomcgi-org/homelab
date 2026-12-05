"""The campaign and operator API. No workload serves this app yet.

It is separate from the corpus app (``grimoire.app``): the corpus app admits a
reader through Turnstile, and each route here checks a verified identity.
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
