import os
from collections.abc import Iterator
from functools import cache

from sqlalchemy import Engine, make_url, text
from sqlalchemy.exc import DBAPIError
from sqlmodel import Session, create_engine


def _engine(url: str) -> Engine:
    """An engine that works again after the database was away.

    A node drain stops the only database instance until the node returns
    (``projects/grimoire/data/resources/database.yaml``). The pool still holds
    the connections from before, so it tests each one before it gives it to a
    request.

    The friends app and the edge stop after 15 seconds, and a request that waits
    longer only holds a thread. So one request waits less than that in all: for a
    free connection, for the test of an old one, and for a new one.
    """
    if make_url(url).get_backend_name() != "postgresql":
        return create_engine(url)  # Tests use SQLite, which has no server.
    return create_engine(
        url,
        pool_pre_ping=True,
        pool_timeout=4,
        connect_args={
            "connect_timeout": 4,
            # A node that loses its power sends nothing. TCP alone then waits for
            # 15 minutes when it has sent data, and for 2 hours when it only
            # listens. The first value is in milliseconds. The keepalives ask an
            # idle connection, and one that waits for the result of a query.
            "tcp_user_timeout": 5_000,
            "keepalives_idle": 5,
            "keepalives_interval": 2,
        },
    )


@cache
def engine():
    return _engine(os.environ["DATABASE_URL"])


@cache
def corpus_engine():
    """The engine of ``grimoire_corpus``, which reads the shared corpus only
    (``projects/grimoire/data/resources/grants.sql``).

    ``CORPUS_DATABASE_URL`` has no default, because the login of
    ``DATABASE_URL`` also reads campaign data.
    """
    return _engine(os.environ["CORPUS_DATABASE_URL"])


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
