"""The browser-facing Grimoire identity: cookie credential, CSRF and lanes.

Adapted from the hub test of the same name. The ``browser`` fixture carries the
identity dependencies on two synthetic routes. The ``campaign_browser`` fixture
runs the hub cases that need the campaign routes, and the route audits read the
campaign app.
"""

from __future__ import annotations

import json
import os
from pathlib import Path
import re
import time
from contextlib import contextmanager

import jwt
import pytest
from auth.api import AuthentikStandingVerifier, AuthSettings
from auth.verifier import CloudflareAccessVerifier, TokenResolver
from cryptography.hazmat.primitives.asymmetric import rsa
from fastapi import Depends, FastAPI
from fastapi.routing import APIRoute, iter_route_contexts
from fastapi.testclient import TestClient
from sqlmodel import Session, select

from grimoire import access
from grimoire.app_campaign import register
from grimoire.browser_lane import (
    BROWSER_API_PREFIXES,
    GRIMOIRE_API_PREFIXES,
    is_browser_path,
)
from grimoire.db import get_session
from grimoire.models import AppUser, Campaign, CampaignMember, Entity, PlayerCharacter
from grimoire.router import _alias_operator
from grimoire.sheets import ABILITIES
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


@contextmanager
def _browser(monkeypatch, app):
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


@pytest.fixture(name="browser")
def browser_fixture(monkeypatch):
    with _browser(monkeypatch, _app()) as client:
        yield client


@pytest.fixture(name="campaign_browser")
def campaign_browser_fixture(monkeypatch):
    """The same credentials against the campaign routes."""
    app = FastAPI()
    register(app)
    with _browser(monkeypatch, app) as client:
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
        "/api/grimoire/corpus",
    )
    assert BROWSER_API_PREFIXES[: len(GRIMOIRE_API_PREFIXES)] == GRIMOIRE_API_PREFIXES
    assert is_browser_path("/api/grimoire/campaigns/abc/notes")
    assert not is_browser_path("/api/grimoire/campaigns-export")
    assert not is_browser_path("/api/grimoire/chunks/abc/image")


# The hub cases below need the campaign routes.


@pytest.mark.parametrize(
    "headers,status", [({"origin": ORIGIN}, 201), ({"origin": "null"}, 403), ({}, 403)]
)
def test_feedback_writes_share_the_cookie_rules(campaign_browser, headers, status):
    browser = campaign_browser
    response = browser.post(
        "/api/grimoire/feedback",
        json={"text": "The dice feel slow.", "page": "/"},
        headers={**_cookie(browser.token()), **headers},
    )
    assert response.status_code == status


def test_cookie_switch_after_restore_refuses_the_sheet_save(campaign_browser):
    browser = campaign_browser
    first = {**_cookie(browser.token()), "origin": ORIGIN}
    second = {
        **_cookie(browser.token(sub="player-two", email="second@example.test")),
        "origin": ORIGIN,
    }
    lobby = "/api/grimoire/lobby"
    second_id = browser.get(lobby, headers=second).json()["user"]["id"]
    editor_id = browser.get(lobby, headers=first).json()["user"]["id"]
    campaign = Campaign(name="Table")
    character = PlayerCharacter(campaign_id=campaign.id, character_name="Arden")
    member = CampaignMember(
        campaign_id=campaign.id,
        app_user_id=editor_id,
        role="player",
        player_character_id=character.id,
    )
    other = CampaignMember(
        campaign_id=campaign.id, app_user_id=second_id, role="player"
    )
    browser.table.add_all(
        [
            campaign,
            character,
            member,
            other,
            Entity(entity_type="race", name="Human", is_global=True),
            Entity(
                entity_type="class",
                name="Fighter",
                is_global=True,
                detail={"hit_die": "d10", "saves": "Strength, Constitution"},
            ),
        ]
    )
    browser.table.commit()
    history = f"/api/grimoire/campaigns/{campaign.id}/characters/{character.id}/sheets"
    header = "X-Grimoire-Expected-User-Id"
    created = browser.post(
        f"{history}/drafts",
        headers={**first, header: editor_id},
        json={
            "ancestry": "Human",
            "class_name": "Fighter",
            "level": 3,
            "ability_scores": dict.fromkeys(ABILITIES, 12),
        },
    )
    assert created.status_code == 200, created.text
    restored = browser.get(history, headers=first).json()["versions"][0]
    path = f"{history}/{restored['id']}"
    changes = {**restored["sheet"], "level": 4}

    # The seat moves and another tab switches the cookie before the next poll.
    member.player_character_id = None
    browser.table.flush()
    other.player_character_id = character.id
    browser.table.commit()
    refused = browser.patch(path, headers={**second, header: editor_id}, json=changes)
    assert refused.status_code == 409, refused.text
    assert refused.json() == {
        "detail": "Your account changed. Reload Grimoire before editing this sheet."
    }
    assert browser.get(history, headers=second).json()["versions"] == [restored]
    saved = browser.patch(path, headers={**second, header: second_id}, json=changes)
    assert saved.status_code == 200, saved.text
    assert saved.json()["sheet"] == changes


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
def test_local_creation_policy_at_campaign_routes(
    campaign_browser, monkeypatch, allowed, verified, expected
):
    browser = campaign_browser
    monkeypatch.setenv("GRIMOIRE_CREATION_RESTRICTION_ENABLED", "true")
    monkeypatch.setenv("GRIMOIRE_CREATOR_EMAILS", allowed)
    headers = {
        **_cookie(browser.token(email_verified=verified)),
        "origin": ORIGIN,
    }
    lobby = browser.get("/api/grimoire/lobby", headers=headers)
    assert lobby.status_code == 200, lobby.text
    assert lobby.json()["can_create_game"] is expected
    response = browser.post(
        "/api/grimoire/campaigns", json={"name": "Our table"}, headers=headers
    )
    assert response.status_code == (200 if expected else 403), response.text
    # Account synchronization may register a principal, but denial must not
    # create either a campaign or its initial DM membership.
    campaigns = browser.table.exec(select(Campaign)).all()
    members = browser.table.exec(select(CampaignMember)).all()
    assert len(campaigns) == len(members) == int(expected)
    if expected:
        assert members[0].role == "dm"
        assert campaigns[0].owner_app_user_id == members[0].app_user_id


@pytest.mark.parametrize("enabled", [None, "false"])
def test_disabled_creation_policy_keeps_signed_email_compatibility(
    campaign_browser, monkeypatch, enabled
):
    browser = campaign_browser
    if enabled is not None:
        monkeypatch.setenv("GRIMOIRE_CREATION_RESTRICTION_ENABLED", enabled)
    monkeypatch.setenv("GRIMOIRE_CREATOR_EMAILS", "other@example.test")
    headers = {"x-grimoire-token": browser.token(email_verified=False)}
    assert (
        browser.get("/api/grimoire/lobby", headers=headers).json()["can_create_game"]
        is True
    )
    assert (
        browser.post(
            "/api/grimoire/campaigns", json={"name": "Compatible"}, headers=headers
        ).status_code
        == 200
    )


@pytest.mark.parametrize(
    "claims,projection",
    [
        ({"email": "other@example.test", "email_verified": True}, None),
        (
            {"email": "other@example.test", "email_verified": True},
            "player@example.test",
        ),
        (
            {"email": "player@example.test", "email_verified": True},
            "other@example.test",
        ),
        ({"email": None, "email_verified": True}, None),
        ({"aud": "wrong", "email_verified": True}, None),
        ({"email_verified": True, "platform_user_type": "service_account"}, None),
    ],
)
def test_creation_restriction_uses_verified_identity_not_request_fields(
    campaign_browser, monkeypatch, claims, projection
):
    browser = campaign_browser
    monkeypatch.setenv("GRIMOIRE_CREATION_RESTRICTION_ENABLED", "true")
    monkeypatch.setenv("GRIMOIRE_CREATOR_EMAILS", "player@example.test")
    headers = {"x-grimoire-token": browser.token(**claims)}
    if projection:
        headers["x-auth-email"] = projection
    lobby = browser.get("/api/grimoire/lobby", headers=headers)
    assert lobby.status_code in (200, 401, 403)
    if lobby.status_code == 200:
        assert lobby.json()["can_create_game"] is False
    response = browser.post(
        "/api/grimoire/campaigns",
        json={"name": "Spoofed", "email": "player@example.test", "role": "dm"},
        headers=headers,
    )
    assert response.status_code in (401, 403), response.text
    assert browser.table.exec(select(Campaign)).all() == []
    assert browser.table.exec(select(CampaignMember)).all() == []


def test_projection_alone_cannot_create_an_allowlisted_campaign(
    campaign_browser, monkeypatch
):
    browser = campaign_browser
    monkeypatch.setenv("GRIMOIRE_CREATION_RESTRICTION_ENABLED", "true")
    monkeypatch.setenv("GRIMOIRE_CREATOR_EMAILS", "player@example.test")
    for path in ("/api/grimoire/lobby", "/api/grimoire/campaigns"):
        response = browser.request(
            "GET" if path.endswith("lobby") else "POST",
            path,
            headers={"x-auth-email": "player@example.test"},
            json={"name": "Spoofed"},
        )
        assert response.status_code == 403
    assert browser.table.exec(select(Campaign)).all() == []
    assert browser.table.exec(select(CampaignMember)).all() == []


def test_creation_normalizes_the_signed_mailbox(campaign_browser, monkeypatch):
    browser = campaign_browser
    monkeypatch.setenv("GRIMOIRE_CREATION_RESTRICTION_ENABLED", "true")
    monkeypatch.setenv("GRIMOIRE_CREATOR_EMAILS", "player@example.test")
    headers = {
        "x-grimoire-token": browser.token(
            email=" PLAYER@EXAMPLE.TEST ", email_verified=True
        )
    }
    assert (
        browser.get("/api/grimoire/lobby", headers=headers).json()["can_create_game"]
        is True
    )
    assert (
        browser.post(
            "/api/grimoire/campaigns", json={"name": "Normalized"}, headers=headers
        ).status_code
        == 200
    )


def test_existing_owner_and_dm_cannot_create_when_not_allowlisted(
    campaign_browser, monkeypatch
):
    browser = campaign_browser
    headers = {"x-grimoire-token": browser.token(email_verified=True)}
    first = browser.post(
        "/api/grimoire/campaigns", json={"name": "Existing"}, headers=headers
    )
    assert first.status_code == 200
    monkeypatch.setenv("GRIMOIRE_CREATION_RESTRICTION_ENABLED", "true")
    monkeypatch.setenv("GRIMOIRE_CREATOR_EMAILS", "other@example.test")
    lobby = browser.get("/api/grimoire/lobby", headers=headers).json()
    assert lobby["can_create_game"] is False
    assert lobby["campaigns"][0]["role"] == "dm"
    assert lobby["campaigns"][0]["is_owner"] is True
    assert (
        browser.post(
            "/api/grimoire/campaigns", json={"name": "Denied"}, headers=headers
        ).status_code
        == 403
    )
    assert len(browser.table.exec(select(Campaign)).all()) == 1
    assert len(browser.table.exec(select(CampaignMember)).all()) == 1


def _depends_on(dependant, call) -> bool:
    return dependant.call is call or any(
        _depends_on(child, call) for child in dependant.dependencies
    )


def _routes():
    app = FastAPI()
    register(app)
    for context in iter_route_contexts(app.routes):
        if not context.path.startswith("/api/"):
            continue  # FastAPI's own docs routes.
        assert isinstance(context.original_route, APIRoute), context.path
        guarded = _depends_on(
            context.original_route.dependant, access.get_authenticated_identity
        )
        yield context.path, sorted(context.methods), guarded


def test_every_browser_routed_path_enforces_grimoire_identity():
    routed = [route for route in _routes() if is_browser_path(route[0])]
    assert len(routed) > 50, "the campaign API should be browser-routed"
    assert [route for route in routed if not route[2]] == []


CAPABILITY_ROUTES = {
    "/api/grimoire/join-links/inspect",
    "/api/grimoire/join-links/enroll",
}
LIBRARY_READS = (
    "/api/grimoire/books",
    "/api/grimoire/books/{book_id}/sections",
    "/api/grimoire/books/{book_id}/read",
    "/api/grimoire/chunks/{chunk_id}/image",
)


def test_only_the_capability_routes_have_no_identity_check():
    """The join-link token is the authority there. They stay off the cookie lane."""
    app = FastAPI()
    register(app)
    open_paths = set()
    for context in iter_route_contexts(app.routes):
        if not context.path.startswith("/api/"):
            continue  # FastAPI's own docs routes.
        dependant = context.original_route.dependant
        # The alias review routes take a bearer operator, not the cookie lane.
        if not any(
            _depends_on(dependant, call)
            for call in (access.get_authenticated_identity, _alias_operator)
        ):
            open_paths.add(context.path)
    assert open_paths == CAPABILITY_ROUTES
    assert not any(is_browser_path(path) for path in open_paths)


def test_library_reads_need_identity_and_stay_off_the_browser_lane():
    """The hub left these to its private gateway. The app now checks them."""
    guarded = {path for path, _methods, guarded in _routes() if guarded}
    assert set(LIBRARY_READS) <= guarded
    assert not any(is_browser_path(path) for path in LIBRARY_READS)


def test_every_route_refuses_a_request_without_identity(campaign_browser, monkeypatch):
    """No credential is 403 and a bad token is 401, before any handler runs."""
    browser = campaign_browser
    # With transcripts off, the eight transcript routes answer 404 to everyone.
    monkeypatch.setenv("GRIMOIRE_TRANSCRIPT_ENABLED", "true")
    # A bearer token reaches every route, the alias review routes included.
    expired = _bearer(browser, exp=1)
    audited = 0
    for path, methods, _guarded in _routes():
        if path in CAPABILITY_ROUTES:
            continue
        url = re.sub(r"{[^}]+}", "1", path)
        for method in methods:
            anonymous = browser.request(method, url)
            assert anonymous.status_code == 403, (method, path)
            assert browser.request(method, url, headers=expired).status_code == 401, (
                method,
                path,
            )
            audited += 1
    assert audited == 103  # 13 corpus explorer reads, 2 campaign adventure routes.
    assert browser.table.exec(select(AppUser)).all() == []


@pytest.mark.parametrize("path", LIBRARY_READS)
def test_library_reads_admit_a_verified_identity(campaign_browser, path):
    browser = campaign_browser
    response = browser.get(
        re.sub(r"{[^}]+}", "1", path),
        headers={"x-grimoire-token": browser.token()},
    )
    assert response.status_code in (200, 404), response.text


def test_browser_api_schema_matches_committed_contract():
    from grimoire import browser_api_schema

    root = Path(__file__).resolve().parents[2]
    if "TEST_SRCDIR" in os.environ:
        root = (
            Path(os.environ["TEST_SRCDIR"])
            / os.environ["TEST_WORKSPACE"]
            / "projects/grimoire"
        )
    committed = (root / "web/friends/src/api/schema.ts").read_text(encoding="utf-8")
    rendered = browser_api_schema.render()
    assert rendered == committed
    assert "export interface SessionEventView" in rendered
    assert "author_label?: string | null;" in rendered
    assert "recipient_labels?: Array<string>;" in rendered
    assert 'kind: "character" | "party" | "dm";' in rendered
    assert 'kind?: "character" | "party" | "dm" | null;' in rendered
