"""Database sessions for grimoire_chat.

The hub split chat writes (a ``public_writer`` role on the primary) from corpus
reads (a ``public_reader`` role on a replica). The factory API has one database
role, so both sessions bind the Grimoire engine (``grimoire.db.engine``). The
two dependencies stay separate: transcript writes commit on their own session
and never commit the caller's campaign session, and a test can override each.
"""

from __future__ import annotations

from sqlmodel import Session

from grimoire.db import engine


def get_chat_engine():
    return engine()


def get_chat_session():
    """FastAPI dependency: a Session for the grimoire_chat tables."""
    with Session(get_chat_engine()) as session:
        yield session


def get_turn_read_session():
    """Read membership, grants and retrieved passages from one MVCC snapshot."""
    bind = engine()
    if bind.dialect.name == "postgresql":
        bind = bind.execution_options(isolation_level="REPEATABLE READ")
    with Session(bind) as session:
        yield session
