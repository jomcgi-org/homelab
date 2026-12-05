import os
from collections.abc import Iterator
from functools import cache

from sqlalchemy.exc import DBAPIError
from sqlmodel import Session, create_engine


@cache
def engine():
    return create_engine(os.environ["DATABASE_URL"])


def get_session() -> Iterator[Session]:
    with Session(engine()) as session:
        yield session


def retryable_conflict(exc: DBAPIError) -> bool:
    code = getattr(exc.orig, "sqlstate", None) or getattr(exc.orig, "pgcode", None)
    return code in {"40001", "40P01"}
