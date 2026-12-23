"""The database engines after a restart, with a full pool and a silent server."""

import socket
import threading
from time import monotonic

import pytest
from sqlalchemy import text
from sqlalchemy.exc import OperationalError
from sqlalchemy.exc import TimeoutError as PoolTimeout
from sqlmodel import create_engine

from grimoire import db

# The friends app and the edge stop after this time.
PATIENCE = 15

pytestmark = pytest.mark.parametrize("name", ["engine", "corpus_engine"])


@pytest.fixture
def engine_for(monkeypatch, name):
    """Build one of the two engines of the app for a database URL."""
    factory = getattr(db, name)

    def make(url):
        monkeypatch.setenv("DATABASE_URL", url)
        monkeypatch.setenv("CORPUS_DATABASE_URL", url)
        factory.cache_clear()
        return factory()

    yield make
    if factory.cache_info().currsize:
        factory().dispose()
    factory.cache_clear()


def test_a_request_after_a_database_restart_gets_a_new_connection(pg, engine_for):
    engine = engine_for(pg.url)
    with engine.connect() as connection:
        before = connection.scalar(text("SELECT pg_backend_pid()"))
    # A restart ends every server process, also the one of this idle connection.
    admin = create_engine(pg.url)
    with admin.connect() as connection:
        assert connection.scalar(
            text("SELECT pg_terminate_backend(:pid, 5000)"), {"pid": before}
        )
    admin.dispose()

    with engine.connect() as connection:
        assert connection.scalar(text("SELECT pg_backend_pid()")) != before


def test_a_full_pool_waits_for_a_connection_and_then_gives_up(pg, engine_for):
    engine = engine_for(pg.url)
    # Five connections stay open, and ten more are for a busy time. Each login may
    # open 16 (projects/grimoire/data/resources/database.yaml).
    assert engine.pool.size() == 5
    held = [engine.connect() for _ in range(15)]
    try:
        threading.Timer(1, held.pop().close).start()
        held.append(engine.connect())

        start = monotonic()
        with pytest.raises(PoolTimeout):
            engine.connect()
        assert monotonic() - start < PATIENCE / 2
    finally:
        for connection in held:
            connection.close()


def test_a_server_that_accepts_and_says_nothing_fails_soon(engine_for):
    with socket.create_server(("127.0.0.1", 0)) as silent:
        port = silent.getsockname()[1]
        engine = engine_for(f"postgresql+psycopg://test@127.0.0.1:{port}/grimoire")
        start = monotonic()
        with pytest.raises(OperationalError):
            engine.connect()
        assert monotonic() - start < PATIENCE / 2


def test_a_lost_node_ends_each_wait_in_time(pg, engine_for):
    """Reads the limits that the kernel keeps for the open connection.

    To lose the packets of a node, a test needs its own network, and not every CI
    runner lets it make one.
    """
    engine = engine_for(pg.url)
    with engine.connect() as connection:
        driver = connection.connection.driver_connection
        with socket.fromfd(driver.fileno(), socket.AF_INET, socket.SOCK_STREAM) as peer:

            def limit(name):
                return peer.getsockopt(socket.IPPROTO_TCP, getattr(socket, name))

            assert peer.getsockopt(socket.SOL_SOCKET, socket.SO_KEEPALIVE)
            unanswered = limit("TCP_USER_TIMEOUT") / 1000
            first_question, next_question = (
                limit("TCP_KEEPIDLE"),
                limit("TCP_KEEPINTVL"),
            )
        new = int(driver.info.get_parameters()["connect_timeout"])
    # A short pause of the network does not end a connection.
    assert unanswered >= 3
    # An old connection from the pool: a free one, its test, and a new one.
    assert engine.pool.timeout() + unanswered + new < PATIENCE
    # A query that the server had when its node was lost.
    assert engine.pool.timeout() + first_question + next_question < PATIENCE
