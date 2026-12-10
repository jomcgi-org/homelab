"""Request identity facts, without resource authorization policy."""

from __future__ import annotations

import enum
import os
from dataclasses import dataclass

DEFAULT_OPERATOR_GROUPS: tuple[str, ...] = (
    "operators",
    "factory-operators",
    "authentik Admins",
)


def operator_groups() -> tuple[str, ...]:
    """Groups that grant operator authority; configurable via GRIMOIRE_OPERATOR_GROUPS."""
    raw = os.getenv("GRIMOIRE_OPERATOR_GROUPS", "")
    parsed = tuple(part.strip() for part in raw.split(",") if part.strip())
    return parsed or DEFAULT_OPERATOR_GROUPS


def is_operator(principal: Principal) -> bool:
    """True when ``principal`` belongs to any configured operator group."""
    return any(principal.has_group(group) for group in operator_groups())


class PrincipalKind(enum.StrEnum):
    """The class of identity represented by a principal."""

    HUMAN = "human"
    WORKLOAD = "workload"


class Authority(enum.StrEnum):
    """How the principal's authority was established."""

    STANDING = "standing"
    DELEGATED = "delegated"
    ANONYMOUS = "anonymous"


@dataclass(frozen=True, slots=True)
class Principal:
    """Verified identity and carried grants for one request."""

    subject: str
    actor: tuple[str, ...]
    scope: tuple[str, ...]
    groups: tuple[str, ...]
    email: str | None
    kind: PrincipalKind
    authority: Authority
    issuer: str = ""
    display_name: str | None = None
    email_verified: bool = False
    username: str | None = None
    user_type: str | None = None
    delegation_claim_present: bool = False

    def has_group(self, name: str) -> bool:
        return name in self.groups

    def has_scope(self, name: str) -> bool:
        return name in self.scope


def anonymous_principal() -> Principal:
    """Return the least-privilege principal used when no bearer token exists."""

    return Principal(
        subject="anonymous",
        actor=(),
        scope=(),
        groups=(),
        email=None,
        # Anonymous is an authority state, not a third identity kind.
        kind=PrincipalKind.HUMAN,
        authority=Authority.ANONYMOUS,
    )
