"""Tests for grimoire.ingest: manifest parsing + the S3 -> knowledge_chunk
+ embedding upsert loop. boto3 is never imported here; the fake S3 client
below matches only the two calls load_chunks actually makes
(list_objects_v2, get_object)."""

import asyncio
import json

import httpx
import pytest
from sqlmodel import Session, select

from grimoire import inference, ingest
from grimoire.models import Book, Embedding, KnowledgeChunk
from grimoire.sqlite_fixture import sqlite_session
from grimoire.s3 import s3_uri


@pytest.fixture(name="session")
def session_fixture():
    with sqlite_session() as session:
        yield session


class FakeS3Client:
    """Minimal fake matching only the calls load_chunks makes.

    ``manifests`` maps key -> ndjson text (already encoded as bytes on
    read, mirroring a real boto3 StreamingBody).
    """

    def __init__(self, manifests: dict[str, str]):
        self.manifests = manifests

    def list_objects_v2(self, Bucket: str, Prefix: str, **_kwargs):
        keys = [k for k in self.manifests if k.startswith(Prefix)]
        return {"Contents": [{"Key": k} for k in keys], "IsTruncated": False}

    def get_object(self, Bucket: str, Key: str):
        class _Body:
            def __init__(self, data: bytes):
                self._data = data

            def read(self):
                return self._data

        return {"Body": _Body(self.manifests[Key].encode("utf-8"))}


class FakeEmbedClient:
    """Returns the length of each text as a 1024-dim vector, with a call count so
    tests can assert re-embeds happened (or didn't)."""

    model = "voyage-4-nano"
    down = False
    # Like llama.cpp: a request with this text, or with a longer text than this,
    # gets a 500 and no vectors.
    refuses: str | None = None
    longest = inference.EMBED_MAX_CHARS

    def __init__(self):
        self.calls = 0
        self.texts_seen: list[str] = []
        # The lengths of the texts in each request, refused or not.
        self.requests: list[list[int]] = []

    async def embed_batch(self, texts: list[str], *, final=None) -> list[list[float]]:
        self.requests.append([len(text) for text in texts])
        if self.down:
            raise httpx.ConnectError("down")
        if self.refuses in texts or max(map(len, texts)) > self.longest:
            request = httpx.Request("POST", "http://embed.example.test")
            httpx.Response(500, request=request).raise_for_status()
        self.calls += 1
        self.texts_seen.extend(texts)
        return [[float(len(text))] * 1024 for text in texts]


def _embedded(session: Session) -> list[tuple[str, int]]:
    """The chunk_ref of each chunk vector and the length of the text it stands for.

    A chunk with two vectors shows up twice.
    """
    rows = session.execute(
        select(KnowledgeChunk.chunk_ref, Embedding.vector)
        .join(Embedding, Embedding.embeddable_id == KnowledgeChunk.id)
        .where(Embedding.embeddable_kind == "chunk")
    )
    return sorted((ref, int(vector[0])) for ref, vector in rows)


def _line(
    chunk_ref: str,
    content: str,
    section_path: str | None = None,
    image_ref: str | None = None,
    section_hierarchy: str | None = None,
) -> str:
    obj = {"chunk_ref": chunk_ref, "content": content}
    if section_path is not None:
        obj["section_path"] = section_path
    if section_hierarchy is not None:
        obj["section_hierarchy"] = section_hierarchy
    if image_ref is not None:
        obj["image_ref"] = image_ref
    return json.dumps(obj)


def _run(coro):
    return asyncio.run(coro)


# --- parse_manifest_lines -----------------------------------------------


def test_parse_manifest_lines_valid_and_optional_fields():
    lines = [
        _line(
            "phb-c3-014",
            "Wizards cast spells.",
            "Chapter 3 > Wizard",
            section_hierarchy="Chapter 3: Classes > Spellcasting > Wizard",
        ),
        _line("phb-c3-015", "Fighters fight."),
        _line(
            "mm-goblin-img",
            "A small green goblin.",
            "GOBLIN",
            image_ref=s3_uri("grimoire", "books/mm/raw/img/abc.jpg"),
        ),
    ]
    valid, errors = ingest.parse_manifest_lines("phb", lines)

    assert errors == 0
    assert valid == [
        {
            "chunk_ref": "phb-c3-014",
            "content": "Wizards cast spells.",
            "section_path": "Chapter 3 > Wizard",
            "section_hierarchy": "Chapter 3: Classes > Spellcasting > Wizard",
            "image_ref": None,
        },
        {
            "chunk_ref": "phb-c3-015",
            "content": "Fighters fight.",
            "section_path": None,
            "section_hierarchy": None,
            "image_ref": None,
        },
        {
            "chunk_ref": "mm-goblin-img",
            "content": "A small green goblin.",
            "section_path": "GOBLIN",
            "section_hierarchy": None,
            "image_ref": s3_uri("grimoire", "books/mm/raw/img/abc.jpg"),
        },
    ]


def test_parse_manifest_lines_tolerates_bad_lines():
    lines = [
        "not json at all {",
        '{"chunk_ref": "ok-1", "content": "fine"}',
        '{"content": "missing chunk_ref"}',
        '{"chunk_ref": "no-content"}',
        '{"chunk_ref": "", "content": "empty ref"}',
        "",
        "   ",
    ]
    valid, errors = ingest.parse_manifest_lines("book", lines)

    assert [v["chunk_ref"] for v in valid] == ["ok-1"]
    assert errors == 4


# --- load_chunks ----------------------------------------------------------


def test_load_chunks_fresh_load_creates_chunks_and_embeddings(session: Session):
    manifest = "\n".join(
        [
            _line("c1", "content one"),
            _line("c2", "content two", "Ch1"),
        ]
    )
    s3 = FakeS3Client({"books/phb/chunks/chunks.ndjson": manifest})
    embedder = FakeEmbedClient()

    summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))

    assert summary == {
        "books": 1,
        "chunks_upserted": 2,
        "chunks_embedded": 2,
        "errors": 0,
    }

    chunks = session.execute(select(KnowledgeChunk)).scalars().all()
    assert {c.chunk_ref for c in chunks} == {"c1", "c2"}
    embeddings = session.execute(select(Embedding)).scalars().all()
    assert len(embeddings) == 2
    assert {e.embeddable_kind for e in embeddings} == {"chunk"}
    assert {e.model for e in embeddings} == {"voyage-4-nano"}
    assert {e.dim for e in embeddings} == {1024}


def test_load_chunks_truncates_oversized_embed_input(session: Session):
    """A chunk longer than EMBED_MAX_CHARS embeds a truncated input (the
    llama.cpp server 500s past its token window) while the stored chunk keeps
    its full content for retrieval."""
    giant = "spell table row " * 3000  # 48k chars, like the PHB'24 spell lists
    manifest = _line("c-giant", giant)
    s3 = FakeS3Client({"books/phb/chunks/chunks.ndjson": manifest})
    embedder = FakeEmbedClient()

    summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))

    assert summary["chunks_embedded"] == 1
    assert len(embedder.texts_seen) == 1
    assert len(embedder.texts_seen[0]) == inference.EMBED_MAX_CHARS
    chunk = session.execute(select(KnowledgeChunk)).scalars().one()
    assert len(chunk.content) == len(giant)


def test_load_chunks_persists_image_ref_and_derives_book_id_from_path(
    session: Session,
):
    manifest = "\n".join(
        [
            _line("txt", "A goblin lurks in the dark."),
            _line(
                "img",
                "A small green goblin with a spear.",
                "GOBLIN",
                image_ref=s3_uri("grimoire", "books/mm/raw/img/goblin.jpg"),
            ),
        ]
    )
    s3 = FakeS3Client({"books/mm/chunks/chunks.ndjson": manifest})
    _run(ingest.load_chunks(session, s3, FakeEmbedClient(), bucket="grimoire"))

    by_ref = {
        c.chunk_ref: c for c in session.execute(select(KnowledgeChunk)).scalars().all()
    }
    # book_id comes from the path segment, not the filename.
    assert by_ref["img"].book_id == "mm"
    assert by_ref["img"].image_ref == s3_uri("grimoire", "books/mm/raw/img/goblin.jpg")
    assert by_ref["txt"].image_ref is None


def test_load_chunks_idempotent_rerun_embeds_nothing(session: Session):
    manifest = "\n".join([_line("c1", "content one")])
    s3 = FakeS3Client({"books/phb/chunks/chunks.ndjson": manifest})
    embedder = FakeEmbedClient()

    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    chunk_count_before = len(session.execute(select(KnowledgeChunk)).scalars().all())
    embedding_count_before = len(session.execute(select(Embedding)).scalars().all())

    summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))

    assert summary["chunks_embedded"] == 0
    assert summary["errors"] == 0
    chunk_count_after = len(session.execute(select(KnowledgeChunk)).scalars().all())
    embedding_count_after = len(session.execute(select(Embedding)).scalars().all())
    assert chunk_count_after == chunk_count_before
    assert embedding_count_after == embedding_count_before


def test_load_chunks_changed_content_updates_and_reembeds(session: Session):
    s3 = FakeS3Client({"books/phb/chunks/chunks.ndjson": _line("c1", "content one")})
    embedder = FakeEmbedClient()
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))

    s3.manifests["books/phb/chunks/chunks.ndjson"] = _line("c1", "content one, revised")
    summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))

    assert summary["chunks_upserted"] == 1
    assert summary["chunks_embedded"] == 1

    chunk = session.execute(select(KnowledgeChunk)).scalars().one()
    assert chunk.content == "content one, revised"
    assert embedder.texts_seen == ["content one", "content one, revised"]

    # Replaced, not duplicated.
    assert _embedded(session) == [("c1", len("content one, revised"))]


@pytest.mark.parametrize("section", ["Old", "New"])
def test_load_chunks_embeds_changed_content_after_a_failed_run(
    session: Session, section
):
    key = "books/phb/chunks/chunks.ndjson"
    same = _line("c2", "same")
    s3 = FakeS3Client({key: "\n".join([_line("c1", "old", section_path="Old"), same])})
    embedder = FakeEmbedClient()
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    c1, c2 = session.exec(select(KnowledgeChunk.id).order_by(KnowledgeChunk.seq))
    # A second model has a vector of the old text too. The entities are other rows.
    for kind, row_id in (("chunk", c1), ("entity", c1), ("entity", c2)):
        session.add(
            Embedding(
                embeddable_kind=kind,
                embeddable_id=row_id,
                model="other",
                dim=1024,
                vector=[1.0] * 1024,
            )
        )
    session.commit()

    s3.manifests[key] = "\n".join([_line("c1", "revised", section_path=section), same])
    embedder.down = True
    with pytest.raises(httpx.ConnectError):
        _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    session.rollback()
    # Search still finds the chunk by its old vector.
    assert _embedded(session) == [("c1", 1), ("c1", 3), ("c2", 4)]

    embedder.down = False
    embedder.texts_seen.clear()
    summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    assert (summary["chunks_upserted"], summary["chunks_embedded"]) == (0, 1)
    assert embedder.texts_seen == ["revised"]
    assert _embedded(session) == [("c1", 1), ("c1", 7), ("c2", 4)]

    # The loader of the second model starts with the chunk that it cannot find yet.
    embedder.model = "other"
    embedder.texts_seen.clear()
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    assert embedder.texts_seen == ["same", "revised"]
    assert _embedded(session) == [("c1", 7), ("c1", 7), ("c2", 4), ("c2", 4)]
    marks = session.exec(select(Embedding.content_hash)).all()
    assert marks == [None] * 6


def test_load_chunks_marks_the_old_vector_in_the_commit_of_the_new_text(
    session: Session, monkeypatch
):
    key = "books/phb/chunks/chunks.ndjson"
    s3, embedder = FakeS3Client({key: _line("c1", "old")}), FakeEmbedClient()
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    s3.manifests[key] = _line("c1", "revised")
    embedder.down = True
    commit, seen = session.commit, []

    def commit_and_look():
        commit()
        text = session.exec(select(KnowledgeChunk.content)).one()
        seen.append((text, session.exec(select(Embedding.content_hash)).one()))

    monkeypatch.setattr(session, "commit", commit_and_look)
    with pytest.raises(httpx.ConnectError):
        _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    assert set(seen) == {("revised", ingest.STALE)}


def test_load_chunks_keeps_the_vector_after_a_metadata_change(session: Session):
    key = "books/phb/chunks/chunks.ndjson"
    s3 = FakeS3Client({key: _line("c1", "same", section_path="Old")})
    embedder = FakeEmbedClient()
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))

    s3.manifests[key] = _line("c1", "same", section_path="New")
    summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    assert (summary["chunks_upserted"], summary["chunks_embedded"]) == (1, 0)
    assert _embedded(session) == [("c1", 4)]


def test_load_chunks_embeds_the_rest_when_a_text_is_refused(session: Session, caplog):
    texts = ["x", "xx", "UNREADABLE", "xxxx", "UNREADABLE", "xxxxxx"]
    lines = [_line(f"c{i}", text) for i, text in enumerate(texts)]
    s3 = FakeS3Client({"books/phb/chunks/chunks.ndjson": "\n".join(lines)})
    embedder = FakeEmbedClient()
    embedder.refuses = "UNREADABLE"

    summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))

    assert (summary["chunks_embedded"], summary["errors"]) == (4, 2)
    assert _embedded(session) == [("c0", 1), ("c1", 2), ("c3", 4), ("c5", 6)]
    # The log names each refused chunk and does not hold its text.
    refused = session.exec(
        select(KnowledgeChunk.id)
        .where(KnowledgeChunk.content == "UNREADABLE")
        .order_by(KnowledgeChunk.seq)
    ).all()
    assert [message for message in caplog.messages if "refused" in message] == [
        f"The embedder refused {chunk}" for chunk in refused
    ]
    assert "UNREADABLE" not in caplog.text

    # A later run asks again, for those chunks only.
    embedder.refuses = None
    summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    assert (summary["chunks_embedded"], summary["errors"]) == (2, 0)
    assert [size for _, size in _embedded(session)] == [len(text) for text in texts]


def test_load_chunks_keeps_the_old_vector_of_a_refused_text(session: Session):
    key = "books/phb/chunks/chunks.ndjson"
    s3, embedder = FakeS3Client({key: _line("c1", "old")}), FakeEmbedClient()
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    s3.manifests[key] = _line("c1", "UNREADABLE")
    embedder.refuses = "UNREADABLE"
    # Each run asks again and counts it as an error.
    for _ in range(2):
        summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
        assert (summary["chunks_embedded"], summary["errors"]) == (0, 1)
        assert _embedded(session) == [("c1", 3)]


@pytest.mark.parametrize(
    ("length", "longest", "beginning"),
    [
        (9_000, 8_999, 6_000),
        (9_000, 5_999, 3_000),
        (9_000, 2_999, 1_500),
        (9_000, 1_499, None),
        # A size that takes the whole text is no beginning.
        (6_000, 5_999, 3_000),
        (3_001, 3_000, 3_000),
        (1_500, 1_499, None),
    ],
)
def test_load_chunks_uses_the_beginning_until_the_embedder_takes_the_text(
    session: Session, length, longest, beginning
):
    key = "books/phb/chunks/chunks.ndjson"
    text = "".join(map(str, range(9_000)))[:length]
    s3 = FakeS3Client({key: "\n".join([_line("c1", text), _line("c2", "xx")])})
    embedder = FakeEmbedClient()
    embedder.longest = longest

    summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    found = [("c1", beginning), ("c2", 2)] if beginning else [("c2", 2)]
    assert (summary["chunks_embedded"], summary["errors"]) == (len(found), 1)
    assert _embedded(session) == found
    seen = {"xx", "Grimoire"} | ({text[:beginning]} if beginning else set())
    assert set(embedder.texts_seen) == seen

    # Each later run asks for the whole text, and once more after the test word. It
    # asks for a beginning only if that is longer than the stored one.
    embedder.requests.clear()
    summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    assert (summary["chunks_embedded"], summary["errors"]) == (0, 1)
    assert _embedded(session) == found
    asked = [length]
    asked += [size for size in ingest.CUTS if length > size > (beginning or 0)]
    assert embedder.requests == [
        [size] for text in asked for size in (text, len("Grimoire"), text)
    ]

    embedder.longest = length
    summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    assert (summary["chunks_embedded"], summary["errors"]) == (1, 0)
    assert _embedded(session) == [("c1", length), ("c2", 2)]
    embedder.requests.clear()
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    assert embedder.requests == []


def test_load_chunks_keeps_the_longest_beginning(session: Session):
    """A fault left the shortest one, and a later fault takes nothing away."""
    s3 = FakeS3Client({"books/phb/chunks/chunks.ndjson": _line("c1", "x" * 9_000)})
    embedder = FakeEmbedClient()
    for longest, beginning in (
        (2_000, 1_500),
        (3_500, 3_000),
        (1_000, 3_000),
        (8_000, 6_000),
        (2_000, 6_000),
    ):
        embedder.longest = longest
        summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
        assert summary["errors"] == 1
        assert _embedded(session) == [("c1", beginning)]
        mark = session.exec(select(Embedding.content_hash)).one()
        assert mark == f"{ingest.CUT}{beginning}"


def test_load_chunks_replaces_the_beginning_of_an_older_text(session: Session):
    key = "books/phb/chunks/chunks.ndjson"
    s3 = FakeS3Client({key: _line("c1", "x" * 9_000)})
    embedder = FakeEmbedClient()
    embedder.longest = 7_000
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    assert _embedded(session) == [("c1", 6_000)]

    s3.manifests[key] = _line("c1", "y" * 9_000)
    embedder.longest = 2_000
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    assert _embedded(session) == [("c1", 1_500)]

    embedder.longest = 9_000
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    assert _embedded(session) == [("c1", 9_000)]


def test_load_chunks_starts_with_the_chunks_that_search_cannot_find(session: Session):
    # The insert order, the names and the vector ids all go against the reading order.
    for number, (book, seq, mark) in enumerate(
        [
            ("b", 1, None),
            ("b", 0, None),
            ("a", 4, None),
            ("b", 2, ingest.STALE),
            ("a", 3, ingest.STALE),
            ("a", 2, ingest.STALE),
            ("a", 1, "cut1500"),
            ("a", 0, "cut6000"),
        ]
    ):
        chunk = KnowledgeChunk(
            book_id=book, chunk_ref=f"c{9 - seq}", content=f"{book}{seq}", seq=seq
        )
        session.add(chunk)
        session.flush()
        if mark:
            session.add(
                Embedding(
                    id=f"00000000-0000-0000-0000-{99 - number:012}",
                    embeddable_kind="chunk",
                    embeddable_id=chunk.id,
                    model="m",
                    dim=1024,
                    vector=[1.0] * 1024,
                    content_hash=mark,
                )
            )
    session.commit()

    texts, cut = ingest._texts_to_embed(session, {"a", "b"}, "m")
    assert list(texts.values()) == ["a4", "b0", "b1", "a2", "a3", "b2", "a0", "a1"]
    lengths = {texts[chunk_id]: length for chunk_id, length in cut.items()}
    assert lengths == {"a0": 6_000, "a1": 1_500}


def test_the_marks_are_the_words_in_the_database():
    # With other words the loader forgets the marks that the last version stored.
    assert (ingest.STALE, ingest.CUT) == ("stale", "cut")


def test_load_chunks_does_not_store_the_vector_of_an_older_text(session: Session):
    """Another run commits a newer text while the request with the older one is open."""
    key = "books/phb/chunks/chunks.ndjson"
    s3 = FakeS3Client({key: "\n".join([_line("c1", "second"), _line("c2", "same")])})

    class Client(FakeEmbedClient):
        async def embed_batch(self, texts, *, final=None):
            newer, _ = ingest.parse_manifest_lines(
                "phb", [_line("c1", "the third text")]
            )
            ingest._upsert_book_chunks(session, "phb", newer)
            return await super().embed_batch(texts, final=final)

    summary = _run(ingest.load_chunks(session, s3, Client(), bucket="grimoire"))
    assert (summary["chunks_embedded"], summary["errors"]) == (1, 0)
    assert _embedded(session) == [("c2", 4)]

    s3.manifests[key] = _line("c1", "the third text")
    _run(ingest.load_chunks(session, s3, FakeEmbedClient(), bucket="grimoire"))
    assert _embedded(session) == [("c1", len("the third text")), ("c2", 4)]


def test_load_chunks_compares_the_whole_text(session: Session):
    """The newer text has the same length and the same beginning."""
    old, new = "x" * 2_000 + "old", "x" * 2_000 + "new"

    class Client(FakeEmbedClient):
        async def embed_batch(self, texts, *, final=None):
            newer, _ = ingest.parse_manifest_lines("phb", [_line("c1", new)])
            ingest._upsert_book_chunks(session, "phb", newer)
            return await super().embed_batch(texts, final=final)

    s3 = FakeS3Client({"books/phb/chunks/chunks.ndjson": _line("c1", old)})
    summary = _run(ingest.load_chunks(session, s3, Client(), bucket="grimoire"))
    assert summary["chunks_embedded"] == 0
    assert _embedded(session) == []


def test_load_chunks_marks_a_beginning_that_replaces_a_whole_vector(session: Session):
    """Another run stores the whole vector while the tries of this run fail."""

    class Client(FakeEmbedClient):
        async def embed_batch(self, texts, *, final=None):
            if len(texts[0]) == 9_000:
                chunk = session.exec(select(KnowledgeChunk.id)).one()
                whole = {chunk: [9_000.0] * 1024}
                ingest.upsert_embedding_batch(session, self.model, "chunk", whole)
                raise httpx.ReadTimeout("slow")
            return await super().embed_batch(texts, final=final)

    s3 = FakeS3Client({"books/phb/chunks/chunks.ndjson": _line("c1", "x" * 9_000)})
    _run(ingest.load_chunks(session, s3, Client(), bucket="grimoire"))
    _run(ingest.load_chunks(session, s3, FakeEmbedClient(), bucket="grimoire"))
    assert _embedded(session) == [("c1", 9_000)]


def test_load_chunks_commits_the_accepted_part_of_a_split_request(
    session: Session, monkeypatch
):
    """The server refuses a request of 8, takes its first half and goes away."""

    class Client(FakeEmbedClient):
        refuses = "text 7"

        async def embed_batch(self, texts, *, final=None):
            self.down = len(self.texts_seen) > 4
            return await super().embed_batch(texts, final=final)

    # SQLite keeps each savepoint after a rollback, so the test looks at the commits.
    commit, committed = session.commit, []

    def commit_and_look():
        commit()
        committed.append([ref for ref, _ in _embedded(session)])

    monkeypatch.setattr(session, "commit", commit_and_look)
    lines = [_line(f"c{i}", f"text {i}") for i in range(8)]
    s3 = FakeS3Client({"books/phb/chunks/chunks.ndjson": "\n".join(lines)})
    with pytest.raises(httpx.ConnectError):
        _run(ingest.load_chunks(session, s3, Client(), bucket="grimoire"))
    assert committed == [[], ["c0", "c1", "c2", "c3"]]


def test_load_chunks_bad_lines_counted_valid_lines_still_loaded(session: Session):
    manifest = "\n".join(
        [
            "{not valid json",
            _line("c1", "good content"),
            '{"chunk_ref": "c2"}',  # missing content
        ]
    )
    s3 = FakeS3Client({"books/phb/chunks/chunks.ndjson": manifest})
    embedder = FakeEmbedClient()

    summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))

    assert summary["errors"] == 2
    assert summary["chunks_upserted"] == 1
    chunks = session.execute(select(KnowledgeChunk)).scalars().all()
    assert [c.chunk_ref for c in chunks] == ["c1"]


def test_load_chunks_two_books_in_one_run(session: Session):
    s3 = FakeS3Client(
        {
            "books/phb/chunks/chunks.ndjson": _line("c1", "phb content"),
            "books/dmg/chunks/chunks.ndjson": _line("c1", "dmg content"),
        }
    )
    embedder = FakeEmbedClient()

    summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))

    assert summary["books"] == 2
    assert summary["chunks_upserted"] == 2
    assert summary["chunks_embedded"] == 2

    chunks = session.execute(select(KnowledgeChunk)).scalars().all()
    # Same chunk_ref across two books is not a collision -- unique key is
    # (book_id, chunk_ref).
    assert {(c.book_id, c.chunk_ref) for c in chunks} == {
        ("phb", "c1"),
        ("dmg", "c1"),
    }


# --- seq (reading order) + book metadata ---------------------------------


def test_load_chunks_assigns_seq_from_line_order(session: Session):
    manifest = "\n".join([_line("c1", "one"), _line("c2", "two"), _line("c3", "three")])
    s3 = FakeS3Client({"books/phb/chunks/chunks.ndjson": manifest})
    _run(ingest.load_chunks(session, s3, FakeEmbedClient(), bucket="grimoire"))

    by_ref = {
        c.chunk_ref: c for c in session.execute(select(KnowledgeChunk)).scalars().all()
    }
    assert (by_ref["c1"].seq, by_ref["c2"].seq, by_ref["c3"].seq) == (0, 1, 2)


def test_load_chunks_seq_rewritten_on_reorder_without_reembedding(session: Session):
    # First load: c1, c2. Re-upload with the order swapped and a new line
    # inserted. seq must follow the new NDJSON order even for unchanged content,
    # and a pure reorder must not re-embed.
    s3 = FakeS3Client(
        {
            "books/phb/chunks/chunks.ndjson": "\n".join(
                [_line("c1", "one"), _line("c2", "two")]
            )
        }
    )
    embedder = FakeEmbedClient()
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))

    s3.manifests["books/phb/chunks/chunks.ndjson"] = "\n".join(
        [_line("c2", "two"), _line("new", "new content"), _line("c1", "one")]
    )
    summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))

    by_ref = {
        c.chunk_ref: c for c in session.execute(select(KnowledgeChunk)).scalars().all()
    }
    assert by_ref["c2"].seq == 0
    assert by_ref["new"].seq == 1
    assert by_ref["c1"].seq == 2
    # Only the brand-new chunk is upserted/embedded; the two reordered ones are
    # a pure seq shift (not counted as upserts, not re-embedded).
    assert summary["chunks_upserted"] == 1
    assert embedder.texts_seen == ["one", "two", "new content"]


def test_load_chunks_seq_global_across_multiple_manifests(session: Session):
    # A book split across two manifest files must get one contiguous seq
    # sequence over both (sorted key order), not a 0-based restart per file --
    # otherwise seq collides within the book and the reader's ordering breaks.
    s3 = FakeS3Client(
        {
            "books/mm/chunks/chunks-001.ndjson": "\n".join(
                [_line("a1", "one"), _line("a2", "two")]
            ),
            "books/mm/chunks/chunks-002.ndjson": "\n".join(
                [_line("b1", "three"), _line("b2", "four")]
            ),
        }
    )
    summary = _run(
        ingest.load_chunks(session, s3, FakeEmbedClient(), bucket="grimoire")
    )
    assert summary["books"] == 1

    by_ref = {
        c.chunk_ref: c for c in session.execute(select(KnowledgeChunk)).scalars().all()
    }
    assert by_ref["a1"].seq == 0
    assert by_ref["a2"].seq == 1
    assert by_ref["b1"].seq == 2
    assert by_ref["b2"].seq == 3
    # Every seq within the book is distinct.
    seqs = [c.seq for c in by_ref.values()]
    assert len(set(seqs)) == len(seqs)


def test_load_chunks_upserts_book_row_once(session: Session):
    s3 = FakeS3Client({"books/mm/chunks/chunks.ndjson": _line("c1", "one")})
    embedder = FakeEmbedClient()
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))

    book = session.get(Book, "mm")
    assert book is not None
    # display_name defaults to the title-cased id until renamed.
    assert book.display_name == "Mm"

    # A rename must survive a re-upload (the loader never clobbers display_name).
    book.display_name = "Monster Manual"
    session.add(book)
    session.commit()
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    assert session.get(Book, "mm").display_name == "Monster Manual"


def test_load_chunks_none_hierarchy_never_clobbers_backfilled_value(
    session: Session,
):
    # The original books' NDJSONs predate hierarchy baking, so a scheduled
    # loader re-run carries section_hierarchy=None for every chunk. That None
    # must not erase a breadcrumb the backfill job wrote (it did exactly that
    # on 2026-07-06, wiping the corpus-wide backfill mid extraction run).
    s3 = FakeS3Client({"books/cos/chunks/chunks.ndjson": _line("c1", "one")})
    embedder = FakeEmbedClient()
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))

    chunk = session.execute(select(KnowledgeChunk)).scalars().one()
    assert chunk.section_hierarchy is None
    chunk.section_hierarchy = "Chapter 4: Castle Ravenloft > K37. Study"
    session.add(chunk)
    session.commit()

    # Re-run over the same hierarchy-less NDJSON: the stored breadcrumb wins.
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    chunk = session.execute(select(KnowledgeChunk)).scalars().one()
    assert chunk.section_hierarchy == "Chapter 4: Castle Ravenloft > K37. Study"

    # A re-uploaded NDJSON that actually carries a hierarchy still updates it.
    s3 = FakeS3Client(
        {
            "books/cos/chunks/chunks.ndjson": _line(
                "c1", "one", section_hierarchy="Chapter 4 > K37. Study (rev)"
            )
        }
    )
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    chunk = session.execute(select(KnowledgeChunk)).scalars().one()
    assert chunk.section_hierarchy == "Chapter 4 > K37. Study (rev)"


def test_load_chunks_default_display_name_title_cases_hyphenated_id(
    session: Session,
):
    # A hyphenated id title-cases to a human-friendly default (not clobbered
    # here since this is a fresh book row, unlike the rename check above).
    s3 = FakeS3Client({"books/monster-manual/chunks/chunks.ndjson": _line("c1", "one")})
    embedder = FakeEmbedClient()
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))

    book = session.get(Book, "monster-manual")
    assert book is not None
    assert book.display_name == "Monster Manual"


# --- embed batching + self-heal ------------------------------------------


def test_load_chunks_reembeds_chunks_missing_embedding(session: Session):
    # A prior run loaded the chunk but its embed step failed, leaving a chunk
    # with no vector. A plain re-run over unchanged data must self-heal it.
    s3 = FakeS3Client({"books/phb/chunks/chunks.ndjson": _line("c1", "content one")})
    embedder = FakeEmbedClient()
    _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    assert len(session.execute(select(Embedding)).scalars().all()) == 1

    for e in session.execute(select(Embedding)).scalars().all():
        session.delete(e)
    # A run of another prefix embeds the chunks of this book.
    session.add(KnowledgeChunk(book_id="dmg", chunk_ref="c1", content="other book"))
    session.commit()

    # The content is unchanged, so only the missing vector makes the run embed it.
    summary = _run(ingest.load_chunks(session, s3, embedder, bucket="grimoire"))
    assert summary["chunks_embedded"] == 1
    assert len(session.execute(select(Embedding)).scalars().all()) == 1
