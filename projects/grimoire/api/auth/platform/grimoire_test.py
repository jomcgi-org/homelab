"""Existing JWT sessions cannot bypass live platform grants or account status."""

import pytest
from fastapi import HTTPException
from grimoire.accounts import sync_user
from grimoire.models import AppUser
from sqlmodel import Session, SQLModel, create_engine, select

from auth.api import Authority, Principal, PrincipalKind


def test_optional_email_cannot_claim_an_unbound_legacy_account(tmp_path, monkeypatch):
    monkeypatch.setenv("PLATFORM_AUTH_ENFORCEMENT_ENABLED", "true")
    for table in SQLModel.metadata.tables.values():
        if table.schema == "grimoire":
            monkeypatch.setattr(table, "schema", None)
    engine = create_engine(
        f"sqlite:///{tmp_path / 'legacy.db'}",
        execution_options={"schema_translate_map": {"grimoire": None}},
    )
    SQLModel.metadata.create_all(engine, tables=[AppUser.__table__])
    principal = Principal(
        subject="new-player",
        issuer="https://idp.test/grimoire/",
        email="victim@example.test",
        email_verified=True,
        username="player",
        user_type="external",
        authority=Authority.STANDING,
        kind=PrincipalKind.HUMAN,
        groups=(),
        actor=(),
        scope=(),
    )
    with Session(engine) as session:
        legacy = AppUser(email=principal.email)
        session.add(legacy)
        session.commit()
        legacy_id = legacy.id
        with pytest.raises(HTTPException) as denied:
            sync_user(session, principal)
        assert denied.value.status_code == 409
        preserved = session.get(AppUser, legacy_id)
        assert preserved.issuer is None and preserved.subject is None
        assert len(session.exec(select(AppUser)).all()) == 1
    engine.dispose()
