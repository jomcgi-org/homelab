"""A job continues from the checkpoints in a restored database.

The loader's checkpoint is the stored chunk row with its embedding. The
extractor's checkpoint is the ``chunk_extraction`` marker row. The test copies
a database file that holds both, as a dump and restore does, and runs the job
handlers against the copy.
"""

from __future__ import annotations

import asyncio
import json
import shutil

import pytest
from sqlmodel import Session, SQLModel, create_engine, select

from grimoire import extract, jobs
from grimoire.models import ChunkExtraction, Embedding, KnowledgeChunk

BUCKET = "grimoire"
MANIFEST = "books/sample-book/chunks/part-1.ndjson"
CHUNKS = {
    "sample-1": "The lighthouse keeper counts the ships.",
    "sample-2": "A brass key opens the lamp room.",
    "sample-3": "The tide table hangs by the door.",
}


class FakeS3Client:
    def list_objects_v2(self, Bucket: str, Prefix: str, **_kwargs):
        assert Bucket == BUCKET
        keys = [MANIFEST] if MANIFEST.startswith(Prefix) else []
        return {"Contents": [{"Key": key} for key in keys], "IsTruncated": False}

    def get_object(self, Bucket: str, Key: str):
        assert (Bucket, Key) == (BUCKET, MANIFEST)
        lines = [
            json.dumps({"chunk_ref": ref, "content": content})
            for ref, content in CHUNKS.items()
        ]

        class Body:
            def read(self):
                return "\n".join(lines).encode()

        return {"Body": Body()}


class FakeEmbedClient:
    model = "voyage-4-nano"

    def __init__(self):
        self.texts: list[str] = []

    async def embed_batch(self, texts: list[str], *, final=None) -> list[list[float]]:
        self.texts.extend(texts)
        return [[0.1] * 1024 for _ in texts]


class FakeExtractClient:
    """Stands in for extract.OpenRouterClient. Records each chunk it reads."""

    model = "test-extract-model"
    prompt_version = extract.ACTIVE_PROMPT_VERSION
    calls: list[str] = []

    def __init__(self, api_key: str = ""):
        pass

    async def extract(self, chunk_text, *_args, **_kwargs) -> dict:
        self.calls.append(chunk_text)
        return {"entities": [], "mentions": [], "relationships": []}


@pytest.fixture(name="schemaless")
def schemaless_fixture():
    # SQLite cannot span schemas, so the Postgres schema names come off for
    # the test and go back afterwards.
    original = {}
    for table in SQLModel.metadata.tables.values():
        if table.schema is not None:
            original[table.name] = table.schema
            table.schema = None
    try:
        yield
    finally:
        for table in SQLModel.metadata.tables.values():
            if table.name in original:
                table.schema = original[table.name]


def open_database(path):
    return create_engine(f"sqlite:///{path}", connect_args={"check_same_thread": False})


def markers(session: Session) -> set[str]:
    rows = session.exec(
        select(KnowledgeChunk.chunk_ref).join(
            ChunkExtraction, ChunkExtraction.chunk_id == KnowledgeChunk.id
        )
    ).all()
    return set(rows)


def test_jobs_resume_from_a_restored_checkpoint(schemaless, tmp_path, monkeypatch):
    embedder = FakeEmbedClient()
    FakeExtractClient.calls = []
    monkeypatch.setattr(jobs, "_embedding_client", lambda: embedder)
    monkeypatch.setattr("grimoire.ingest.build_s3_client", FakeS3Client)
    monkeypatch.setattr("grimoire.extract.OpenRouterClient", FakeExtractClient)
    monkeypatch.setenv("GRIMOIRE_S3_BUCKET", BUCKET)
    # A keyless endpoint, so the handler runs without a credential.
    monkeypatch.setenv("GRIMOIRE_EXTRACT_BASE_URL", "http://inference.example.test/v1")
    monkeypatch.delenv("GRIMOIRE_EXTRACT_BOOK", raising=False)

    # The source database: the loader finishes, and the extractor stops after
    # two of the three chunks.
    source = tmp_path / "source.db"
    engine = open_database(source)
    SQLModel.metadata.create_all(engine)
    monkeypatch.setenv("GRIMOIRE_EXTRACT_LIMIT", "2")
    with Session(engine) as session:
        asyncio.run(jobs.grimoire_load_chunks(session))
        asyncio.run(jobs.grimoire_extract_entities(session))
        assert len(markers(session)) == 2
    engine.dispose()
    assert sorted(embedder.texts) == sorted(CHUNKS.values())
    done = list(FakeExtractClient.calls)
    assert len(done) == 2

    # The restore: a copy of the database file, opened by a new engine.
    restored = tmp_path / "restored.db"
    shutil.copyfile(source, restored)
    embedder.texts.clear()
    FakeExtractClient.calls = []
    monkeypatch.setenv("GRIMOIRE_EXTRACT_LIMIT", "25")
    engine = open_database(restored)
    with Session(engine) as session:
        asyncio.run(jobs.grimoire_load_chunks(session))
        asyncio.run(jobs.grimoire_extract_entities(session))

        # The loader embeds no stored chunk again.
        assert embedder.texts == []
        assert len(session.exec(select(KnowledgeChunk)).all()) == 3
        assert len(session.exec(select(Embedding)).all()) == 3
        # The extractor reads only the chunk that has no marker.
        assert len(FakeExtractClient.calls) == 1
        assert set(FakeExtractClient.calls) == set(CHUNKS.values()) - set(done)
        assert markers(session) == set(CHUNKS)

        # A third run finds no work.
        FakeExtractClient.calls = []
        asyncio.run(jobs.grimoire_extract_entities(session))
        assert FakeExtractClient.calls == []
    engine.dispose()
