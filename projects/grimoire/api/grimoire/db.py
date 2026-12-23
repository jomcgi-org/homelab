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
    """The engine of ``grimoire_corpus``, which reads the shared corpus only
    (``projects/grimoire/data/resources/grants.sql``).

    ``CORPUS_DATABASE_URL`` has no default, because the login of
    ``DATABASE_URL`` also reads campaign data.
    """
    return create_engine(os.environ["CORPUS_DATABASE_URL"])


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
