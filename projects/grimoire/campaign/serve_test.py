"""``serve`` starts only with a database URL for each of its two logins."""

import pytest
import serve
import uvicorn

from grimoire import db

URLS = ("DATABASE_URL", "CORPUS_DATABASE_URL")


@pytest.fixture
def started(monkeypatch):
    """The apps that uvicorn got. Both URLs are set, and no database runs."""
    started = []
    monkeypatch.setattr(uvicorn, "run", lambda app, **_: started.append(app))
    for name in URLS:
        monkeypatch.setenv(name, "postgresql+psycopg://login@127.0.0.1:1/grimoire")
    db.engine.cache_clear()
    db.corpus_engine.cache_clear()
    yield started
    db.engine.cache_clear()
    db.corpus_engine.cache_clear()


def test_serve_starts_with_both_logins(started):
    serve.main([])
    assert len(started) == 1


@pytest.mark.parametrize("missing", URLS)
def test_serve_refuses_to_start_without_a_login(started, monkeypatch, missing):
    monkeypatch.delenv(missing)
    with pytest.raises(KeyError, match=f"^'{missing}'$"):
        serve.main([])
    assert started == []


def test_check_needs_no_database(started, monkeypatch, capsys):
    for name in URLS:
        monkeypatch.delenv(name)
    serve.main(["--check"])
    assert "/api/grimoire/lobby" in capsys.readouterr().out.splitlines()
    assert started == []
