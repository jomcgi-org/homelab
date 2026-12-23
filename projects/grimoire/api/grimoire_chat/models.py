"""SQLModel definitions for the grimoire_chat schema.

Mirrors the hub migration ``20260706200000_grimoire_chat.sql`` at tag
``hub-final``. The restored factory database holds schema ``grimoire`` only, so
``grimoire_chat.schema.create_tables`` builds these tables from the models. The
models therefore carry the CHECK constraints, indexes and column defaults of
that migration, and SQLite-backed unit tests enforce the constraints too.

Private chat changes the session row: a session belongs to one campaign and one
Grimoire account (``campaign_id``, ``app_user_id``). The hub's anonymous
forensics columns (``ip_hash``, ``turnstile_outcome``, ``country``,
``user_agent_hash``) and the ``shared_snapshots`` table are gone with Turnstile
and the share and fork routes. ``response_cache`` gains ``scope``, because an
answer is cached for one caller only (see ``cache.py``).
"""

from __future__ import annotations

from datetime import datetime

from sqlalchemy import (
    JSON,
    BigInteger,
    CheckConstraint,
    Column,
    DateTime,
    ForeignKey,
    Index,
    Integer,
    String,
    func,
    text,
)
from sqlalchemy.dialects.postgresql import JSONB
from sqlmodel import Field, SQLModel

from grimoire.clock import utc_now as _utcnow

SCHEMA = "grimoire_chat"

# Postgres uses JSONB (matching the migration); SQLite-backed unit tests fall
# back to JSON so SQLModel.metadata.create_all() can build the table.
_JSONB = JSONB().with_variant(JSON(), "sqlite")
# BIGSERIAL as in the migration; SQLite autoincrements only INTEGER keys.
_BIGINT = BigInteger().with_variant(Integer(), "sqlite")


def _timestamp():
    return Field(
        default_factory=_utcnow,
        sa_column=Column(
            DateTime(timezone=True), nullable=False, server_default=func.now()
        ),
    )


def _default(value: str) -> dict:
    """The hub migration's column default; the service always sends a value."""
    return {"server_default": text(value)}


def _touched():
    return Field(
        default_factory=list,
        sa_column=Column(_JSONB, nullable=False, server_default=text("'[]'")),
    )


class ChatSession(SQLModel, table=True):
    """A private chat session of one account in one campaign. The row, not the
    client, is the budget authority."""

    __tablename__ = "sessions"
    __table_args__ = (
        CheckConstraint(
            "status IN ('active', 'expired', 'purged')",
            name="sessions_status_chk",
        ),
        CheckConstraint("turn_count >= 0", name="sessions_turn_count_nonneg_chk"),
        CheckConstraint("total_tokens >= 0", name="sessions_total_tokens_nonneg_chk"),
        Index("sessions_last_seen", "last_seen_at"),
        Index("sessions_owner", "campaign_id", "app_user_id"),
        {"schema": SCHEMA, "extend_existing": True},
    )

    # Opaque, client-unforgeable id (set server-side, never derived from input).
    id: str = Field(primary_key=True)
    # The campaign and the Grimoire account (grimoire.app_user.id) the session
    # belongs to. Every request re-checks the live membership, so no foreign
    # key ties the chat schema to a restored campaign row.
    campaign_id: str = Field(sa_column=Column(String, nullable=False))
    app_user_id: str = Field(sa_column=Column(String, nullable=False))
    created_at: datetime = _timestamp()
    last_seen_at: datetime = _timestamp()
    turn_count: int = Field(default=0, sa_column_kwargs=_default("0"))
    total_tokens: int = Field(default=0, sa_column_kwargs=_default("0"))
    status: str = Field(default="active", sa_column_kwargs=_default("'active'"))
    rolling_summary: str | None = Field(default=None)


class ChatMessage(SQLModel, table=True):
    """One transcript message. Server-authoritative: the browser never sends
    history, so this table is the sole record of the conversation."""

    __tablename__ = "messages"
    __table_args__ = (
        CheckConstraint(
            "role IN ('user', 'assistant', 'system')",
            name="messages_role_chk",
        ),
        CheckConstraint("tokens >= 0", name="messages_tokens_nonneg_chk"),
        Index("messages_session_time", "session_id", "created_at"),
        {"schema": SCHEMA, "extend_existing": True},
    )

    id: int | None = Field(
        default=None, sa_column=Column(_BIGINT, primary_key=True, autoincrement=True)
    )
    session_id: str = Field(
        sa_column=Column(
            String,
            ForeignKey(f"{SCHEMA}.sessions.id", ondelete="CASCADE"),
            nullable=False,
        )
    )
    role: str
    content: str
    tokens: int = Field(default=0, sa_column_kwargs=_default("0"))
    # The first entry holds the reader's grants and the note of an answer (see
    # sessions.append_message). The rest is the grounding of an assistant turn: the
    # corpus passages/entities it touched, as [{id, title}, ...], so a reload
    # renders the same GROUNDED IN chips the live turn showed.
    touched: list = _touched()
    created_at: datetime = _timestamp()


class ChatResponseCache(SQLModel, table=True):
    """A durable cache of grimoire-chat answers.

    A simple key/value row: ``cache_key`` is a hash of (normalized_message,
    prompt_version, scope, context fingerprint). The component parts are stored
    alongside for debuggability; ``touched`` is the node_touched grounding list
    replayed on a hit. ``notes_watermark`` keeps the hub column name; it holds
    the fingerprint of the retrieved context (see cache.py).
    """

    __tablename__ = "response_cache"
    __table_args__ = (
        CheckConstraint("hit_count >= 0", name="response_cache_hit_count_nonneg_chk"),
        Index("response_cache_scope", "scope"),
        {"schema": SCHEMA, "extend_existing": True},
    )

    cache_key: str = Field(primary_key=True)
    # "<campaign_id>:<app_user_id>": the one caller this answer may replay to.
    scope: str
    normalized_message: str
    prompt_version: str
    notes_watermark: str
    response_text: str
    touched: list = _touched()
    created_at: datetime = _timestamp()
    hit_count: int = Field(default=0, sa_column_kwargs=_default("0"))
