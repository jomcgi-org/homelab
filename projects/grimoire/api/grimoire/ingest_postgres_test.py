"""PostgreSQL tests of the chunk loader: two runs at once, and what search finds."""

from __future__ import annotations

import asyncio
import io
import json
import time
from concurrent.futures import ThreadPoolExecutor
from threading import Event
from uuid import uuid4

import httpx
import pytest
from sqlalchemy import create_engine, event, text
from sqlalchemy.exc import OperationalError
from sqlalchemy.pool import NullPool
from sqlmodel import Session, select

from grimoire import ingest, search
from grimoire.models import Embedding, KnowledgeChunk

WAIT_SECONDS = 10


def _lines(texts: dict[str, str]) -> list[str]:
    return [
        json.dumps({"chunk_ref": ref, "content": content})
        for ref, content in texts.items()
    ]


class Bucket:
    """A bucket with the manifest of each book."""

    def __init__(self, books: dict[str, dict[str, str]]):
        self.manifests = {
            f"books/{book}/chunks/chunks.ndjson": "\n".join(_lines(texts))
            for book, texts in books.items()
        }

    def list_objects_v2(self, **_kwargs):
        contents = [{"Key": key} for key in self.manifests]
        return {"Contents": contents, "IsTruncated": False}

    def get_object(self, *, Key, **_kwargs):
        return {"Body": io.BytesIO(self.manifests[Key].encode())}


class Embedder:
    """The vector of a text holds its length. ``during`` runs in the first request."""

    model = "voyage-4-nano"

    def __init__(self, *, during=None, longest=12_000, down=False):
        self.during, self.longest, self.down = during, longest, down

    async def embed_batch(self, texts, *, final=None):
        during, self.during = self.during, None
        if during:
            await asyncio.to_thread(during)
        if self.down:
            raise httpx.ConnectError("down")
        if max(map(len, texts)) > self.longest:
            request = httpx.Request("POST", "http://embed.example.test")
            httpx.Response(500, request=request).raise_for_status()
        return [[float(len(content))] * 1024 for content in texts]


@pytest.fixture
def engine(pg):
    limits = "-c lock_timeout=20000 -c statement_timeout=25000"
    engine = create_engine(
        pg.url,
        poolclass=NullPool,
        connect_args={"application_name": uuid4().hex, "options": limits},
    )
    yield engine
    engine.dispose()


def _load(engine, books, embedder):
    with Session(engine) as session:
        return asyncio.run(
            ingest.load_chunks(session, Bucket(books), embedder, bucket="grimoire")
        )


def _stored(engine, book):
    """The text of each chunk, the length of the text of its vector, and the mark."""
    with Session(engine) as session:
        rows = session.execute(
            select(KnowledgeChunk.content, Embedding.vector, Embedding.content_hash)
            .outerjoin(Embedding, Embedding.embeddable_id == KnowledgeChunk.id)
            .where(KnowledgeChunk.book_id == book)
            .order_by(KnowledgeChunk.seq)
        ).all()
    return [
        (content, None if vector is None else int(vector[0]), mark)
        for content, vector, mark in rows
    ]


def _write(session, book, texts):
    parsed, _ = ingest.parse_manifest_lines(book, _lines(texts))
    ingest._upsert_book(session, book)
    ingest._upsert_book_chunks(session, book, parsed)


def _wait_for_a_blocked_run(engine):
    blocked = text(
        "SELECT count(*) FROM pg_stat_activity"
        " WHERE application_name = current_setting('application_name')"
        " AND wait_event_type = 'Lock'"
    )
    deadline = time.monotonic() + WAIT_SECONDS
    while time.monotonic() < deadline:
        with engine.connect() as connection:
            if connection.scalar(blocked):
                return
        time.sleep(0.05)
    raise AssertionError("no run waits for a lock")


@pytest.mark.parametrize("before", [None, "first"])
def test_a_vector_waits_for_the_text_that_another_run_writes(engine, before):
    """The older run has an answer while the text of the newer run is not committed."""
    book = f"race-{uuid4().hex}"
    _load(engine, {book: {"c1": before} if before else {}}, Embedder())
    third = {"c1": "the third text"}

    with Session(engine) as newer, ThreadPoolExecutor(1) as pool:
        commit, newer.commit = newer.commit, lambda: None
        older = Embedder(during=lambda: _write(newer, book, third))
        run = pool.submit(_load, engine, {book: {"c1": "second"}}, older)
        _wait_for_a_blocked_run(engine)
        commit()
        assert run.result(WAIT_SECONDS)["chunks_embedded"] == 0

    kept = (5, ingest.STALE) if before else (None, None)
    assert _stored(engine, book) == [("the third text", *kept)]
    assert _load(engine, {book: third}, Embedder())["chunks_embedded"] == 1
    assert _stored(engine, book) == [("the third text", 14, None)]


def test_a_newer_text_waits_for_the_vector_that_another_run_stores(engine, monkeypatch):
    """The older run has compared the texts, and has not committed its vector."""
    book = f"race-{uuid4().hex}"
    store = ingest.upsert_embedding_batch

    with Session(engine) as newer, ThreadPoolExecutor(1) as pool:

        def store_late(*args):
            pool.submit(_write, newer, book, {"c1": "the third text"})
            _wait_for_a_blocked_run(engine)
            return store(*args)

        monkeypatch.setattr(ingest, "upsert_embedding_batch", store_late)
        _load(engine, {book: {"c1": "second"}}, Embedder())

    assert _stored(engine, book) == [("the third text", 6, ingest.STALE)]


def test_the_book_is_locked_while_its_chunks_are_written(engine, monkeypatch):
    book, write = f"locked-{uuid4().hex}", ingest._upsert_book_chunks
    _load(engine, {book: {"c1": "first"}}, Embedder())
    nowait = text("SELECT id FROM grimoire.book WHERE id = :id FOR SHARE NOWAIT")

    def look_and_write(session, book_id, parsed):
        with engine.connect() as other, pytest.raises(OperationalError):
            other.execute(nowait, {"id": book_id})
        return write(session, book_id, parsed)

    monkeypatch.setattr(ingest, "_upsert_book_chunks", look_and_write)
    _load(engine, {book: {"c1": "second"}}, Embedder())
    assert _stored(engine, book) == [("second", 6, None)]


def test_a_vector_waits_for_each_book_of_its_request(engine):
    first, last = (f"{letter}-{uuid4().hex}" for letter in "ab")
    with Session(engine) as newer, ThreadPoolExecutor(1) as pool:
        commit, newer.commit = newer.commit, lambda: None
        older = Embedder(during=lambda: _write(newer, last, {"c1": "the third text"}))
        books = {first: {"c1": "one"}, last: {"c1": "second"}}
        run = pool.submit(_load, engine, books, older)
        _wait_for_a_blocked_run(engine)
        commit()
        assert run.result(WAIT_SECONDS)["chunks_embedded"] == 1
    assert _stored(engine, last) == [("the third text", None, None)]


def test_the_books_of_a_request_are_locked_in_the_order_of_their_ids(engine):
    seen = []
    event.listen(engine, "before_cursor_execute", lambda *args: seen.append(args[2]))
    books = {f"{letter}-{uuid4().hex}": {"c1": "one"} for letter in "ab"}
    _load(engine, books, Embedder())
    (lock,) = [sql for sql in seen if "FOR UPDATE" in sql and " IN (" in sql]
    assert "ORDER BY grimoire.book.id FOR UPDATE" in " ".join(lock.split())


def test_two_runs_store_the_vector_of_one_text(engine, monkeypatch):
    """Both requests are open at once, and the second store waits for the first."""
    books = {f"race-{uuid4().hex}": {"c1": "text"}}
    storing, ready = Event(), Event()
    store, runs = ingest.upsert_embedding_batch, []

    def wait_for_the_first_store():
        ready.set()
        assert storing.wait(WAIT_SECONDS)

    def store_late(*args):
        if not storing.is_set():
            storing.set()
            _wait_for_a_blocked_run(engine)
        return store(*args)

    with ThreadPoolExecutor(1) as pool:

        def start_the_other_run():
            other = Embedder(during=wait_for_the_first_store)
            runs.append(pool.submit(_load, engine, books, other))
            assert ready.wait(WAIT_SECONDS)

        monkeypatch.setattr(ingest, "upsert_embedding_batch", store_late)
        _load(engine, books, Embedder(during=start_the_other_run))
        assert runs[0].result(WAIT_SECONDS)["chunks_embedded"] == 1
    (book,) = books
    assert _stored(engine, book) == [("text", 4, None)]


def test_the_loader_starts_with_the_chunks_that_search_cannot_find(engine):
    """PostgreSQL sorts a missing vector last, and SQLite sorts it first."""
    books = [f"order-{letter}-{uuid4().hex}" for letter in "ab"]
    with Session(engine) as session:
        for seq, mark in enumerate(("cut3000", ingest.STALE, None, None)):
            for book in reversed(books):
                name = f"{book[6]}{seq}"
                chunk = KnowledgeChunk(
                    book_id=book, chunk_ref=f"c{9 - seq}", content=name, seq=seq
                )
                session.add(chunk)
                session.flush()
                if mark:
                    session.add(
                        Embedding(
                            embeddable_kind="chunk",
                            embeddable_id=chunk.id,
                            model="m",
                            dim=1024,
                            vector=[1.0] * 1024,
                            content_hash=mark,
                        )
                    )
        session.commit()
        texts, cut = ingest._texts_to_embed(session, books, "m")
    assert list(texts.values()) == ["a2", "a3", "b2", "b3", "a1", "b1", "a0", "b0"]
    lengths = {texts[chunk_id]: length for chunk_id, length in cut.items()}
    assert lengths == {"a0": 3_000, "b0": 3_000}


def test_search_finds_a_chunk_by_a_marked_vector(engine):
    book = f"search-{uuid4().hex}"
    old = {"cut": "x" * 2_000, "changed": "old"}
    _load(engine, {book: old}, Embedder(longest=1_999))
    with pytest.raises(httpx.ConnectError):
        _load(engine, {book: old | {"changed": "new"}}, Embedder(down=True))
    assert _stored(engine, book) == [
        (old["cut"], 1_500, "cut1500"),
        ("new", 3, ingest.STALE),
    ]

    with Session(engine) as session:
        hits = search.knn_embeddings(
            session, [1.0] * 1024, ("chunk",), 1_000, model=Embedder.model
        )
        found = [
            search._resolve_chunk_hit(session, row.embeddable_id, distance)
            for row, distance in hits
        ]
    previews = {hit["preview"] for hit in found if hit["book_id"] == book}
    assert len(previews) == 2 and "new" in previews
