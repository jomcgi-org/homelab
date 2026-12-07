"""Observe real PostgreSQL serialization and the table creation."""

import hashlib
import secrets
import time
from concurrent.futures import ThreadPoolExecutor
from dataclasses import replace
from datetime import timedelta
from threading import Event
from uuid import uuid4

import pytest
from fastapi import HTTPException
from sqlalchemy import text
from sqlalchemy.dialects import postgresql
from sqlalchemy.exc import IntegrityError
from sqlalchemy.pool import NullPool
from sqlmodel import Session, create_engine, select

from auth.api import (
    Authority,
    Principal,
    PrincipalKind,
    require_application_permission,
)
from auth.platform.enrollment import Completion, activate
from auth.platform.models import (
    PlatformAudit,
    PlatformIdentity,
    PlatformInvitation,
    now,
)
from auth.platform.schema import create_tables
from auth.platform.service import PERMISSIONS, command


@pytest.fixture
def lane(pg, monkeypatch):
    monkeypatch.setenv("AUTH_AUTHENTIK_ISSUER", "https://idp.test/")
    monkeypatch.setenv("PLATFORM_AUTH_MANAGEMENT_ENABLED", "true")
    monkeypatch.setenv("PLATFORM_AUTH_ENROLLMENT_ENABLED", "true")
    name = "platform-test-" + uuid4().hex
    engines = [
        create_engine(
            pg.url,
            poolclass=NullPool,
            connect_args={
                "application_name": name + suffix,
                "options": "-c lock_timeout=15000 -c statement_timeout=20000",
            },
        )
        for suffix in ("-first", "-second", "-observer")
    ]
    yield engines, name
    for engine in engines:
        engine.dispose()


def seed(engine):
    suffix = uuid4().hex
    token = secrets.token_urlsafe(32)
    operator = Principal(
        issuer="https://idp.test/",
        subject="operator-" + suffix,
        email=f"{suffix}@example.test",
        actor=(),
        scope=(),
        groups=("operators",),
        kind=PrincipalKind.HUMAN,
        authority=Authority.STANDING,
        user_type="internal",
    )
    with Session(engine) as session:
        command(
            session,
            operator,
            "bootstrap",
            request_id=uuid4().hex,
            reason="Explicit operator bootstrap",
        )
        invitation = PlatformInvitation(
            recipient_label="Friend",
            issued_by="test",
            status="pending",
            token_digest=hashlib.sha256(token.encode()).hexdigest(),
            expires_at=now() + timedelta(hours=1),
        )
        session.add(invitation)
        session.commit()
        proof = Completion(
            operator.issuer,
            "player-" + suffix,
            "player-" + suffix[:16],
            invitation.id,
            invitation.token_digest,
            str(uuid4()),
        )
        return operator, proof


def race(lane, first, second):
    engines, name = lane
    locked, release = Event(), Event()

    def run(index, operation):
        with Session(engines[index]) as session:
            original = session.exec

            def pause(statement, *args, **kwargs):
                result = original(statement, *args, **kwargs)
                sql = str(statement.compile(dialect=postgresql.dialect()))
                if (
                    index == 0
                    and not locked.is_set()
                    and "FROM platform_auth.invitation" in sql
                    and "FOR UPDATE" in sql
                ):
                    locked.set()
                    assert release.wait(10), "Invitation lock was not released"
                return result

            session.exec = pause
            try:
                return operation(session)
            except HTTPException as error:
                session.rollback()
                return error

    with ThreadPoolExecutor(max_workers=2) as pool:
        one = pool.submit(run, 0, first)
        try:
            assert locked.wait(10), "First transaction never held the invitation lock"
            two = pool.submit(run, 1, second)
            deadline = time.monotonic() + 10
            with (
                engines[2]
                .connect()
                .execution_options(isolation_level="AUTOCOMMIT") as observer
            ):
                while time.monotonic() < deadline:
                    waiting = observer.execute(
                        text(
                            "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE application_name = :name AND wait_event_type = 'Lock')"
                        ),
                        {"name": name + "-second"},
                    ).scalar()
                    if waiting:
                        break
                    if two.done():
                        pytest.fail(
                            "Second transaction finished without the expected lock wait"
                        )
                    time.sleep(0.02)
                else:
                    pytest.fail(
                        "PostgreSQL never reported the second transaction waiting on a lock"
                    )
        finally:
            release.set()
        return one.result(timeout=10), two.result(timeout=10)


@pytest.mark.parametrize("same_identity", [True, False])
def test_concurrent_completion_consumes_one_identity_and_one_audit(lane, same_identity):
    _, proof = seed(lane[0][2])
    other = (
        replace(proof, request_id=str(uuid4()))
        if same_identity
        else replace(
            proof,
            subject="stranger-" + uuid4().hex,
            username="stranger-" + uuid4().hex[:16],
        )
    )
    first, second = race(
        lane,
        lambda session: activate(session, proof),
        lambda session: activate(session, other),
    )
    assert not isinstance(first, HTTPException)
    if same_identity:
        assert second == first
    else:
        assert isinstance(second, HTTPException) and second.status_code == 403
    with Session(lane[0][2]) as session:
        row = session.get(PlatformInvitation, proof.invitation_id)
        assert row.status == "accepted" and row.accepted_subject == proof.subject
        assert (
            len(
                session.exec(
                    select(PlatformIdentity).where(
                        PlatformIdentity.user_id == row.accepted_user_id
                    )
                ).all()
            )
            == 1
        )
        assert (
            len(
                session.exec(
                    select(PlatformAudit).where(
                        PlatformAudit.target == row.accepted_user_id,
                        PlatformAudit.action == "activate",
                    )
                ).all()
            )
            == 1
        )


def test_revoke_wins_while_completion_is_waiting(lane):
    operator, proof = seed(lane[0][2])
    first, second = race(
        lane,
        lambda session: command(
            session,
            operator,
            "revoke_invitation",
            request_id=uuid4().hex,
            reason="Revoke before completion",
            invitation_id=proof.invitation_id,
        ),
        lambda session: activate(session, proof),
    )
    assert first["status"] == "revoked"
    assert isinstance(second, HTTPException) and second.status_code in (403, 410)
    with Session(lane[0][2]) as session:
        assert (
            session.exec(
                select(PlatformIdentity).where(
                    PlatformIdentity.subject == proof.subject
                )
            ).first()
            is None
        )


TABLES = [
    "application_user",
    "audit",
    "command",
    "grant",
    "identity",
    "invitation",
    "user",
]

# Hub migration 20261005060000_platform_auth.sql, with PostgreSQL's default names.
MIGRATION_CONSTRAINTS = {
    *((f"{table}_pkey", "p") for table in TABLES),
    ("user_username_key", "u"),
    ("identity_issuer_subject_key", "u"),
    ("identity_user_id_fkey", "f"),
    ("application_user_application_application_user_id_key", "u"),
    ("application_user_application_user_id_key", "u"),
    ("application_user_user_id_fkey", "f"),
    ("application_user_application_check", "c"),
    ("invitation_token_digest_key", "u"),
    ("invitation_accepted_user_id_fkey", "f"),
    ("invitation_status_check", "c"),
    ("invitation_check", "c"),
    ("invitation_check1", "c"),
    ("invitation_check2", "c"),
    ("grant_user_id_permission_key", "u"),
    ("grant_user_id_fkey", "f"),
    ("grant_permission_check", "c"),
    ("command_actor_request_id_key", "u"),
}
MIGRATION_INDEXES = {
    ("platform_identity_user_idx", "(user_id)"),
    ("platform_audit_target_idx", "(target, created_at)"),
}
MIGRATION_DEFAULTS = {
    ("user", "active", "true"),
    ("user", "created_at", "now()"),
    ("invitation", "status", "'awaiting_delivery'"),
    ("invitation", "created_at", "now()"),
    ("invitation", "identity_activated", "false"),
    ("grant", "created_at", "now()"),
    ("audit", "created_at", "now()"),
}


def test_table_creation_is_repeatable_and_matches_the_hub_migration(lane):
    with lane[0][2].begin() as connection:
        create_tables(connection)
        create_tables(connection)
        tables = connection.execute(
            text(
                "SELECT table_name FROM information_schema.tables"
                " WHERE table_schema = 'platform_auth' ORDER BY table_name"
            )
        ).scalars()
        assert list(tables) == TABLES
        constraints = connection.execute(
            text(
                "SELECT conname, contype::text FROM pg_constraint"
                " WHERE connamespace = 'platform_auth'::regnamespace"
                " AND contype IN ('p', 'u', 'f', 'c')"
            )
        ).all()
        assert {tuple(row) for row in constraints} == MIGRATION_CONSTRAINTS
        indexes = connection.execute(
            text(
                "SELECT indexname, indexdef FROM pg_indexes"
                " WHERE schemaname = 'platform_auth' AND indexname NOT IN"
                " (SELECT conname FROM pg_constraint"
                " WHERE connamespace = 'platform_auth'::regnamespace)"
            )
        ).all()
        assert {
            (name, definition[definition.rindex("(") :]) for name, definition in indexes
        } == MIGRATION_INDEXES
        defaults = connection.execute(
            text(
                "SELECT table_name, column_name, column_default"
                " FROM information_schema.columns"
                " WHERE table_schema = 'platform_auth' AND column_default IS NOT NULL"
            )
        ).all()
        assert {
            (table, column, default.split("::")[0])
            for table, column, default in defaults
        } == MIGRATION_DEFAULTS


INVITATION = (
    "INSERT INTO platform_auth.invitation"
    " (id, recipient_label, issued_by, expires_at, status, token_digest,"
    " accepted_user_id, accepted_issuer, accepted_subject)"
    " VALUES (gen_random_uuid(), 'Friend', 'test', now(), :status, :digest,"
    " :user_id, :issuer, :subject)"
)
ACCOUNT = (
    'INSERT INTO platform_auth."user" (id, username, display_name)'
    " VALUES (gen_random_uuid(), :name, 'Friend') RETURNING id"
)


@pytest.mark.parametrize(
    "statement,case",
    [
        (INVITATION, {"status": "bogus"}),
        (INVITATION, {"status": "pending"}),
        (INVITATION, {"status": "accepted", "digest": "d"}),
        (INVITATION, {"status": "accepted", "digest": "d", "user_id": True}),
        (INVITATION, {"status": "revoked", "user_id": True}),
        (INVITATION, {"status": "revoked", "issuer": "i", "subject": "s"}),
        (
            'INSERT INTO platform_auth."grant" (id, user_id, permission, issued_by)'
            " VALUES (gen_random_uuid(), :user_id, 'grimoire.admin', 'test')",
            {"user_id": True},
        ),
        (
            "INSERT INTO platform_auth.application_user"
            " (id, user_id, application, application_user_id)"
            " VALUES (gen_random_uuid(), :user_id, 'moving', 'app-user')",
            {"user_id": True},
        ),
    ],
)
def test_raw_sql_cannot_store_an_invalid_state(lane, statement, case):
    with lane[0][2].connect() as connection:
        values = {"digest": None, "user_id": None, "issuer": None, "subject": None}
        values |= case
        if values["user_id"]:
            values["user_id"] = connection.execute(
                text(ACCOUNT), {"name": "raw-" + uuid4().hex}
            ).scalar()
        with pytest.raises(IntegrityError) as error:
            connection.execute(text(statement), values)
        assert "check constraint" in str(error.value)
        connection.rollback()


def test_a_new_role_has_no_access_after_table_creation(lane):
    role = "platform_probe_" + uuid4().hex
    with lane[0][2].connect() as connection:
        connection.execute(text(f"CREATE ROLE {role}"))
        connection.execute(text("GRANT USAGE ON SCHEMA platform_auth TO PUBLIC"))
        connection.execute(text("GRANT SELECT ON platform_auth.audit TO PUBLIC"))
        create_tables(connection)
        for privilege in ("USAGE", "CREATE"):
            assert not connection.execute(
                text("SELECT has_schema_privilege(:role, 'platform_auth', :privilege)"),
                {"role": role, "privilege": privilege},
            ).scalar()
        for table in TABLES:
            assert not connection.execute(
                text(
                    "SELECT has_table_privilege"
                    "(:role, :table, 'SELECT,INSERT,UPDATE,DELETE')"
                ),
                {"role": role, "table": f'platform_auth."{table}"'},
            ).scalar()
        # Nothing commits: the role and the test grants roll back.
        connection.rollback()


@pytest.mark.parametrize("permission", ["grimoire.access", "grimoire.create_game"])
def test_permission_follows_the_live_grant_and_account_status(lane, permission):
    operator, proof = seed(lane[0][2])
    player = replace(
        operator,
        subject=proof.subject,
        email=None,
        username=proof.username,
        groups=(),
        user_type="external",
    )

    def manage(session, action, **arguments):
        return command(
            session,
            operator,
            action,
            request_id=uuid4().hex,
            reason="Explicit grant change",
            **arguments,
        )

    def denied(session, principal=player):
        with pytest.raises(HTTPException) as error:
            require_application_permission(session, principal, permission)
        return error.value.status_code == 403

    with Session(lane[0][2]) as session:
        enrolled = activate(session, proof)
        assert denied(session)
        manage(session, "grant", user_id=enrolled["id"], permission=permission)
        assert (
            require_application_permission(session, player, permission).id
            == enrolled["id"]
        )
        other = next(name for name in PERMISSIONS if name != permission)
        with pytest.raises(HTTPException):
            require_application_permission(session, player, other)
        assert denied(session, replace(player, authority=Authority.DELEGATED))
        assert denied(session, replace(player, kind=PrincipalKind.WORKLOAD))
        assert denied(session, replace(player, subject="stranger-" + uuid4().hex))
        # Only an operator may change a grant.
        with pytest.raises(HTTPException) as refused:
            command(
                session,
                player,
                "grant",
                request_id=uuid4().hex,
                reason="Self grant",
                user_id=enrolled["id"],
                permission=other,
            )
        assert refused.value.status_code == 403
        manage(session, "revoke_grant", user_id=enrolled["id"], permission=permission)
        assert denied(session)
        manage(session, "grant", user_id=enrolled["id"], permission=permission)
        manage(session, "set_active", user_id=enrolled["id"], active=False)
        assert denied(session)
