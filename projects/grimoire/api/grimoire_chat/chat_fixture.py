"""Two synthetic campaigns, their members and grants, for chat tests.

Campaign A has a DM, a player whose character holds full, partial and
name-only grants, a second player with no grants, and a player without a
character. Campaign B has its own DM and a private entity. ``outsider`` has an
account and no membership. Every private entity name shares the token
``zorvane``, so the lexical name match reaches all of them, and every hidden
field is a canary that must never reach a caller who may not read it.

The identity seam is ``get_principal``: it returns a verified human for the
``X-Test-Email`` header and the anonymous principal without it. The real
``require_signed_in``, ``get_authenticated_identity`` and membership checks run
unchanged.
"""

from __future__ import annotations

from collections.abc import Iterator
from contextlib import contextmanager
from dataclasses import dataclass, field

from auth.api import Authority, Principal, PrincipalKind, get_principal
from auth.principal import anonymous_principal
from fastapi import FastAPI, Request
from sqlmodel import Session

from grimoire.db import get_session
from grimoire.models import (
    AppUser,
    Book,
    Campaign,
    CampaignMember,
    Entity,
    EntityNpc,
    GameSession,
    KnowledgeChunk,
    KnowledgeGrant,
    PlayerCharacter,
)
from grimoire.sqlite_fixture import sqlite_session
from grimoire_chat import models as _chat_models  # noqa: F401  (registers tables)
from grimoire_chat.db import get_chat_session, get_turn_read_session

ROLES = ("dm", "player_a", "player_b", "no_character", "outsider", "other_dm")


@dataclass
class ChatWorld:
    session: Session
    emails: dict[str, str] = field(default_factory=dict)
    rows: dict = field(default_factory=dict)

    def headers(self, role: str) -> dict[str, str]:
        return {"X-Test-Email": self.emails[role]}

    def app(self, register) -> FastAPI:
        app = FastAPI()
        register(app)
        app.dependency_overrides[get_session] = lambda: self.session
        app.dependency_overrides[get_turn_read_session] = lambda: self.session
        app.dependency_overrides[get_chat_session] = lambda: self.session

        def principal(request: Request) -> Principal:
            email = request.headers.get("X-Test-Email")
            if email is None:
                return anonymous_principal()
            return Principal(
                subject=f"test:{email}",
                actor=(),
                scope=(),
                groups=(),
                email=email,
                kind=PrincipalKind.HUMAN,
                authority=Authority.STANDING,
            )

        app.dependency_overrides[get_principal] = principal
        return app


def build_world(session: Session) -> ChatWorld:
    world = ChatWorld(session)
    rows = world.rows
    for role in ROLES:
        email = f"{role.replace('_', '-')}@example.test"
        world.emails[role] = email
        rows[f"user_{role}"] = AppUser(email=email)
    session.add_all(rows.values())
    session.flush()

    for key, owner in (("campaign_a", "dm"), ("campaign_b", "other_dm")):
        rows[key] = Campaign(
            name=f"Campaign {key[-1].upper()}",
            owner_app_user_id=rows[f"user_{owner}"].id,
        )
    session.add_all([rows["campaign_a"], rows["campaign_b"]])
    session.flush()
    a, b = rows["campaign_a"].id, rows["campaign_b"].id

    rows["session_a"] = GameSession(campaign_id=a, status="ended")
    rows["session_b"] = GameSession(campaign_id=b, status="ended")
    rows["character_a"] = PlayerCharacter(campaign_id=a, character_name="Ilsa")
    rows["character_b"] = PlayerCharacter(campaign_id=a, character_name="Brannoc")
    session.add_all(
        [rows[k] for k in ("session_a", "session_b", "character_a", "character_b")]
    )
    session.flush()

    for role, campaign, member_role, character in (
        ("dm", a, "dm", None),
        ("player_a", a, "player", "character_a"),
        ("player_b", a, "player", "character_b"),
        ("no_character", a, "player", None),
        ("other_dm", b, "dm", None),
    ):
        rows[f"member_{role}"] = CampaignMember(
            campaign_id=campaign,
            app_user_id=rows[f"user_{role}"].id,
            role=member_role,
            player_character_id=rows[character].id if character else None,
        )
    session.add_all([rows[key] for key in rows if key.startswith("member_")])

    session.add(Book(id="synthetic-book", display_name="Synthetic Bestiary"))
    rows["chunk"] = KnowledgeChunk(
        book_id="synthetic-book",
        chunk_ref="c1",
        content="Zorvane lanterns burn with a cold, synthetic light.",
        section_path="Lanterns",
    )
    rows["global"] = Entity(entity_type="creature", name="Zorvane Moth")
    private = {
        "full_a": ("Zorvane Keeper", "session_a", "CANARY-FULL-A"),
        "partial_a": ("Zorvane Broker", "session_a", "CANARY-PARTIAL-A"),
        "name_only_a": ("Zorvane Shade", "session_a", "CANARY-NAME-ONLY-A"),
        "secret_b": ("Zorvane Warden", "session_b", "CANARY-SECRET-B"),
    }
    for key, (name, game_session, _canary) in private.items():
        rows[key] = Entity(
            entity_type="npc",
            name=name,
            is_global=False,
            source_type="homebrew",
            created_in_session=rows[game_session].id,
        )
    session.add_all([rows["chunk"], rows["global"], *(rows[k] for k in private)])
    session.flush()
    session.add_all(
        [
            EntityNpc(entity_id=rows[key].id, description=canary)
            for key, (_name, _game_session, canary) in private.items()
        ]
    )
    session.add_all(
        [
            KnowledgeGrant(
                campaign_id=a,
                entity_id=rows[key].id,
                player_character_id=rows["character_a"].id,
                grant_scope=scope,
                revealed_details=revealed,
            )
            for key, scope, revealed in (
                ("full_a", "full", None),
                ("partial_a", "partial", {"rumour": "trades in maps"}),
                ("name_only_a", "name_only", None),
            )
        ]
    )
    session.commit()
    return world


@contextmanager
def chat_world() -> Iterator[ChatWorld]:
    with sqlite_session() as session:
        yield build_world(session)
