"""The browser-facing Grimoire identity: cookie credential, CSRF and lanes.

Adapted from the hub test of the same name. The campaign routes are not in
this package yet, so two synthetic routes carry the identity dependencies.
The route audits return with the routes.
"""

from __future__ import annotations

import json
import time

import jwt
import pytest
from auth.api import AuthentikStandingVerifier, AuthSettings
from auth.verifier import CloudflareAccessVerifier, TokenResolver
from cryptography.hazmat.primitives.asymmetric import rsa
from fastapi import Depends, FastAPI
from fastapi.testclient import TestClient
from sqlmodel import Session, select

from grimoire import access
from grimoire.browser_lane import (
    BROWSER_API_PREFIXES,
    GRIMOIRE_API_PREFIXES,
    is_browser_path,
)
from grimoire.db import get_session
from grimoire.models import AppUser
from grimoire.sqlite_fixture import sqlite_session

ISSUER = "https://auth.example.test/application/o/grimoire/"
BEARER_ISSUER = "https://auth.example.test/application/o/operators/"
BEARER_AUDIENCE = "https://private.example.test"
ACCESS_ISSUER = "https://team.cloudflareaccess.example.test"
ORIGIN = "https://friends.example.test"


def _app() -> FastAPI:
    app = FastAPI()

    @app.get("/api/grimoire/lobby")
    def lobby(
        principal=Depends(access.get_authenticated_identity),
        email: str = Depends(access.get_authenticated_email),
        session: Session = Depends(get_session),
    ):
        return {
            "user": {"email": email},
            "issuer": principal.issuer,
            "can_create_game": access.can_create_game(session, principal),
        }

    @app.post("/api/grimoire/campaigns")
    def create(email: str = Depends(access.get_game_creator_email)):
        return {"owner": email}

    return app


@pytest.fixture(name="browser")
def browser_fixture(monkeypatch):
    monkeypatch.setenv("PLATFORM_AUTH_ENFORCEMENT_ENABLED", "false")
    monkeypatch.delenv("GRIMOIRE_CREATION_RESTRICTION_ENABLED", raising=False)
    monkeypatch.delenv("GRIMOIRE_CREATOR_EMAILS", raising=False)
    monkeypatch.delenv("AUTH_CLOUDFLARE_ACCESS_ISSUER", raising=False)
    key = rsa.generate_private_key(public_exponent=65537, key_size=2048)
    jwk = json.loads(jwt.algorithms.RSAAlgorithm.to_jwk(key.public_key()))
    jwk.update({"kid": "grimoire", "alg": "RS256"})

    async def fetch(_url):
        return {"keys": [jwk]}

    verifier = AuthentikStandingVerifier(
        AuthSettings(
            authentik_jwks_url=f"{ISSUER}jwks/",
            authentik_issuer=ISSUER,
            authentik_audience="grimoire-friends",
            jwks_cache_ttl_s=300,
        ),
        fetch=fetch,
    )
    monkeypatch.setattr(access, "grimoire_verifier", lambda: verifier)
    monkeypatch.setenv("GRIMOIRE_BROWSER_ORIGIN", ORIGIN)
    shared = AuthSettings(
        authentik_jwks_url=f"{BEARER_ISSUER}jwks/",
        authentik_issuer=BEARER_ISSUER,
        authentik_audience=BEARER_AUDIENCE,
        jwks_cache_ttl_s=300,
        cloudflare_access_jwks_url=f"{ACCESS_ISSUER}/cdn-cgi/access/certs",
        cloudflare_access_issuer=ACCESS_ISSUER,
    )

    def token(**overrides):
        claims = {
            "iss": ISSUER,
            "sub": "player-one",
            "aud": "grimoire-friends",
            "exp": int(time.time()) + 300,
            "email": "player@example.test",
            "name": "Player",
        }
        claims.update(overrides)
        return jwt.encode(claims, key, algorithm="RS256", headers={"kid": "grimoire"})

    with sqlite_session() as session:
        app = _app()
        app.dependency_overrides[get_session] = lambda: session
        app.state.auth_resolver = TokenResolver(
            [
                AuthentikStandingVerifier(shared, fetch=fetch),
                CloudflareAccessVerifier(shared, fetch=fetch),
            ]
        )
        with TestClient(app) as client:
            client.token = token
            client.table = session
            yield client


def _cookie(token: str) -> dict[str, str]:
    return {"cookie": f"{access.BROWSER_COOKIE}={token}"}


def _bearer(browser, **overrides) -> dict[str, str]:
    claims = {"iss": BEARER_ISSUER, "aud": BEARER_AUDIENCE, **overrides}
    return {"authorization": f"Bearer {browser.token(**claims)}"}


def test_session_cookie_is_a_verified_credential(browser):
    response = browser.get("/api/grimoire/lobby", headers=_cookie(browser.token()))
    assert response.status_code == 200
    assert response.json()["user"]["email"] == "player@example.test"


@pytest.mark.parametrize(
    "overrides,status",
    [
        ({"aud": "moving-friends"}, 401),
        ({"exp": 1}, 401),
        # The Grimoire verifier does not own a foreign issuer's token.
        ({"iss": "https://foreign.example/"}, 403),
    ],
)
def test_cookie_token_is_verified_like_the_header_token(browser, overrides, status):
    for headers in (
        _cookie(browser.token(**overrides)),
        {"x-grimoire-token": browser.token(**overrides)},
    ):
        response = browser.get("/api/grimoire/lobby", headers=headers)
        assert response.status_code == status


def test_cookie_is_not_a_credential_until_an_origin_is_configured(browser, monkeypatch):
    monkeypatch.delenv("GRIMOIRE_BROWSER_ORIGIN")
    response = browser.get("/api/grimoire/lobby", headers=_cookie(browser.token()))
    assert response.status_code == 403


@pytest.mark.parametrize(
    "headers,status",
    [
        ({"origin": ORIGIN}, 200),
        ({"origin": ORIGIN, "sec-fetch-site": "same-origin"}, 200),
        # A form post from another site still carries the cookie.
        ({"origin": "https://evil.example"}, 403),
        ({"origin": "null"}, 403),
        ({}, 403),
        # A sibling subdomain is same-site but not same-origin.
        ({"origin": ORIGIN, "sec-fetch-site": "same-site"}, 403),
        ({"origin": ORIGIN, "sec-fetch-site": "cross-site"}, 403),
    ],
)
def test_cookie_writes_require_the_configured_origin(browser, headers, status):
    response = browser.post(
        "/api/grimoire/campaigns",
        json={"name": "Synthetic campaign"},
        headers={**_cookie(browser.token()), **headers},
    )
    assert response.status_code == status
    if status == 403:
        assert response.json()["detail"] == "cross-origin request refused"


def test_repeated_origin_header_fails_closed(browser):
    response = browser.post(
        "/api/grimoire/campaigns",
        json={"name": "Synthetic campaign"},
        headers=[
            ("cookie", f"{access.BROWSER_COOKIE}={browser.token()}"),
            ("origin", ORIGIN),
            ("origin", "https://evil.example"),
        ],
    )
    assert response.status_code == 403


def test_header_token_writes_need_no_origin(browser):
    # The Svelte BFF calls from inside the cluster and sends no Origin.
    response = browser.post(
        "/api/grimoire/campaigns",
        json={"name": "Synthetic campaign"},
        headers={"x-grimoire-token": browser.token()},
    )
    assert response.status_code == 200


def test_repeated_header_token_is_malformed(browser):
    response = browser.get(
        "/api/grimoire/lobby",
        headers=[
            ("x-grimoire-token", browser.token()),
            ("x-grimoire-token", browser.token()),
        ],
    )
    assert response.status_code == 401


def test_bearer_token_resolves_a_principal(browser):
    response = browser.get("/api/grimoire/lobby", headers=_bearer(browser))
    assert response.status_code == 200
    assert response.json() == {
        "user": {"email": "player@example.test"},
        "issuer": BEARER_ISSUER,
        "can_create_game": True,
    }
    user = browser.table.exec(select(AppUser)).one()
    assert (user.issuer, user.subject) == (BEARER_ISSUER, "player-one")


@pytest.mark.parametrize(
    "overrides",
    [
        {"iss": "https://foreign.example/"},
        {"aud": "another-audience"},
        {"exp": 1},
    ],
)
def test_wrong_issuer_audience_and_expired_bearer_return_401(browser, overrides):
    response = browser.get("/api/grimoire/lobby", headers=_bearer(browser, **overrides))
    assert response.status_code == 401
    assert response.headers["www-authenticate"] == "Bearer"
    assert browser.table.exec(select(AppUser)).all() == []


def test_cloudflare_access_assertion_resolves_a_principal(browser):
    assertion = browser.token(iss=ACCESS_ISSUER, aud="opaque-access-application-tag")
    response = browser.get(
        "/api/grimoire/lobby",
        headers={
            "cf-access-jwt-assertion": assertion,
            "x-auth-email": "Player@Example.test",
        },
    )
    assert response.status_code == 200
    assert response.json()["user"]["email"] == "player@example.test"
    assert response.json()["issuer"] == ACCESS_ISSUER


@pytest.mark.parametrize("overrides", [{"exp": 1}, {"iss": "https://foreign.example"}])
def test_invalid_cloudflare_access_assertion_returns_401(browser, overrides):
    assertion = browser.token(
        **{"iss": ACCESS_ISSUER, "aud": "opaque-access-application-tag", **overrides}
    )
    response = browser.get(
        "/api/grimoire/lobby", headers={"cf-access-jwt-assertion": assertion}
    )
    assert response.status_code == 401


def test_repeated_cloudflare_access_assertion_is_malformed(browser):
    assertion = browser.token(iss=ACCESS_ISSUER)
    response = browser.get(
        "/api/grimoire/lobby",
        headers=[
            ("cf-access-jwt-assertion", assertion),
            ("cf-access-jwt-assertion", assertion),
        ],
    )
    assert response.status_code == 401


@pytest.mark.parametrize(
    "headers",
    [
        {},
        # A projection is never authority by itself.
        {"x-auth-email": "player@example.test"},
    ],
)
def test_no_credential_is_refused(browser, headers):
    response = browser.get("/api/grimoire/lobby", headers=headers)
    assert response.status_code == 403


def test_projection_must_match_the_signed_email(browser):
    headers = {"x-grimoire-token": browser.token()}
    mismatch = browser.get(
        "/api/grimoire/lobby", headers={**headers, "x-auth-email": "dm@example.test"}
    )
    assert mismatch.status_code == 403
    assert mismatch.json()["detail"] == "identity projection mismatch"


def test_workload_token_is_not_a_human_identity(browser):
    response = browser.get(
        "/api/grimoire/lobby",
        headers={"x-grimoire-token": browser.token(email=None)},
    )
    assert response.status_code == 403


def test_another_identity_cannot_take_an_established_email(browser):
    headers = {"x-grimoire-token": browser.token()}
    assert browser.get("/api/grimoire/lobby", headers=headers).status_code == 200
    other = {"x-grimoire-token": browser.token(sub="player-two")}
    assert browser.get("/api/grimoire/lobby", headers=other).status_code == 409


@pytest.mark.parametrize(
    "allowed,verified,expected",
    [
        ("", True, False),
        (", ,", True, False),
        ("other@example.test", True, False),
        ("player@example.test", False, False),
        ("player@example.test", "true", False),
        ("player@example.test", None, False),
        ("player@example.test", True, True),
        ("other@example.test, PLAYER@EXAMPLE.TEST ", True, True),
    ],
)
def test_local_creation_policy_at_cookie_routes(
    browser, monkeypatch, allowed, verified, expected
):
    monkeypatch.setenv("GRIMOIRE_CREATION_RESTRICTION_ENABLED", "true")
    monkeypatch.setenv("GRIMOIRE_CREATOR_EMAILS", allowed)
    headers = {
        **_cookie(browser.token(email_verified=verified)),
        "origin": ORIGIN,
    }
    lobby = browser.get("/api/grimoire/lobby", headers=headers)
    assert lobby.json()["can_create_game"] is expected
    created = browser.post(
        "/api/grimoire/campaigns", json={"name": "Synthetic campaign"}, headers=headers
    )
    assert created.status_code == (200 if expected else 403)


@pytest.mark.parametrize(
    "trusted_issuer,expected", [(ISSUER, 200), ("https://other.test/", 403)]
)
def test_creation_preserves_trusted_cloudflare_mailbox_proof(
    browser, monkeypatch, trusted_issuer, expected
):
    monkeypatch.setenv("GRIMOIRE_CREATION_RESTRICTION_ENABLED", "true")
    monkeypatch.setenv("GRIMOIRE_CREATOR_EMAILS", "player@example.test")
    monkeypatch.setenv("AUTH_CLOUDFLARE_ACCESS_ISSUER", trusted_issuer)
    # The verifier has checked this token's signature and issuer. The configured
    # Access issuer supplies mailbox proof without an email_verified claim.
    headers = {"x-grimoire-token": browser.token()}
    assert browser.get("/api/grimoire/lobby", headers=headers).json()[
        "can_create_game"
    ] is (expected == 200)
    assert (
        browser.post(
            "/api/grimoire/campaigns",
            json={"name": "Synthetic campaign"},
            headers=headers,
        ).status_code
        == expected
    )


def test_prefixes_match_whole_segments():
    assert GRIMOIRE_API_PREFIXES == (
        "/api/grimoire/lobby",
        "/api/grimoire/campaigns",
        "/api/grimoire/invitations",
        "/api/grimoire/feedback",
    )
    assert BROWSER_API_PREFIXES[: len(GRIMOIRE_API_PREFIXES)] == GRIMOIRE_API_PREFIXES
    assert is_browser_path("/api/grimoire/campaigns/abc/notes")
    assert not is_browser_path("/api/grimoire/campaigns-export")
    assert not is_browser_path("/api/grimoire/chunks/abc/image")
