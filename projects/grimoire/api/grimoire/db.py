import os
from collections.abc import Iterator
from functools import cache

from sqlalchemy import text
from sqlalchemy.exc import DBAPIError
from sqlmodel import Session, create_engine


@cache
def engine():
    return create_engine(os.environ["DATABASE_URL"])


@cache
def corpus_engine():
    """The engine of the read-only corpus login, or the main one without it.

    ``CORPUS_DATABASE_URL`` names the ``grimoire_corpus`` login, which has
    SELECT only (``projects/grimoire/data/resources/grants.sql``).
    """
    url = os.environ.get("CORPUS_DATABASE_URL")
    return create_engine(url) if url else engine()


def get_session() -> Iterator[Session]:
    with Session(engine()) as session:
        yield session


def get_corpus_session() -> Iterator[Session]:
    """A session for corpus reads in a read-only transaction."""
    with Session(corpus_engine()) as session:
        if session.get_bind().dialect.name == "postgresql":
            session.execute(text("SET TRANSACTION READ ONLY"))
        yield session


def retryable_conflict(exc: DBAPIError) -> bool:
    code = getattr(exc.orig, "sqlstate", None) or getattr(exc.orig, "pgcode", None)
    return code in {"40001", "40P01"}
