"""Every production-registered campaign route must pass the leak matrix."""

from __future__ import annotations

import copy
import hashlib
import os
import re
import secrets
from dataclasses import dataclass, field, replace
from datetime import datetime, timedelta, timezone
from pathlib import Path
from uuid import uuid4

import httpx
import pytest
from fastapi import FastAPI
from fastapi.routing import APIRoute, iter_route_contexts
from fastapi.testclient import TestClient

from grimoire import images, join_links, search
from grimoire.app_campaign import app as campaign_app
from grimoire.app_campaign import register
from grimoire.handouts import MAX_UPLOAD_BYTES
from grimoire.models import CampaignJoinLink, KnowledgeGrant, SessionEvent
from grimoire.router_public import router as public_router
from grimoire.testing.leak_harness import (
    PNG_BYTES,
    ROLES,
    SHEET_BODY,
    fake_knn,
    seed_handouts,
    sqlite_harness,
)

PREFIX = "/api/grimoire/campaigns/{campaign_id}"
CHARACTER = "/characters/{player_character_id}/sheets"
VERSION = CHARACTER + "/{sheet_version_id}"


@dataclass(frozen=True)
class Case:
    params: dict = field(default_factory=dict)
    body: dict | None = None
    query: dict = field(default_factory=dict)
    caller: str = "dm"
    success: int = 200
    state: str | None = None
    denials: dict[str, int] = field(default_factory=dict)
    denied_writers: tuple[str, ...] = ("dm", "player_a", "player_b", "no_character")
    read_only: bool = False
    # Multipart upload parts, sent instead of a JSON body.
    files: dict | None = None
    # GET only: exact status per viewer where the audience is narrower than the
    # campaign (a handout aimed at one PC), checked before the generic rules.
    reads: dict[str, int] = field(default_factory=dict)
    # The positive control returns bytes, not JSON.
    binary: bool = False


# $row.column values resolve against real persisted fixture rows. Bodies are
# valid requests; no denial may pass through FastAPI's validation error (422).
CASES = {
    ("POST", PREFIX + "/facts/{fact_id}/dispute"): Case(
        params={"fact_id": "$fact_a.id"},
        caller="player_a",
        denied_writers=("dm", "player_b", "no_character"),
    ),
    ("GET", PREFIX + "/inventory"): Case(),
    ("GET", PREFIX + "/inventory/changes"): Case(),
    ("POST", PREFIX + "/inventory"): Case(body={"owner": "party", "name": "Rope"}),
    ("PATCH", PREFIX + "/inventory/{item_id}"): Case(
        params={"item_id": "$item_a.id"},
        body={"quantity": 2, "reason": "Used one"},
        caller="player_a",
        denied_writers=("player_b", "no_character"),
    ),
    ("POST", PREFIX + "/inventory/{item_id}/move"): Case(
        params={"item_id": "$item_a.id"},
        body={"owner": "party"},
        caller="player_a",
        denied_writers=("player_b", "no_character"),
    ),
    ("DELETE", PREFIX + "/inventory/{item_id}"): Case(
        params={"item_id": "$item_party.id"}, success=204
    ),
    ("GET", PREFIX + "/transcript/settings"): Case(),
    ("PATCH", PREFIX + "/transcript/settings"): Case(
        body={"retention_days": 14},
    ),
    ("POST", PREFIX + "/sessions/{session_id}/utterances"): Case(
        params={"session_id": "$campaign_session.id"},
        body={
            "speaker_member_id": "$member_player_a.id",
            "text": "Attributed utterance",
            "started_at": "2026-10-10T12:00:00Z",
            "ended_at": "2026-10-10T12:00:01Z",
            "confidence": 0.9,
            "source": "table",
        },
        state="transcript",
    ),
    ("PUT", PREFIX + "/transcript/consent"): Case(
        body={"processor": "New processor"},
        caller="player_a",
        denied_writers=(),
    ),
    ("DELETE", PREFIX + "/transcript/consent"): Case(
        caller="player_a",
        success=204,
        denied_writers=(),
    ),
    ("GET", PREFIX + "/transcript/consent"): Case(),
    ("GET", PREFIX + "/sessions/{session_id}/transcript"): Case(
        params={"session_id": "$campaign_session.id"},
    ),
    ("PUT", PREFIX + "/sessions/{session_id}/transcript"): Case(
        params={"session_id": "$campaign_session.id"},
        body={"state": "on"},
        state="play",
    ),
    ("POST", PREFIX + "/grants/preview"): Case(
        state="play",
        read_only=True,
        body={
            "grants": [
                {
                    "entity_id": "$private.id",
                    "player_character_id": "$character.id",
                    "grant_scope": "partial",
                    "revealed_details": {"clue": "A preview"},
                }
            ]
        },
    ),
    ("GET", PREFIX): Case(),
    ("GET", PREFIX + "/voices"): Case(read_only=True),
    ("PUT", PREFIX + "/voices/{speaker_key}"): Case(
        params={"speaker_key": "$private.id"},
        body={"voice_hint": {"lang": "en-GB", "names": ["English"]}, "rate": 1.1},
    ),
    ("DELETE", PREFIX + "/voices/{speaker_key}"): Case(
        params={"speaker_key": "narrator"},
        success=204,
    ),
    ("GET", PREFIX + "/notes"): Case(),
    ("POST", PREFIX + "/notes"): Case(
        body={"kind": "character", "title": "New note"},
        caller="player_a",
        denied_writers=("dm", "no_character"),
    ),
    ("GET", PREFIX + "/notes/{note_id}"): Case(params={"note_id": "$note_party.id"}),
    ("PATCH", PREFIX + "/notes/{note_id}"): Case(
        params={"note_id": "$note_private.id"},
        body={"title": "Edited note"},
        caller="player_a",
    ),
    ("DELETE", PREFIX + "/notes/{note_id}"): Case(
        params={"note_id": "$note_private.id"},
        caller="player_a",
        success=204,
    ),
    ("POST", PREFIX + "/characters"): Case(
        body={"character_name": "New PC", "sheet": {}}
    ),
    ("GET", PREFIX + "/characters"): Case(),
    ("POST", PREFIX + "/characters/self"): Case(
        body={"name": "New PC"},
        caller="no_character",
        denials={"player_a": 409, "player_b": 409, "dm": 403},
    ),
    ("GET", PREFIX + CHARACTER): Case(params={"player_character_id": "$character.id"}),
    ("GET", PREFIX + CHARACTER + "/options"): Case(
        params={"player_character_id": "$character.id"}
    ),
    ("POST", PREFIX + CHARACTER + "/drafts"): Case(
        params={"player_character_id": "$character.id"},
        body=SHEET_BODY,
        caller="player_b",
        state="closed",
    ),
    ("PATCH", PREFIX + VERSION): Case(
        params={
            "player_character_id": "$character.id",
            "sheet_version_id": "$sheet.id",
        },
        body=SHEET_BODY,
        caller="player_b",
    ),
    ("POST", PREFIX + VERSION + "/submit"): Case(
        params={
            "player_character_id": "$character.id",
            "sheet_version_id": "$sheet.id",
        },
        caller="player_b",
        state="submit",
    ),
    ("POST", PREFIX + VERSION + "/approve"): Case(
        params={
            "player_character_id": "$character.id",
            "sheet_version_id": "$sheet.id",
        },
        body={"comment": "Approved"},
        state="submitted",
    ),
    ("POST", PREFIX + VERSION + "/return"): Case(
        params={
            "player_character_id": "$character.id",
            "sheet_version_id": "$sheet.id",
        },
        body={"comment": "Please revise"},
        state="submitted",
    ),
    ("GET", PREFIX + "/members"): Case(),
    ("PUT", PREFIX + "/members/{member_id}/character"): Case(
        params={"member_id": "$member_no_character.id"},
        body={"new": {"name": "New PC"}},
    ),
    ("DELETE", PREFIX + "/members/{member_id}"): Case(
        params={"member_id": "$member.id"}, success=204
    ),
    ("GET", PREFIX + "/grants"): Case(),
    ("GET", PREFIX + "/adventure"): Case(
        reads={"player_a": 403, "player_b": 403, "no_character": 403},
    ),
    ("PUT", PREFIX + "/adventure"): Case(body={"adventure_id": "$adventure.id"}),
    ("POST", PREFIX + "/grants/bulk"): Case(
        body={
            "grants": [
                {
                    "entity_id": "$private.id",
                    "player_character_id": "$character.id",
                    "grant_scope": "name_only",
                }
            ]
        },
        state="play",
    ),
    ("PATCH", PREFIX + "/grants/{grant_id}"): Case(
        params={"grant_id": "$grant.id"},
        body={"grant_scope": "partial"},
    ),
    ("DELETE", PREFIX + "/grants/{grant_id}"): Case(
        params={"grant_id": "$grant.id"}, success=204
    ),
    ("GET", PREFIX + "/entities"): Case(),
    ("GET", PREFIX + "/entities/{entity_id}"): Case(
        params={"entity_id": "$private.id"}
    ),
    ("GET", PREFIX + "/knowledge/search"): Case(query={"q": "knowledge", "k": 50}),
    ("POST", PREFIX + "/sessions"): Case(),
    ("GET", PREFIX + "/sessions"): Case(),
    ("PATCH", PREFIX + "/sessions/{session_id}"): Case(
        params={"session_id": "$campaign_session.id"},
        body={"status": "paused"},
        state="play",
    ),
    ("POST", PREFIX + "/sessions/{session_id}/events"): Case(
        params={"session_id": "$campaign_session.id"},
        body={"kind": "narration", "audience": "table", "body": {"text": "Welcome"}},
        state="play",
    ),
    ("GET", PREFIX + "/sessions/{session_id}/events"): Case(
        params={"session_id": "$campaign_session.id"},
    ),
    ("GET", PREFIX + "/sessions/{session_id}/journal"): Case(
        params={"session_id": "$campaign_session.id"},
    ),
    ("GET", PREFIX + "/journal"): Case(),
    ("POST", PREFIX + "/sessions/{session_id}/rolls"): Case(
        params={"session_id": "$campaign_session.id"},
        body={"formula": "2d6", "visibility": "table"},
        state="play",
        denied_writers=(),
    ),
    ("GET", PREFIX + "/sessions/{session_id}/initiative"): Case(
        params={"session_id": "$campaign_session.id"},
    ),
    ("PUT", PREFIX + "/sessions/{session_id}/initiative"): Case(
        params={"session_id": "$campaign_session.id"},
        body={
            "entries": [
                {"label": "Goblin", "initiative": 12},
                {"label": "Ogre", "initiative": 6, "hidden": True},
            ],
            "hidden_display": "omit",
        },
        state="play",
    ),
    ("POST", PREFIX + "/sessions/{session_id}/initiative/advance"): Case(
        params={"session_id": "$campaign_session.id"},
        body={"direction": "next"},
        state="play",
    ),
    ("DELETE", PREFIX + "/sessions/{session_id}/initiative"): Case(
        params={"session_id": "$campaign_session.id"},
        state="play",
    ),
    ("POST", PREFIX + "/handouts/uploads"): Case(
        files={"file": ("handout.png", PNG_BYTES, "application/octet-stream")},
        success=201,
        # Stores an object in S3, not a database row.
        read_only=True,
    ),
    ("GET", PREFIX + "/sessions/{session_id}/events/{event_id}/image"): Case(
        params={"session_id": "$campaign_session.id", "event_id": "$event_handout.id"},
        reads={"player_b": 404, "no_character": 404},
        binary=True,
    ),
    ("POST", PREFIX + "/invitations"): Case(body={"email": "$email.outsider"}),
    ("GET", PREFIX + "/invitations"): Case(),
    ("DELETE", PREFIX + "/invitations/{invitation_id}"): Case(
        params={"invitation_id": "$invitation.id"},
        success=204,
    ),
    ("POST", PREFIX + "/join-links"): Case(body={"email": "$email.invitee"}),
    ("GET", PREFIX + "/join-links"): Case(),
    ("DELETE", PREFIX + "/join-links/{link_id}"): Case(
        params={"link_id": "$join_link.id"}, success=204
    ),
}


@dataclass(frozen=True)
class Nested:
    """An ID inside a CASES request: a row to accept and rows to refuse."""

    own: str
    refused: tuple[str, ...]
    status: int = 404
    # Changes to the CASES request. None leaves a body field out.
    caller: str | None = None
    params: dict = field(default_factory=dict)
    body: dict = field(default_factory=dict)


# The matrix sends another campaign's ID in the path. A body, a query or an inner
# path segment can name such a row too, and the caller is then a real member. No
# grant limits the DM, so the DM is the caller unless the CASES request is a
# player's. "a.b" is a field inside a field or a list, "{a}" a path parameter.
NESTED_IDS = {
    ("POST", PREFIX + "/notes", "created_in_session"): Nested(
        "$campaign_session.id", ("$other_session.id",)
    ),
    ("POST", PREFIX + "/notes", "from_event_id"): Nested(
        "$event_handout.id", ("$event_foreign.id",)
    ),
    ("POST", PREFIX + "/notes", "links.entity_ids"): Nested(
        "$private.id", ("$foreign.id",), caller="dm", body={"kind": "dm"}
    ),
    ("PATCH", PREFIX + "/notes/{note_id}", "links.entity_ids"): Nested(
        "$private.id",
        ("$foreign.id",),
        caller="dm",
        params={"note_id": "$note_party.id"},
    ),
    ("POST", PREFIX + "/inventory", "owner"): Nested(
        "$character.id", ("$other_character.id",)
    ),
    ("POST", PREFIX + "/inventory", "entity_id"): Nested(
        "$private.id", ("$foreign.id",)
    ),
    ("POST", PREFIX + "/inventory", "source_event_id"): Nested(
        "$event_table.id", ("$event_foreign.id",)
    ),
    # The DM's filter finds no change, so the answer is an empty list.
    ("GET", PREFIX + "/inventory/changes", "item_id"): Nested(
        "$item_party.id", ("$item_foreign.id",), status=200
    ),
    ("PATCH", PREFIX + "/inventory/{item_id}", "entity_id"): Nested(
        "$private.id", ("$foreign.id",), caller="dm"
    ),
    ("POST", PREFIX + "/inventory/{item_id}/move", "owner"): Nested(
        "$character.id", ("$other_character.id",), caller="dm"
    ),
    ("PUT", PREFIX + "/members/{member_id}/character", "player_character_id"): Nested(
        "$character.id",
        ("$other_character.id",),
        params={"member_id": "$member.id"},
        body={"new": None},
    ),
    ("POST", PREFIX + "/grants/preview", "grants.entity_id"): Nested(
        "$private.id", ("$foreign.id",)
    ),
    ("POST", PREFIX + "/grants/preview", "grants.player_character_id"): Nested(
        "$character.id", ("$other_character.id",)
    ),
    ("POST", PREFIX + "/grants/bulk", "grants.entity_id"): Nested(
        "$private.id", ("$foreign.id",)
    ),
    ("POST", PREFIX + "/grants/bulk", "grants.player_character_id"): Nested(
        "$character.id", ("$other_character.id",)
    ),
    ("POST", PREFIX + "/grants/bulk", "granted_in_session"): Nested(
        "$campaign_session.id", ("$other_session.id",)
    ),
    ("GET", PREFIX + "/entities", "not_granted_to"): Nested(
        "$character.id", ("$other_character.id",)
    ),
    ("POST", PREFIX + "/sessions/{session_id}/utterances", "speaker_member_id"): Nested(
        "$member_player_a.id", ("$member_other_player.id",), status=403
    ),
    ("POST", PREFIX + "/sessions/{session_id}/utterances", "audience.pc_ids"): Nested(
        "$character_a.id",
        ("$other_character.id",),
        status=422,
        body={"audience": {"kind": "pcs"}},
    ),
    ("POST", PREFIX + "/sessions/{session_id}/events", "audience_pc_ids"): Nested(
        "$character.id",
        ("$other_character.id",),
        status=422,
        body={"audience": "pcs"},
    ),
    ("POST", PREFIX + "/sessions/{session_id}/events", "body.speaker_key"): Nested(
        "$private.id", ("$foreign.id",)
    ),
    ("POST", PREFIX + "/sessions/{session_id}/events", "body.entity_id"): Nested(
        "$private.id",
        ("$foreign.id",),
        status=422,
        body={"kind": "handout", "body": {"title": "Map", "markdown": "North"}},
    ),
    ("GET", PREFIX + "/sessions/{session_id}/events/{event_id}/image", "{event_id}"): (
        Nested("$event_handout.id", ("$event_foreign_handout.id",))
    ),
    (
        "PUT",
        PREFIX + "/sessions/{session_id}/initiative",
        "entries.player_character_id",
    ): Nested("$character.id", ("$other_character.id",), status=422),
    **{
        (method, PREFIX + VERSION + action, "{sheet_version_id}"): Nested(
            "$sheet.id", ("$other_character_sheet2.id", "$character_a_sheet2.id")
        )
        for method, action in (
            ("PATCH", ""),
            ("POST", "/submit"),
            ("POST", "/approve"),
            ("POST", "/return"),
        )
    },
}

# IDs that a route accepts from any campaign, each with the reason.
UNSCOPED_IDS = {
    # Every campaign can link every book adventure.
    ("PUT", PREFIX + "/adventure", "adventure_id"),
    # Notes store these and no route reads an event from them.
    ("POST", PREFIX + "/notes", "links.event_ids"),
    ("PATCH", PREFIX + "/notes/{note_id}", "links.event_ids"),
    # The preview shares the grant request's model and ignores the session.
    ("POST", PREFIX + "/grants/preview", "granted_in_session"),
}

# These endpoints intentionally sit outside the campaign ACL namespace. The
# token is authority for minimal invitation metadata and enrollment; redeem
# additionally requires the bound verified account. Enumerate them exactly so
# adding another capability endpoint cannot silently escape this inventory.
CAPABILITY_CASES = {
    ("POST", "/api/grimoire/join-links/inspect"): "bearer metadata",
    ("POST", "/api/grimoire/join-links/enroll"): "bearer enrollment",
    ("POST", "/api/grimoire/join-links/redeem"): "bearer plus verified recipient",
}


@pytest.fixture
def harness(tmp_path, monkeypatch):
    monkeypatch.setenv("GRIMOIRE_TRANSCRIPT_ENABLED", "true")
    monkeypatch.delenv("GRIMOIRE_INVITATION_ENROLLMENT_ENABLED", raising=False)
    with sqlite_harness(tmp_path / "inventory.db") as h:
        monkeypatch.setattr(search, "knn_embeddings", fake_knn)
        s3 = seed_handouts(h)
        monkeypatch.setattr(images, "storage", lambda: s3)
        links = []
        for key, campaign, owner, recipient in (
            ("join_link", "campaign", "dm", "outsider"),
            ("other_join_link", "other", "other_campaign", "invitee"),
        ):
            token = secrets.token_urlsafe(32)
            row = CampaignJoinLink(
                id=h.token(f"{key}.id", (owner,), identifier=True),
                campaign_id=h.rows[campaign].id,
                recipient_id=h.rows[f"user_{recipient}"].id,
                invitee_email=h.emails[recipient],
                issued_by_id=h.rows[f"user_{owner}"].id,
                token_digest=hashlib.sha256(token.encode()).hexdigest(),
                expires_at=datetime.now(timezone.utc) + timedelta(hours=1),
                enrollment_allowed=False,
                enrollment_username=f"grimoire-{key}",
            )
            h.rows[key] = row
            links.append(row)
        h.rows["event_foreign_handout"] = SessionEvent(
            campaign_id=h.rows["other"].id,
            session_id=h.rows["other_session"].id,
            seq=2,
            kind="handout",
            author_member_id=h.rows["member_other_campaign"].id,
            audience="table",
            body={
                "title": "Elsewhere",
                "markdown": "",
                "image": h.rows["event_handout"].body["image"],
            },
        )
        # The other campaign grants its own entity, so no route may take a grant
        # as proof that a row belongs to the campaign that asks.
        grant = KnowledgeGrant(
            campaign_id=h.rows["other"].id,
            entity_id=h.rows["foreign"].id,
            player_character_id=h.rows["other_character"].id,
            grant_scope="full",
        )
        h.session.add_all([*links, h.rows["event_foreign_handout"], grant])
        h.session.commit()
        yield h


CAMPAIGN_SHAPE = re.compile(r"^/api/grimoire/campaigns/\{[^}/]+\}(/|$)")
CAPABILITY_SHAPE = re.compile(r"^/api/grimoire/join-links(/|$)")


def campaign_routes(app):
    routes = set()
    for context in iter_route_contexts(app.routes):
        if not CAMPAIGN_SHAPE.match(context.path):
            continue
        assert isinstance(context.original_route, APIRoute), (
            "Uncovered non-APIRoute under campaign prefix: "
            f"{type(context.original_route).__name__} {context.path}"
        )
        for method in context.methods:
            routes.add((method, context.path))
    return routes


def assert_inventory(app):
    enumerated = campaign_routes(app)
    assert enumerated == set(CASES), (
        f"Missing CASES: {sorted(enumerated - set(CASES))}; "
        f"stale CASES: {sorted(set(CASES) - enumerated)}"
    )
    assert len(enumerated) == 67  # Campaign routes, including eight transcript routes.
    capability_routes = set()
    for context in iter_route_contexts(app.routes):
        if not CAPABILITY_SHAPE.match(context.path):
            continue
        assert isinstance(context.original_route, APIRoute), (
            "Uncovered non-APIRoute under join-link prefix: "
            f"{type(context.original_route).__name__} {context.path}"
        )
        capability_routes.update((method, context.path) for method in context.methods)
    assert capability_routes == set(CAPABILITY_CASES), (
        f"Missing capability CASES: {sorted(capability_routes - set(CAPABILITY_CASES))}; "
        f"stale capability CASES: {sorted(set(CAPABILITY_CASES) - capability_routes)}"
    )


# "request_id" is the caller's own retry token. A field needs one of these names
# to be found, so give a new ID field one of them.
ID_FIELD = re.compile(r"(^|_|\.)(?<!request_)(ids?|session|to|owner)$")


def nested_ids(app):
    """Each body, query and inner path field of a campaign route that names a row.

    The API document is the source, so this cannot see a free-form event body, a
    body without field names, a header, a cookie or an undocumented route."""
    document = app.openapi()

    def fields(schema, prefix="", seen=()):
        if "$ref" in schema:
            name = schema["$ref"].rsplit("/", 1)[1]
            if name in seen:
                return
            seen = (*seen, name)
            schema = document["components"]["schemas"][name]
        parts = [
            part for key in ("anyOf", "oneOf", "allOf") for part in schema.get(key, ())
        ]
        parts += schema.get("prefixItems", ())
        for key in ("items", "additionalProperties"):
            if isinstance(schema.get(key), dict):
                parts.append(schema[key])
        for part in parts:
            yield from fields(part, prefix, seen)
        for name, part in schema.get("properties", {}).items():
            yield prefix + name
            yield from fields(part, f"{prefix}{name}.", seen)

    found = set()
    for path, operations in document["paths"].items():
        if not CAMPAIGN_SHAPE.match(path):
            continue
        inner = ["{%s}" % name for name in re.findall(r"\{(\w+)\}", path)[2:]]
        for method, operation in operations.items():
            names = [
                item["name"]
                for item in operation.get("parameters", ())
                if item["in"] == "query"
            ]
            for content in operation.get("requestBody", {}).get("content", {}).values():
                names += fields(content["schema"])
            found |= {
                (method.upper(), path, name)
                for name in (*inner, *filter(ID_FIELD.search, names))
            }
    return found


def test_route_inventory(harness):
    assert_inventory(harness.app())


def test_nested_id_inventory(harness):
    found = nested_ids(harness.app())
    # An event body is free-form, so the document does not list its fields.
    listed = {key for key in NESTED_IDS if not key[2].startswith("body.")}
    listed |= UNSCOPED_IDS
    assert found == listed, (
        f"Missing NESTED_IDS: {sorted(found - listed)}; "
        f"stale NESTED_IDS: {sorted(listed - found)}"
    )


def test_campaign_app_matches_the_plan():
    """The campaign app registers the plan's list, no more and no less."""
    root = Path(__file__).resolve().parents[2]
    if "TEST_SRCDIR" in os.environ:
        root = (
            Path(os.environ["TEST_SRCDIR"])
            / os.environ["TEST_WORKSPACE"]
            / "projects/grimoire"
        )
    plan = (root / "ARCHITECTURE.md").read_text()
    heading = "### Live campaign and operator API under `/api/grimoire`"
    section = plan.split(heading, 1)[1]
    expected = set()
    for entry in section.split("```text\n", 1)[1].split("```", 1)[0].splitlines():
        methods, path = entry.rsplit(" ", 1)
        expected.update((method, path) for method in methods.split(", "))
    actual = {
        (method, context.path.removeprefix("/api/grimoire"))
        for context in iter_route_contexts(campaign_app.routes)
        for method in context.methods
        # The join landing under /join is checked in join_landing_test.
        if context.path.startswith("/api/grimoire")
    }
    assert actual == expected


def _multipart(size: int) -> dict:
    return {"files": {"file": ("handout", b"x" * size, "image/png")}}


def _json_body(size: int) -> dict:
    return {
        "content": b'"' + b"x" * (size - 2) + b'"',
        "headers": {"content-type": "application/json"},
    }


@pytest.mark.parametrize("chunked", (False, True))
def test_the_campaign_app_refuses_an_oversized_body(chunked):
    """The 413 must come first: no identity is sent and there is no database."""
    routes = [route for route, case in CASES.items() if case.body is not None]
    routes += CAPABILITY_CASES
    assert len(routes) > 20
    upload = PREFIX + "/handouts/uploads"
    requests = [
        *((method, path, _json_body(1024 * 1024 + 1)) for method, path in routes),
        ("POST", upload, _multipart(MAX_UPLOAD_BYTES + 64 * 1024)),
    ]
    with TestClient(campaign_app) as client:
        for method, path, body in requests:
            request = client.build_request(
                method, re.sub(r"{[^}]+}", "1", path), **body
            )
            if chunked:
                content = request.read()
                request = client.build_request(
                    method,
                    request.url,
                    content=iter([content[:1000], content[1000:]]),
                    headers={"content-type": request.headers["content-type"]},
                )
                assert "content-length" not in request.headers
            assert client.send(request).status_code == 413, f"{method} {path}"


def test_the_campaign_app_reads_a_body_at_the_limit():
    """An accepted size reaches the identity check, which refuses the caller."""
    with TestClient(campaign_app) as client:
        for path, body in (
            (PREFIX + "/notes", _json_body(1024 * 1024)),
            (PREFIX + "/handouts/uploads", _multipart(MAX_UPLOAD_BYTES)),
        ):
            url = path.replace("{campaign_id}", "1")
            assert client.post(url, **body).status_code in (401, 403), path


def test_retired_private_routes_absent_and_supported_neighbors_remain():
    app = FastAPI()
    register(app)
    registered = {
        (method, context.path)
        for context in iter_route_contexts(app.routes)
        for method in context.methods
    }
    openapi = {
        (method.upper(), path)
        for path, operations in app.openapi()["paths"].items()
        for method in operations
    }
    removed = {
        ("PATCH", PREFIX + "/settings"),
        ("POST", PREFIX + "/bootstrap-dm"),
        ("POST", PREFIX + "/members"),
        ("POST", PREFIX + "/grants"),
        ("GET", PREFIX + "/entities/{entity_id}/relationships"),
        ("GET", PREFIX + "/entities/{entity_id}/mentions"),
        ("PATCH", "/api/grimoire/books/{book_id}"),
        ("GET", "/api/grimoire/books/{book_id}/chunks"),
        ("GET", PREFIX + "/search"),
        ("GET", PREFIX + "/facts"),
        ("GET", PREFIX + "/sessions/current"),
        ("POST", PREFIX + "/sessions/{session_id}/events/{event_id}/retract"),
    }
    assert len(removed) == 12
    assert not removed & registered
    assert not removed & openapi
    retained = {
        ("POST", "/api/grimoire/alias-candidates/scan"),
        ("GET", "/api/grimoire/alias-candidates"),
        *{
            ("POST", f"/api/grimoire/alias-candidates/{{candidate_id}}/{action}")
            for action in ("approve", "reject", "reopen", "execute")
        },
        ("GET", PREFIX + "/members"),
        ("PUT", PREFIX + "/members/{member_id}/character"),
        ("POST", PREFIX + "/invitations"),
        ("POST", PREFIX + "/join-links"),
        ("POST", PREFIX + "/grants/bulk"),
        ("POST", PREFIX + "/grants/preview"),
        ("PATCH", PREFIX + "/grants/{grant_id}"),
        ("DELETE", PREFIX + "/grants/{grant_id}"),
        ("GET", PREFIX + "/entities/{entity_id}"),
        ("GET", PREFIX + "/knowledge/search"),
        ("POST", PREFIX + "/facts/{fact_id}/dispute"),
        ("GET", PREFIX + "/sessions"),
        ("PATCH", PREFIX + "/sessions/{session_id}"),
        ("POST", PREFIX + "/sessions/{session_id}/events"),
        ("GET", PREFIX + "/sessions/{session_id}/transcript"),
        ("GET", "/api/grimoire/books/{book_id}/sections"),
        ("GET", "/api/grimoire/books/{book_id}/read"),
        ("GET", "/api/grimoire/chunks/{chunk_id}"),
        ("GET", "/api/grimoire/chunks/{chunk_id}/image"),
    }
    assert retained <= registered
    assert retained <= openapi
    public = FastAPI()
    public.include_router(public_router)
    public_paths = public.openapi()["paths"]
    for path in (
        "/api/grimoire/search",
        "/api/grimoire/entities/{entity_id}/relationships",
        "/api/grimoire/entities/{entity_id}/mentions",
    ):
        assert "get" in public_paths[path]


def test_campaign_routes_match_renamed_path_param():
    from fastapi import APIRouter, FastAPI

    probed = APIRouter(prefix="/api/grimoire")

    @probed.get("/campaigns/{cid}/notes")
    def notes(cid: str):
        return {"cid": cid}

    app = FastAPI()
    app.include_router(probed)
    assert ("GET", "/api/grimoire/campaigns/{cid}/notes") in campaign_routes(app)


def resolve(h, value):
    if isinstance(value, list):
        return [resolve(h, item) for item in value]
    if isinstance(value, dict):
        return {key: resolve(h, item) for key, item in value.items()}
    if isinstance(value, str) and value.startswith("$"):
        key, attribute = value[1:].split(".")
        return (
            h.emails[attribute] if key == "email" else getattr(h.rows[key], attribute)
        )
    return value


def call(client, h, method, path, case, viewer, *, params=None, query=None):
    values = {"campaign_id": h.rows["campaign"].id, **resolve(h, case.params)}
    values.update(params or {})
    headers = h.headers(viewer)
    if method != "GET" and path.startswith(PREFIX + CHARACTER):
        headers["X-Grimoire-Expected-User-Id"] = h.rows[f"user_{viewer}"].id
    response = client.request(
        method,
        path.format(**values),
        headers=headers,
        params=resolve(h, case.query if query is None else query),
        json=resolve(h, case.body),
        files=case.files,
    )
    h.assert_no_leak(response, viewer)
    return response


@pytest.mark.parametrize(
    "method,path",
    [
        (method, path)
        for method, path in CASES
        if method != "GET" and path.startswith(PREFIX + CHARACTER)
    ],
)
def test_sheet_writes_require_the_editors_account(harness, method, path):
    h = harness
    case = CASES[method, path]
    h.prepare(case.state)
    before = h.snapshot()
    url = path.format(campaign_id=h.rows["campaign"].id, **resolve(h, case.params))
    wrong_account = {"X-Grimoire-Expected-User-Id": h.rows["user_player_a"].id}
    with TestClient(h.app()) as client:
        for extra, status in (({}, 422), (wrong_account, 409)):
            response = client.request(
                method, url, headers={**h.headers(case.caller), **extra}, json=case.body
            )
            assert response.status_code == status, response.text
            h.assert_no_leak(response, case.caller)
            assert h.snapshot() == before
        assert call(client, h, method, path, case, case.caller).is_success


@pytest.mark.parametrize("method,path", CASES, ids=[f"{m} {p}" for m, p in CASES])
def test_campaign_route_matrix(harness, method, path):
    h = harness
    case = CASES[method, path]
    h.prepare(case.state)
    before = h.snapshot()
    with TestClient(h.app()) as client:
        for viewer in ("outsider", "other_campaign"):
            response = call(client, h, method, path, case, viewer)
            assert response.status_code in (403, 404), response.text
            assert h.snapshot() == before, f"{viewer} mutated {method} {path}"
        if case.params:
            response = call(
                client,
                h,
                method,
                path,
                case,
                "other_campaign",
                params={"campaign_id": h.rows["other"].id},
            )
            assert response.status_code in (403, 404), response.text
            assert h.snapshot() == before, f"cross-campaign mutation: {method} {path}"

        if method != "GET":
            denied_viewers = {*case.denied_writers, *case.denials}
            for viewer in sorted(denied_viewers):
                if viewer == case.caller:
                    continue
                response = call(client, h, method, path, case, viewer)
                expected = (
                    (case.denials[viewer],) if viewer in case.denials else (403, 404)
                )
                assert response.status_code in expected, response.text
                assert h.snapshot() == before, f"{viewer} mutated {method} {path}"

        if method == "GET":
            variants = [(None, None, None)]
            if "player_character_id" in case.params:
                variants = [
                    (
                        {"player_character_id": h.rows[key].id},
                        None,
                        key == "character_a",
                    )
                    for key in ("character_a", "character", "other_character")
                ]
            elif "entity_id" in case.params:
                variants = [
                    ({"entity_id": h.rows[key].id}, None, key in ("a_only", "partial"))
                    for key in (
                        "private",
                        "a_only",
                        "b_only",
                        "partial",
                        "name_only",
                        "foreign",
                    )
                ]
            elif path.endswith(("/entities", "/search")):
                variants += [
                    (None, {"q": h.rows[key].name}, None)
                    for key in (
                        "private",
                        "a_only",
                        "b_only",
                        "partial",
                        "name_only",
                        "foreign",
                    )
                ]
            for viewer in (
                "player_a",
                "player_b",
                "no_character",
                "outsider",
                "other_campaign",
            ):
                for params, query, visible_to_a in variants:
                    response = call(
                        client,
                        h,
                        method,
                        path,
                        case,
                        viewer,
                        params=params,
                        query=query,
                    )
                    if viewer in case.reads:
                        assert response.status_code == case.reads[viewer], response.text
                    elif viewer == "player_a" and visible_to_a is not None:
                        expected = 200 if visible_to_a else 404
                        assert response.status_code == expected, response.text
                    elif viewer in ("outsider", "other_campaign"):
                        assert response.status_code == 404, response.text
                    elif path.endswith(
                        ("/members", "/grants", "/invitations", "/join-links")
                    ):
                        assert response.status_code == 403, response.text
                    elif "note_id" in case.params and viewer == "no_character":
                        assert response.status_code == 404, response.text
                    elif params is not None:
                        if viewer == "no_character":
                            assert response.status_code == 404, response.text
                        elif "player_character_id" in params:
                            expected = (
                                200
                                if params["player_character_id"]
                                == h.rows["character"].id
                                else 404
                            )
                            assert response.status_code == expected, response.text
                        else:
                            expected = (
                                200
                                if params["entity_id"] == h.rows["b_only"].id
                                else 404
                            )
                            assert response.status_code == expected, response.text
                    else:
                        assert response.status_code == 200, response.text
                    assert h.snapshot() == before

        # Same request and resource ids: every denial above has a real success.
        response = call(client, h, method, path, case, case.caller)
        assert response.status_code == case.success, response.text
        if method == "GET" and case.binary:
            assert response.content, f"vacuous positive control: {path}"
        elif method == "GET":
            assert response.json(), f"vacuous positive control: {path}"
        elif case.read_only:
            assert h.snapshot() == before
        else:
            assert h.snapshot() != before, f"success did not mutate {method} {path}"


def with_rows(case, method, nested, name, *rows):
    """The CASES request with the field ``name`` set to the last of ``rows``.

    A list gets all of them, because one valid entry must not admit the others."""
    params = {**case.params, **nested.params}
    if name.startswith("{"):
        return replace(case, params={**params, name[1:-1]: rows[-1]})
    if method == "GET":
        return replace(case, params=params, query={**case.query, name: rows[-1]})
    body = copy.deepcopy({**case.body, **nested.body})
    body = {key: value for key, value in body.items() if value is not None}
    *outer, last = name.split(".")
    target = body
    for step in outer:
        if isinstance(target.get(step), list):
            target[step] = [{**target[step][0], last: row} for row in rows]
            return replace(case, params=params, body=body)
        target = target.setdefault(step, {})
    target[last] = list(rows) if last.endswith("ids") else rows[-1]
    return replace(case, params=params, body=body)


@pytest.mark.parametrize(
    "method,path,name", NESTED_IDS, ids=[" ".join(key) for key in NESTED_IDS]
)
def test_campaign_routes_refuse_a_nested_foreign_id(harness, method, path, name):
    h = harness
    nested = NESTED_IDS[method, path, name]
    case = CASES[method, path]
    caller = nested.caller or case.caller
    h.prepare(case.state)
    before = h.snapshot()

    def send(client, *rows):
        request = with_rows(case, method, nested, name, *rows)
        return call(client, h, method, path, request, caller)

    with TestClient(h.app()) as client:
        # A row of another campaign must look like a row that does not exist.
        missing = send(client, nested.own, str(uuid4()))
        for row in nested.refused:
            response = send(client, nested.own, row)
            assert response.status_code == nested.status, f"{row}: {response.text}"
            assert response.text == missing.text, row
            assert nested.status != 200 or response.json() == [], row
            assert h.snapshot() == before, f"{row} mutated {method} {path}"
        # Only the ID differs, so the refusals are about the row and nothing else.
        response = send(client, nested.own)
        assert response.is_success, response.text
        if method == "GET" and not case.binary:
            assert response.json(), f"vacuous positive control: {path}"


def test_chunk_entities_stay_in_the_campaign_that_asks(harness):
    """A book page is shared, but the private entities found on it are not."""
    h = harness
    keys = ("private", "a_only", "b_only", "partial", "name_only", "foreign")
    seen = {}
    with TestClient(h.app()) as client:
        for viewer in ROLES:
            campaign = "other" if viewer == "other_campaign" else "campaign"
            for key in keys:
                response = client.get(
                    f"/api/grimoire/chunks/{h.rows[f'chunk_{key}'].id}",
                    params={"campaign": h.rows[campaign].id},
                    headers=h.headers(viewer),
                )
                h.assert_no_leak(response, viewer)
                if viewer == "outsider":
                    assert response.status_code == 404, response.text
                    continue
                assert response.status_code == 200, response.text
                if response.json()["entities"]:
                    seen.setdefault(viewer, set()).add(key)
    assert seen == {
        "dm": {"private", "a_only", "b_only", "partial", "name_only"},
        "player_a": {"a_only", "partial", "name_only"},
        "player_b": {"b_only"},
        "other_campaign": {"foreign"},
    }


def test_chunk_entities_need_a_member_of_the_named_campaign(harness):
    """The DM of another campaign must not read this one's list of a page."""
    h = harness
    with TestClient(h.app()) as client:
        response = client.get(
            f"/api/grimoire/chunks/{h.rows['chunk_private'].id}",
            params={"campaign": h.rows["campaign"].id},
            headers=h.headers("other_campaign"),
        )
    assert response.status_code == 404, response.text


def test_no_view_names_a_hidden_entity_of_a_narration(harness):
    """The DM can link any entity, so each view must filter what it names."""
    h = harness
    h.prepare("play")
    session = "/api/grimoire/campaigns/{}/sessions/{}".format(
        h.rows["campaign"].id, h.rows["campaign_session"].id
    )
    entities = [h.rows["foreign"].id, h.rows["private"].id]
    event = {
        "kind": "narration",
        "audience": "table",
        "body": {"text": "They meet.", "entity_ids": entities},
    }
    with TestClient(h.app()) as client:
        headers = h.headers("dm")
        posted = client.post(f"{session}/events", headers=headers, json=event)
        assert posted.status_code == 200, posted.text
        journal = client.get(f"{session}/journal", headers=headers)
        feed = client.get(f"{session}/events", headers=headers)
        for viewer in ("player_a", "player_b", "no_character"):
            for view in ("journal", "events"):
                answer = client.get(f"{session}/{view}", headers=h.headers(viewer))
                assert answer.status_code == 200, answer.text
                h.assert_no_leak(answer, viewer)
            assert answer.json()[-1]["body"]["text"] == "They meet."
    assert h.rows["private"].name in journal.text
    assert h.rows["foreign"].name not in journal.text
    assert feed.json()[-1]["body"]["entity_ids"] == entities


@pytest.mark.parametrize("kind", ("narration", "action", "system", "turn", "reveal"))
def test_the_feed_gives_a_player_all_but_the_linked_entities(harness, kind):
    h = harness
    h.prepare("play")
    events = "/api/grimoire/campaigns/{}/sessions/{}/events".format(
        h.rows["campaign"].id, h.rows["campaign_session"].id
    )
    body = {
        "text": "You alone see it.",
        "reply_to": "an-event",
        "resolved": True,
        "speaker_key": "narrator",
    }
    event = {
        "kind": kind,
        "audience": "pcs",
        "audience_pc_ids": [h.rows["character_a"].id],
        "body": {**body, "entity_ids": [h.rows["private"].id]},
    }
    with TestClient(h.app()) as client:
        posted = client.post(events, headers=h.headers("dm"), json=event)
        assert posted.status_code == 200, posted.text
        feed = client.get(events, headers=h.headers("player_a"))
    h.assert_no_leak(feed, "player_a")
    assert set(feed.json()[-1]["body"]) == set(body)


@pytest.mark.parametrize("shape", ("plain", "lowercase", "nested"))
def test_scanner_rejects_foreign_canary(harness, shape):
    token = harness.rows["private"].name
    request = httpx.Request("GET", "https://test/api/grimoire/campaigns/test/entities")
    response = (
        httpx.Response(200, request=request, json={"deep": [{"secret": token}]})
        if shape == "nested"
        else httpx.Response(
            200, request=request, text=token.lower() if shape == "lowercase" else token
        )
    )
    with pytest.raises(AssertionError, match=token) as failure:
        harness.assert_no_leak(response, "player_a")
    assert str(request.url) in str(failure.value)
    harness.assert_no_leak(response, "dm")


def test_scanner_clean_body_and_audience_matrix(harness):
    request = httpx.Request("GET", "https://test/clean")
    for viewer in (*ROLES, "operator"):
        harness.assert_no_leak(
            httpx.Response(200, request=request, json={"ok": True}), viewer
        )
        for token, (allowed, _) in harness.canaries.items():
            response = httpx.Response(
                403, request=request, json={"nested": [token.lower()]}
            )
            if viewer in allowed:
                harness.assert_no_leak(response, viewer)
            else:
                with pytest.raises(AssertionError, match=token):
                    harness.assert_no_leak(response, viewer)


def test_transcript_canaries_reach_only_their_real_feed_audiences(harness):
    h = harness
    h.prepare("play")
    path = PREFIX + "/sessions/{session_id}/events"
    with TestClient(h.app()) as client:
        for viewer in ROLES:
            response = call(client, h, "GET", path, CASES["GET", path], viewer)
            if viewer in ("outsider", "other_campaign"):
                assert response.status_code == 404
                continue
            assert response.status_code == 200, response.text
            assert h.rows["utterance_table"].body["text"] in response.text
            whisper = h.rows["utterance_whisper"].body["text"]
            assert (whisper in response.text) is (viewer in ("dm", "player_a"))


def test_canaries_are_seeded_and_wire_safe(harness):
    tokens = list(harness.canaries)
    assert len(tokens) == 271  # Main plus eleven transcript canaries.
    embeddings = [
        row for key, row in harness.rows.items() if key.startswith("embedding_")
    ]
    assert len(embeddings) == 35
    assert all(row.dim == 1024 and len(row.vector) == 1024 for row in embeddings)
    storage = str(harness.snapshot()).casefold()
    for token in tokens:
        assert re.fullmatch(r"[A-Z0-9-]+", token)
        assert token.casefold() in storage, harness.canaries[token]
        assert all(token not in other for other in tokens if other != token)


def test_inventory_guard_names_new_and_stale_routes(harness, monkeypatch):
    app = harness.app()

    def unreviewed():
        return {}

    app.add_api_route(PREFIX + "/unreviewed", unreviewed, methods=["GET"])
    with pytest.raises(AssertionError, match="Missing CASES.*unreviewed"):
        assert_inventory(app)
    app = harness.app()
    monkeypatch.setitem(CASES, ("GET", PREFIX + "/stale"), Case())
    with pytest.raises(AssertionError, match="stale CASES.*stale"):
        assert_inventory(app)


def test_capability_inventory_guard_names_new_and_stale_routes(harness, monkeypatch):
    app = harness.app()

    def unreviewed():
        return {}

    app.add_api_route(
        "/api/grimoire/join-links/unreviewed", unreviewed, methods=["POST"]
    )
    with pytest.raises(AssertionError, match="Missing capability CASES.*unreviewed"):
        assert_inventory(app)
    app = harness.app()
    monkeypatch.setitem(
        CAPABILITY_CASES, ("POST", "/api/grimoire/join-links/stale"), "unreviewed"
    )
    with pytest.raises(AssertionError, match="stale capability CASES.*stale"):
        assert_inventory(app)


@pytest.mark.parametrize("method,path", CAPABILITY_CASES)
def test_capability_routes_reject_unknown_token_without_disclosing_campaigns(
    harness, method, path
):
    before = harness.snapshot()
    with TestClient(harness.app()) as client:
        for viewer in ROLES:
            response = client.request(
                method,
                path,
                headers=harness.headers(viewer),
                json={"token": secrets.token_urlsafe(32)},
            )
            harness.assert_no_leak(response, viewer)
            assert response.status_code in (403, 404), response.text
            assert harness.snapshot() == before


def test_capability_routes_have_explicit_positive_controls(harness, monkeypatch):
    h = harness
    campaign_id = h.rows["campaign"].id
    with TestClient(h.app()) as client:
        issued = client.post(
            f"/api/grimoire/campaigns/{campaign_id}/join-links",
            headers=h.headers("dm"),
            json={"email": h.emails["invitee"]},
        )
        assert issued.status_code == 200, issued.text
        token = issued.json()["token"]
        before = h.snapshot()
        metadata = client.post(
            "/api/grimoire/join-links/inspect", json={"token": token}
        )
        assert metadata.status_code == 200, metadata.text
        # A valid bearer deliberately grants only this minimal projection,
        # even before login. It never grants entities, roster, or other links.
        assert set(metadata.json()) == {
            "id",
            "campaign_id",
            "campaign_name",
            "invitee_email",
            "expires_at",
            "status",
            "enrollment_cleanup_pending",
            "can_enroll",
        }
        assert metadata.json()["campaign_id"] == campaign_id
        assert metadata.json()["invitee_email"] == h.emails["invitee"]
        h.assert_no_leak(metadata, "dm")
        assert token not in metadata.text
        assert h.snapshot() == before
        joined = client.post(
            "/api/grimoire/join-links/redeem",
            headers=h.headers("invitee"),
            json={"token": token},
        )
        assert joined.status_code == 200, joined.text
        assert joined.json() == {"campaign_id": campaign_id, "status": "accepted"}
        assert h.snapshot() != before

        # The provider boundary is mocked; this test performs no enrollment
        # outside the local fixture, and exercises a genuinely allowed POST.
        provider_id = str(uuid4())

        class LocalProvider:
            def create(self, **kwargs):
                assert kwargs["email"] == "new-recipient@example.test"
                return provider_id

            def enrollment_url(self, invitation_id):
                assert invitation_id == provider_id
                return "https://auth.example/test-enrollment"

        monkeypatch.setattr(join_links, "InvitationProvider", LocalProvider)
        monkeypatch.setenv("GRIMOIRE_INVITATION_ENROLLMENT_ENABLED", "true")
        row = h.rows["join_link"]
        enrollment_token = secrets.token_urlsafe(32)
        row.token_digest = hashlib.sha256(enrollment_token.encode()).hexdigest()
        row.invitee_email = "new-recipient@example.test"
        row.recipient_id = None
        row.enrollment_allowed = True
        h.session.commit()
        before = h.snapshot()
        enrollment = client.post(
            "/api/grimoire/join-links/enroll", json={"token": enrollment_token}
        )
        assert enrollment.status_code == 200, enrollment.text
        assert enrollment.json() == {
            "enrollment_url": "https://auth.example/test-enrollment"
        }
        assert h.snapshot() != before
        assert row.enrollment_id == provider_id
        assert row.status == "pending"


def test_handout_is_audience_scoped_in_search_events_and_image(harness):
    """The handout aimed at one PC is real in search for that PC, and only there."""
    h = harness
    title = h.rows["event_handout"].body["title"]
    retracted_title = h.rows["event_handout_retracted"].body["title"]
    embedding = h.rows["embedding_event_handout"]
    assert len(embedding.vector) == 1024 and embedding.embeddable_kind == "event"
    base = PREFIX.format(campaign_id=h.rows["campaign"].id)
    session_base = f"{base}/sessions/{h.rows['campaign_session'].id}"
    image = f"{session_base}/events/{h.rows['event_handout'].id}/image"
    with TestClient(h.app()) as client:

        def get(path, viewer, **query):
            response = client.get(path, headers=h.headers(viewer), params=query)
            h.assert_no_leak(response, viewer)
            return response

        # Positive control: the recipient's search returns the handout, so the
        # absence below is the audience filter at work and not an empty index.
        found = get(f"{base}/knowledge/search", "player_a", q="knowledge", k=50)
        assert found.status_code == 200, found.text
        assert title in found.text
        assert retracted_title not in found.text
        assert get(image, "player_a").status_code == 200
        for viewer in ("player_b", "no_character"):
            for path, query in (
                (f"{base}/knowledge/search", {"q": "knowledge", "k": 50}),
                (f"{session_base}/events", {}),
                (f"{session_base}/journal", {}),
                (f"{base}/journal", {}),
            ):
                response = get(path, viewer, **query)
                assert title not in response.text, (viewer, path)
            assert get(image, viewer).status_code == 404, viewer
