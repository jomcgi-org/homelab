"""Private platform account storage, independent of application membership."""

from datetime import datetime
from uuid import uuid4

from sqlalchemy import (
    CheckConstraint,
    Column,
    DateTime,
    ForeignKey,
    Index,
    String,
    UniqueConstraint,
    func,
    text,
)
from sqlalchemy.dialects.postgresql import UUID
from sqlmodel import Field, SQLModel

from auth.platform.clock import utc_now as now

SCHEMA = "platform_auth"
UUID_TYPE = UUID(as_uuid=False).with_variant(String(36), "sqlite")


def primary_key():
    return Field(
        default_factory=lambda: str(uuid4()),
        sa_column=Column(UUID_TYPE, primary_key=True),
    )


def user_key():
    return Field(
        sa_column=Column(UUID_TYPE, ForeignKey(f"{SCHEMA}.user.id"), nullable=False)
    )


def timestamp():
    return Field(
        default_factory=now,
        sa_column=Column(
            DateTime(timezone=True), nullable=False, server_default=func.now()
        ),
    )


def server_default(value):
    """The hub migration's column default; the service always sends a value."""
    return {"server_default": text(value)}


class PlatformUser(SQLModel, table=True):
    __tablename__ = "user"
    __table_args__ = (UniqueConstraint("username"), {"schema": SCHEMA})
    id: str = primary_key()
    username: str
    email: str | None = None
    display_name: str
    active: bool = Field(default=True, sa_column_kwargs=server_default("true"))
    created_at: datetime = timestamp()


class PlatformIdentity(SQLModel, table=True):
    __tablename__ = "identity"
    __table_args__ = (
        UniqueConstraint("issuer", "subject"),
        Index("platform_identity_user_idx", "user_id"),
        {"schema": SCHEMA},
    )
    id: str = primary_key()
    user_id: str = user_key()
    issuer: str
    subject: str


class PlatformApplicationUser(SQLModel, table=True):
    __tablename__ = "application_user"
    __table_args__ = (
        UniqueConstraint("application", "application_user_id"),
        UniqueConstraint("application", "user_id"),
        CheckConstraint(
            "application = 'grimoire'", name="application_user_application_check"
        ),
        {"schema": SCHEMA},
    )
    id: str = primary_key()
    user_id: str = user_key()
    application: str
    application_user_id: str


class PlatformInvitation(SQLModel, table=True):
    __tablename__ = "invitation"
    __table_args__ = (
        UniqueConstraint("token_digest"),
        CheckConstraint(
            "status IN ('awaiting_delivery', 'pending', 'accepted', 'revoked')",
            name="invitation_status_check",
        ),
        CheckConstraint(
            "(status = 'accepted') = (accepted_user_id IS NOT NULL)",
            name="invitation_check",
        ),
        CheckConstraint(
            "(status = 'accepted') = "
            "(accepted_issuer IS NOT NULL AND accepted_subject IS NOT NULL)",
            name="invitation_check1",
        ),
        CheckConstraint(
            "status NOT IN ('pending', 'accepted') OR token_digest IS NOT NULL",
            name="invitation_check2",
        ),
        {"schema": SCHEMA},
    )
    id: str = primary_key()
    recipient_label: str
    issued_by: str
    status: str = Field(
        default="awaiting_delivery",
        sa_column_kwargs=server_default("'awaiting_delivery'"),
    )
    token_digest: str | None = Field(default=None, repr=False)
    expires_at: datetime = Field(
        sa_column=Column(DateTime(timezone=True), nullable=False)
    )
    created_at: datetime = timestamp()
    accepted_user_id: str | None = Field(
        default=None, sa_column=Column(UUID_TYPE, ForeignKey(f"{SCHEMA}.user.id"))
    )
    accepted_issuer: str | None = None
    accepted_subject: str | None = None
    identity_activated: bool = Field(
        default=False, sa_column_kwargs=server_default("false")
    )


class PlatformGrant(SQLModel, table=True):
    __tablename__ = "grant"
    __table_args__ = (
        UniqueConstraint("user_id", "permission"),
        CheckConstraint(
            "permission IN ('grimoire.access', 'grimoire.create_game')",
            name="grant_permission_check",
        ),
        {"schema": SCHEMA},
    )
    id: str = primary_key()
    user_id: str = user_key()
    permission: str
    issued_by: str
    created_at: datetime = timestamp()


class PlatformCommand(SQLModel, table=True):
    __tablename__ = "command"
    __table_args__ = (UniqueConstraint("actor", "request_id"), {"schema": SCHEMA})
    id: str = primary_key()
    actor: str
    request_id: str
    fingerprint: str
    result_json: str


class PlatformAudit(SQLModel, table=True):
    __tablename__ = "audit"
    __table_args__ = (
        Index("platform_audit_target_idx", "target", "created_at"),
        {"schema": SCHEMA},
    )
    id: str = primary_key()
    issuer: str
    subject: str
    action: str
    target: str
    request_id: str
    reason: str
    created_at: datetime = timestamp()
