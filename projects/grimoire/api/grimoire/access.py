"""Verified identity dependencies for Grimoire's private campaign API."""

import os
from functools import lru_cache
from typing import Annotated

from auth.api import (
    AuthentikStandingVerifier,
    Authority,
    AuthSettings,
    Principal,
    PrincipalKind,
    get_default_resolver,
    get_principal,
    is_operator,
    operator_groups,
    platform_enforcement_enabled,
    require_application_permission,
)
from auth.browser_cookie import (  # noqa: F401 - names kept for callers and tests
    BROWSER_COOKIE,
    browser_origin,
)
from auth.browser_cookie import browser_token as _browser_token
from auth.dependencies import resolve_authorization
from auth.errors import AuthError, AuthErrorReason
from fastapi import Depends, HTTPException, Request
from sqlmodel import Session

from grimoire.accounts import sync_user
from grimoire.db import get_session


@lru_cache(maxsize=1)
def grimoire_verifier() -> AuthentikStandingVerifier:
    # This audience is accepted only by the Grimoire dependency, never by the
    # shared resolver for operator APIs or MCP.
    return AuthentikStandingVerifier(
        AuthSettings(
            authentik_jwks_url=os.getenv("GRIMOIRE_AUTH_JWKS_URL", ""),
            authentik_issuer=os.getenv("GRIMOIRE_AUTH_ISSUER", ""),
            authentik_audience=os.getenv("GRIMOIRE_AUTH_AUDIENCE", ""),
            jwks_cache_ttl_s=300,
            allow_username_identity=platform_enforcement_enabled(),
        )
    )


async def get_authenticated_identity(
    request: Request,
    principal: Annotated[Principal, Depends(get_principal)],
) -> Principal:
    """Return a verified human identity whose proxy projection is consistent.

    Tests and the local rehearsal carry a dedicated signed ID token in
    X-Grimoire-Token; no deployed component sends that header any more.
    The friends lane's browser UI carries the same token in its session cookie.
    Private gateway requests carry a signed Cloudflare Access assertion and an
    ``X-Auth-Email`` projection. Direct callers carry a standing bearer token.
    The shared principal resolver verifies either credential. A projection is
    never authority by itself, and when present it must match the signed email.
    """
    token = request.headers.get("x-grimoire-token")
    if token:
        if len(request.headers.getlist("x-grimoire-token")) != 1:
            raise AuthError(AuthErrorReason.MALFORMED)
    else:
        token = _browser_token(request)
    if token:
        principal = await grimoire_verifier().verify(token)
        if principal is None:
            raise HTTPException(403, "Grimoire identity required")
    if principal.authority is Authority.ANONYMOUS:
        access_assertions = request.headers.getlist("cf-access-jwt-assertion")
        if len(access_assertions) > 1:
            raise AuthError(AuthErrorReason.MALFORMED)
        if access_assertions:
            resolver = getattr(request.app.state, "auth_resolver", None)
            if resolver is None:
                resolver = get_default_resolver()
            principal = await resolve_authorization(
                f"Bearer {access_assertions[0]}",
                resolver,
            )

    if (
        principal.authority is not Authority.STANDING
        or principal.kind is not PrincipalKind.HUMAN
        or (
            principal.email is None
            and not (platform_enforcement_enabled() and principal.username)
        )
    ):
        raise HTTPException(
            status_code=403,
            detail="verified human identity required",
        )

    email = (principal.email or f"@{principal.username}").strip().lower()
    if not email or len(email) > 320:
        raise HTTPException(status_code=403, detail="verified email required")

    projected = request.headers.getlist("x-auth-email")
    if len(projected) > 1:
        raise HTTPException(
            status_code=403,
            detail="ambiguous X-Auth-Email header",
        )
    if projected and projected[0].strip().lower() != email:
        raise HTTPException(status_code=403, detail="identity projection mismatch")

    return principal


def get_authenticated_email(
    principal: Annotated[Principal, Depends(get_authenticated_identity)],
    session: Annotated[Session, Depends(get_session)],
) -> str:
    """Return the normalized email of a verified human principal."""
    email = principal.email or (
        f"@{principal.username}"
        if platform_enforcement_enabled() and principal.username
        else None
    )
    if email is None:  # Kept explicit for type narrowing after the dependency.
        raise HTTPException(status_code=403, detail="verified email required")
    if principal.issuer:
        if platform_enforcement_enabled():
            require_application_permission(session, principal, "grimoire.access")
        return sync_user(session, principal).email
    return email.strip().lower()


def get_game_creator_email(
    principal: Annotated[Principal, Depends(get_authenticated_identity)],
    email: Annotated[str, Depends(get_authenticated_email)],
    session: Annotated[Session, Depends(get_session)],
) -> str:
    require_game_creator(session, principal)
    return email


def require_game_creator(session: Session, principal: Principal) -> None:
    """Apply the same creation policy to the mutation and lobby capability."""
    if platform_enforcement_enabled():
        require_application_permission(session, principal, "grimoire.create_game")
        return
    if os.getenv("GRIMOIRE_CREATION_RESTRICTION_ENABLED", "") != "true":
        return

    # Match the mailbox proof accepted for legacy account linking. Cloudflare
    # Access verifies its mailbox itself and does not carry email_verified.
    verified_email = principal.email_verified or (
        bool(principal.issuer)
        and principal.issuer == os.getenv("AUTH_CLOUDFLARE_ACCESS_ISSUER")
    )
    email = (principal.email or "").strip().lower()
    allowed = {
        entry.strip().lower()
        for entry in os.getenv("GRIMOIRE_CREATOR_EMAILS", "").split(",")
        if entry.strip()
    }
    if not verified_email or not email or email not in allowed:
        raise HTTPException(403, "campaign creation not permitted")


def can_create_game(session: Session, principal: Principal) -> bool:
    try:
        require_game_creator(session, principal)
    except HTTPException:
        return False
    return True
