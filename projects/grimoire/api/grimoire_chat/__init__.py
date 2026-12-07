"""Private Grimoire chat: session, message and transcript for campaign members.

The hub served this chat to anonymous visitors behind Turnstile, with share and
fork. Here every route needs a verified human identity and a live membership in
the session's campaign, and retrieval sees only what that member may see. The
campaign app mounts the router only when ``GRIMOIRE_CHAT_ENABLED`` is ``true``.
"""

from __future__ import annotations

from fastapi import FastAPI

__all__ = ["register"]


def register(app: FastAPI) -> None:
    """Register the private grimoire-chat routes."""
    from grimoire_chat.router import router

    app.include_router(router)
