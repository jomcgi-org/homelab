"""Unit tests for grimoire/library.py and the Library/reader endpoints.

File-backed SQLite + a minimal FastAPI app mounting only the grimoire router,
mirroring the schema-stripping + ``app.dependency_overrides[get_session]``
pattern in router_test.py / entities_test.py. Aggregations are asserted both
directly (calling library.*) and through the HTTP endpoints.
"""

from __future__ import annotations

from urllib.parse import urlunsplit

from types import SimpleNamespace

import pytest
from grimoire.admission import COOKIE, signed_expiry
from grimoire.db import get_session
from fastapi import FastAPI
from fastapi.testclient import TestClient
from sqlmodel import Session, SQLModel, create_engine

from grimoire import library
from grimoire.extract import current_extraction_key
from grimoire.models import (
    Book,
    ChunkEntityMention,
    ChunkExtraction,
    Entity,
    KnowledgeChunk,
)
from grimoire.router_public import router


@pytest.fixture(name="session")
def session_fixture(tmp_path):
    engine = create_engine(
        f"sqlite:///{tmp_path / 'grimoire-library.db'}",
        connect_args={"check_same_thread": False},
    )
    original_schemas = {}
    for table in SQLModel.metadata.tables.values():
        if table.schema is not None:
            original_schemas[table.name] = table.schema
            table.schema = None
    try:
        SQLModel.metadata.create_all(engine)
        with Session(engine) as session:
            yield session
    finally:
        for table in SQLModel.metadata.tables.values():
            if table.name in original_schemas:
                table.schema = original_schemas[table.name]


@pytest.fixture(name="client")
def client_fixture(session, monkeypatch):
    app = FastAPI()
    app.include_router(router)
    app.dependency_overrides[get_session] = lambda: session

    monkeypatch.setenv("GRIMOIRE_ADMISSION_KEY", "test-key")
    client = TestClient(app, base_url="https://testserver")
    client.cookies.set(COOKIE, signed_expiry(9999999999, "test-key"))
    yield client
    app.dependency_overrides.clear()


def _chunk(
    session,
    *,
    book_id,
    chunk_ref,
    content,
    seq,
    section_path=None,
    section_hierarchy=None,
    image_ref=None,
):
    row = KnowledgeChunk(
        book_id=book_id,
        chunk_ref=chunk_ref,
        content=content,
        section_path=section_path,
        section_hierarchy=section_hierarchy,
        image_ref=image_ref,
        seq=seq,
    )
    session.add(row)
    session.commit()
    session.refresh(row)
    return row


def seed_book(session):
    """One book, four chunks across two sections (one image chunk), two entities
    mentioned, partial extraction coverage under the live model+prompt."""
    session.add(Book(id="mm", display_name="Monster Manual", copyrighted_content=False))
    c0 = _chunk(
        session,
        book_id="mm",
        chunk_ref="r0",
        content="Aboleths are ancient aberrations. " * 10,
        seq=0,
        section_path="Monsters/Aboleth",
    )
    c1 = _chunk(
        session,
        book_id="mm",
        chunk_ref="r1",
        content="The aboleth's tentacle attack.",
        seq=1,
        section_path="Monsters/Aboleth",
    )
    c2 = _chunk(
        session,
        book_id="mm",
        chunk_ref="r2",
        content="Illustration caption: an aboleth lurking.",
        seq=2,
        section_path="Monsters/Aboleth",
        image_ref=urlunsplit(("s3", "example.invalid", "/sample.png", "", "")),
    )
    c3 = _chunk(
        session,
        book_id="mm",
        chunk_ref="r3",
        content="Beholders float and glare.",
        seq=3,
        section_path="Monsters/Beholder",
    )

    aboleth = Entity(id="e-aboleth", entity_type="creature", name="Aboleth")
    beholder = Entity(id="e-beholder", entity_type="creature", name="Beholder")
    session.add_all([aboleth, beholder])
    session.add_all(
        [
            ChunkEntityMention(
                chunk_id=c0.id, entity_id="e-aboleth", mention_text="Aboleth"
            ),
            ChunkEntityMention(
                chunk_id=c1.id, entity_id="e-aboleth", mention_text="aboleth"
            ),
            ChunkEntityMention(
                chunk_id=c3.id, entity_id="e-beholder", mention_text="Beholder"
            ),
        ]
    )

    # Extraction coverage: mark c0 and c1 done under the live (model, version).
    model, prompt_version = current_extraction_key()
    session.add_all(
        [
            ChunkExtraction(
                chunk_id=c0.id, model=model, prompt_version=prompt_version, status="ok"
            ),
            ChunkExtraction(
                chunk_id=c1.id,
                model=model,
                prompt_version=prompt_version,
                status="empty",
            ),
            # A stale-key marker must NOT count toward coverage.
            ChunkExtraction(
                chunk_id=c3.id, model="old/model", prompt_version="v0", status="ok"
            ),
        ]
    )
    session.commit()
    return SimpleNamespace(
        c0=c0, c1=c1, c2=c2, c3=c3, aboleth=aboleth, beholder=beholder
    )


class TestListBooks:
    def test_coverage_counts(self, session, client):
        seed = seed_book(session)
        body = client.get("/api/grimoire/books").json()
        assert len(body) == 1
        book = body[0]
        assert book["book_id"] == "mm"
        assert book["display_name"] == "Monster Manual"
        # book_kind is derived from the slug; the "mm" test slug is unmapped.
        assert book["book_kind"] is None
        assert book["chunk_count"] == 4
        assert book["image_count"] == 1
        # c0 (ok) + c1 (empty) under the live key; the stale-key c3 excluded.
        assert book["extracted_count"] == 2
        assert book["entity_count"] == 2
        assert book["latest_chunk_at"] is not None
        assert book["last_loaded_at"] is not None
        # Only image chunk is c2 (seq 2, below _COVER_MIN_SEQ): falls back to it.
        assert book["cover_chunk_id"] == seed.c2.id


class TestCoverChunk:
    def test_no_images_yields_none_cover(self, session, client):
        session.add(Book(id="empty-book", display_name="No Pictures"))
        session.add(
            KnowledgeChunk(
                book_id="empty-book", chunk_ref="r0", content="Just words.", seq=0
            )
        )
        session.commit()
        body = client.get("/api/grimoire/books").json()
        book = next(b for b in body if b["book_id"] == "empty-book")
        assert book["cover_chunk_id"] is None

    def test_prefers_seq_at_or_past_min_over_earlier_image(self, session, client):
        """An image at seq 1 (front matter) loses to a later image at seq 5,
        even though seq 1 comes first in reading order."""
        session.add(Book(id="illustrated", display_name="Illustrated Tome"))
        front_matter = _chunk(
            session,
            book_id="illustrated",
            chunk_ref="r1",
            content="Title page scan.",
            seq=1,
            image_ref=urlunsplit(("s3", "example.invalid", "/sample.png", "", "")),
        )
        art = _chunk(
            session,
            book_id="illustrated",
            chunk_ref="r5",
            content="A proper illustration.",
            seq=5,
            image_ref=urlunsplit(("s3", "example.invalid", "/sample.png", "", "")),
        )
        body = client.get("/api/grimoire/books").json()
        book = next(b for b in body if b["book_id"] == "illustrated")
        assert book["cover_chunk_id"] == art.id
        assert book["cover_chunk_id"] != front_matter.id

    def test_falls_back_to_earliest_image_when_none_past_min_seq(self, session, client):
        session.add(Book(id="only-front-matter", display_name="Sparse Tome"))
        only_image = _chunk(
            session,
            book_id="only-front-matter",
            chunk_ref="r1",
            content="The only art in this book, alas.",
            seq=1,
            image_ref=urlunsplit(("s3", "example.invalid", "/sample.png", "", "")),
        )
        body = client.get("/api/grimoire/books").json()
        book = next(b for b in body if b["book_id"] == "only-front-matter")
        assert book["cover_chunk_id"] == only_image.id


class TestSections:
    def test_ordered_by_reading_order(self, session, client):
        """seed_book sets only section_path (no section_hierarchy), so every
        chunk falls back to splitting it on "/", collapsing "Monsters/Aboleth"
        and "Monsters/Beholder" under a shared "Monsters" chapter node."""
        seed = seed_book(session)
        body = client.get("/api/grimoire/books/mm/sections").json()
        assert [s["section_path"] for s in body] == [
            "Monsters",
            "Monsters > Aboleth",
            "Monsters > Beholder",
        ]
        chapter, aboleth, beholder = body
        assert chapter["depth"] == 0
        assert chapter["parent_path"] is None
        # The chapter node has no chunks tagged with its OWN full breadcrumb
        # (nothing is section_path="Monsters" alone), but still gets a
        # first_chunk_id (the earliest descendant chunk) so it's clickable.
        assert chapter["chunk_count"] == 0
        assert chapter["first_chunk_id"] == seed.c0.id

        assert aboleth["title"] == "Aboleth"
        assert aboleth["depth"] == 1
        assert aboleth["parent_path"] == "Monsters"
        assert aboleth["chunk_count"] == 3
        assert aboleth["image_count"] == 1
        assert aboleth["first_chunk_id"] == seed.c0.id
        assert aboleth["raw_section_paths"] == ["Monsters/Aboleth"]

        assert beholder["title"] == "Beholder"
        assert beholder["first_chunk_id"] == seed.c3.id

    def test_nests_from_section_hierarchy_when_present(self, session, client):
        """A chunk with section_hierarchy set is grouped by its full breadcrumb
        (split on " > "), not by section_path, and can nest deeper than two
        levels."""
        session.add(Book(id="deep", display_name="Deep Book"))
        c0 = _chunk(
            session,
            book_id="deep",
            chunk_ref="d0",
            content="Vulnerability details.",
            seq=0,
            section_path="Chapter 3/Armor",
            section_hierarchy="Chapter 3: Magic Items > Armor > Armor of Vulnerability",
        )
        body = client.get("/api/grimoire/books/deep/sections").json()
        assert [s["section_path"] for s in body] == [
            "Chapter 3: Magic Items",
            "Chapter 3: Magic Items > Armor",
            "Chapter 3: Magic Items > Armor > Armor of Vulnerability",
        ]
        leaf = body[2]
        assert leaf["title"] == "Armor of Vulnerability"
        assert leaf["depth"] == 2
        assert leaf["parent_path"] == "Chapter 3: Magic Items > Armor"
        assert leaf["first_chunk_id"] == c0.id
        # raw_section_paths tracks the chunk-level column for the reader's
        # scroll-highlight match, independent of the section_hierarchy nesting.
        assert leaf["raw_section_paths"] == ["Chapter 3/Armor"]

    def test_falls_back_per_chunk_when_hierarchy_missing(self, session, client):
        """Within one book, chunks with section_hierarchy nest by breadcrumb
        while chunks missing it (pre-backfill) fall back to section_path,
        matching the mixed-coverage case (e.g. monster-manual, 1222/2028)."""
        session.add(Book(id="mixed", display_name="Mixed Coverage"))
        with_hierarchy = _chunk(
            session,
            book_id="mixed",
            chunk_ref="m0",
            content="Has hierarchy.",
            seq=0,
            section_path="Ch1/Intro",
            section_hierarchy="Chapter 1 > Introduction",
        )
        without_hierarchy = _chunk(
            session,
            book_id="mixed",
            chunk_ref="m1",
            content="Missing hierarchy.",
            seq=1,
            section_path="Ch2/Setup",
            section_hierarchy=None,
        )
        body = client.get("/api/grimoire/books/mixed/sections").json()
        paths = [s["section_path"] for s in body]
        assert "Chapter 1 > Introduction" in paths
        assert "Ch2 > Setup" in paths
        by_path = {s["section_path"]: s for s in body}
        assert (
            by_path["Chapter 1 > Introduction"]["first_chunk_id"] == with_hierarchy.id
        )
        assert by_path["Ch2 > Setup"]["first_chunk_id"] == without_hierarchy.id


class TestReadBook:
    def test_full_content_and_image_url(self, session, client):
        seed = seed_book(session)
        page = client.get("/api/grimoire/books/mm/read").json()
        assert [c["seq"] for c in page["items"]] == [0, 1, 2, 3]
        assert page["next_cursor"] is None
        first = page["items"][0]
        # Full content, not the 200-char list preview.
        assert first["content"] == seed.c0.content
        assert len(first["content"]) > 200
        assert first["image_url"] is None
        img = page["items"][2]
        assert img["kind"] == "image"
        assert img["image_url"] == f"/api/grimoire/chunks/{img['id']}/image"
        for payload in (page, client.get(f"/api/grimoire/chunks/{img['id']}").json()):
            for private in ("image_key", "sample.png", "/img/"):
                assert private not in str(payload)

    def test_keyset_pagination(self, session, client):
        seed_book(session)
        first = client.get("/api/grimoire/books/mm/read?limit=3").json()
        assert [c["seq"] for c in first["items"]] == [0, 1, 2]
        assert first["next_cursor"] == "2"
        second = client.get(
            f"/api/grimoire/books/mm/read?limit=3&cursor={first['next_cursor']}"
        ).json()
        assert [c["seq"] for c in second["items"]] == [3]
        assert second["next_cursor"] is None

    def test_malformed_image_ref_degrades_to_no_key(self):
        assert library._image_object_key(None) is None
        assert library._image_object_key("https://x/y.png") is None
        assert (
            library._image_object_key(urlunsplit(("s3", "example.invalid", "", "", "")))
            is None
        )


S3_SETTINGS = (
    "AWS_ENDPOINT_URL",
    "AWS_REGION",
    "AWS_ACCESS_KEY_ID",
    "AWS_SECRET_ACCESS_KEY",
)
IMAGE_KEY = "books/sample-book/raw/img/a.png"
NO_STORE = "private, no-store"


class FakeBucket:
    """One Garage bucket behind one key pair: any other bucket name fails."""

    def __init__(self, name):
        self.name = name
        self.objects = {}
        self.gets = []
        self.puts = []

    def get_object(self, *, Bucket, Key):
        from io import BytesIO

        from botocore.exceptions import ClientError
        from botocore.response import StreamingBody

        assert Bucket == self.name
        self.gets.append(Key)
        if Key not in self.objects:
            raise ClientError({"Error": {"Code": "NoSuchKey"}}, "GetObject")
        data = self.objects[Key]
        return {
            "Body": StreamingBody(BytesIO(data), len(data)),
            "ContentLength": len(data),
        }

    def put_object(self, *, Bucket, Key, Body, ContentType):
        assert Bucket == self.name and Key.startswith("derivatives/")
        assert ContentType == "image/webp"
        self.puts.append(Key)
        self.objects[Key] = Body


def picture(width, height=100, mode="RGB", fmt="PNG", **save):
    from io import BytesIO

    from PIL import Image

    out = BytesIO()
    Image.new(mode, (width, height)).save(out, fmt, **save)
    return out.getvalue()


def image_chunk(session, ref=None, book="hb", copyrighted=False):
    """An image chunk of a new book. The row names the hub bucket."""
    if book is not None:
        session.add(Book(id=book, display_name="B", copyrighted_content=copyrighted))
    if ref is None:
        ref = urlunsplit(("s3", "grimoire", "/" + IMAGE_KEY, "", ""))
    chunk = _chunk(
        session,
        book_id=book or "ghost",
        chunk_ref="i0",
        content="A map.",
        seq=0,
        image_ref=ref,
    )
    return f"/api/grimoire/chunks/{chunk.id}/image"


@pytest.fixture(name="buckets")
def buckets_fixture(monkeypatch):
    from grimoire import images

    corpus = FakeBucket("grimoire-private")
    derivatives = FakeBucket("grimoire-derivatives")
    monkeypatch.setenv("BUCKET", corpus.name)
    monkeypatch.setenv("DERIVATIVES_BUCKET", derivatives.name)
    monkeypatch.setattr(images, "storage", lambda: corpus)
    monkeypatch.setattr(images, "derivative_storage", lambda: derivatives)
    return SimpleNamespace(corpus=corpus, derivatives=derivatives)


def size_of(response):
    from io import BytesIO

    from PIL import Image

    assert response.status_code == 200
    assert response.headers["content-type"] == "image/webp"
    assert response.headers["cache-control"] == NO_STORE
    return Image.open(BytesIO(response.content)).size


def width_of(response):
    return size_of(response)[0]


def refused(response, buckets):
    """A 404 that says no-store and stores no derivative."""
    assert response.status_code == 404
    assert response.json() == {"detail": "image not found"}
    assert response.headers["cache-control"] == NO_STORE
    assert not buckets.derivatives.puts
    return True


def test_private_image_cache(session, client, buckets):
    seed = seed_book(session)
    url = image_chunk(session)
    assert refused(client.get(url), buckets)
    text = client.get(f"/api/grimoire/chunks/{seed.c0.id}/image")
    assert refused(text, buckets)
    # The row names the hub bucket; the object is in the configured bucket.
    buckets.corpus.objects[IMAGE_KEY] = picture(2000)
    for count, (preset, width) in enumerate([("display", 1920), ("full", 2000)], 1):
        path = f"{url}?preset={preset}"
        response = client.get(path)
        assert width_of(response) == width
        assert client.get(path).content == response.content
        # Made on the first request, read from the store on the second.
        assert len(buckets.derivatives.puts) == count
    assert not buckets.corpus.puts
    assert client.get(f"{url}?preset=thumb").status_code == 422


def test_image_ref_bucket_name_is_not_trusted(session, client, buckets):
    url = image_chunk(
        session, urlunsplit(("s3", "other-bucket", "/" + IMAGE_KEY, "", ""))
    )
    buckets.corpus.objects[IMAGE_KEY] = picture(10)
    assert width_of(client.get(url)) == 10
    assert buckets.corpus.gets == [IMAGE_KEY]


@pytest.mark.parametrize(
    "path",
    [
        "/books/../derivatives/display/a.webp",
        "/books/sample-book/../../other/a.png",
        "/books/sample-book/raw/img/a.png?versionId=1",
        "/books/sample-book/raw/img/a.png#part",
        "/campaigns/c1/handouts/a.png",
        "/derivatives/display/a.webp",
        "/sample.png",
    ],
)
def test_hostile_image_ref_is_404_before_storage(session, client, buckets, path):
    url = image_chunk(session, "s3" + "://" + "grimoire" + path)
    assert refused(client.get(url), buckets)
    assert not buckets.corpus.gets and not buckets.derivatives.gets


def test_original_over_the_byte_cap_is_404(session, client, buckets, monkeypatch):
    from grimoire import images

    url = image_chunk(session)
    data = picture(10)
    buckets.corpus.objects[IMAGE_KEY] = data
    monkeypatch.setattr(images, "MAX_SOURCE_BYTES", len(data) - 1)
    assert refused(client.get(url), buckets)
    # A store that states no length: the read itself stops at the cap.
    get = buckets.corpus.get_object
    monkeypatch.setattr(
        buckets.corpus, "get_object", lambda **kw: {"Body": get(**kw)["Body"]}
    )
    assert refused(client.get(url), buckets)
    monkeypatch.setattr(images, "MAX_SOURCE_BYTES", len(data))
    assert width_of(client.get(url)) == 10


@pytest.mark.parametrize("size", [(8000, 5001), (12000, 8000)])
def test_original_over_the_pixel_cap_is_404(session, client, buckets, size):
    """40 megapixels is the cap. The larger size also trips Pillow's warning."""
    from grimoire import images

    assert images.MAX_SOURCE_PIXELS == 40_000_000
    assert images.MAX_SOURCE_BYTES == 32 * 1024 * 1024
    url = image_chunk(session)
    buckets.corpus.objects[IMAGE_KEY] = picture(*size, mode="1")
    assert refused(client.get(url), buckets)


def test_bomb_warning_is_an_error():
    from grimoire import images

    Image, _ = images._pillow()
    with pytest.raises(Image.DecompressionBombWarning):
        Image.open(__import__("io").BytesIO(picture(12000, 8000, mode="1")))


@pytest.mark.parametrize(
    "data",
    [
        b"not an image",
        b"",
        picture(10)[:60],
        picture(10, fmt="BMP"),
        picture(10, fmt="TIFF"),
    ],
    ids=["text", "empty", "truncated", "bmp", "tiff"],
)
def test_unreadable_image_is_404_and_is_not_stored(session, client, buckets, data):
    url = image_chunk(session)
    buckets.corpus.objects[IMAGE_KEY] = data
    assert refused(client.get(url), buckets)


@pytest.mark.parametrize("error", [SyntaxError, EOFError, __import__("struct").error])
def test_any_decode_error_is_404(session, client, buckets, monkeypatch, error):
    from PIL import ImageOps

    def broken(image):
        raise error("corrupt")

    url = image_chunk(session)
    buckets.corpus.objects[IMAGE_KEY] = picture(10)
    monkeypatch.setattr(ImageOps, "exif_transpose", broken)
    assert refused(client.get(url), buckets)


def test_exif_orientation_is_applied_before_the_resize(
    session, client, buckets, monkeypatch
):
    from PIL import Image

    from grimoire import images

    exif = Image.Exif()
    exif[0x0112] = 6  # rotate 90 degrees
    url = image_chunk(session)
    buckets.corpus.objects[IMAGE_KEY] = picture(400, 100, fmt="JPEG", exif=exif)
    assert size_of(client.get(url)) == (100, 400)
    monkeypatch.setattr(images, "MAX_FULL_PIXELS", 10_000)
    assert size_of(client.get(f"{url}?preset=full")) == (50, 200)


def test_full_fits_the_webp_side_limit(session, client, buckets):
    url = image_chunk(session)
    buckets.corpus.objects[IMAGE_KEY] = picture(16400, 2, mode="1")
    assert size_of(client.get(f"{url}?preset=full")) == (16383, 2)


def test_full_fits_the_pixel_limit_and_keeps_its_shape(
    session, client, buckets, monkeypatch
):
    from grimoire import images

    assert images.MAX_FULL_PIXELS == 16_000_000
    width, height = images._full_box(5001, 7999)
    assert (width, height) == (3162, 5058)
    assert images._full_box(40_000_000, 1) == (16383, 1)
    monkeypatch.setattr(images, "MAX_FULL_PIXELS", 20_000)
    url = image_chunk(session)
    buckets.corpus.objects[IMAGE_KEY] = picture(2000, 500)
    assert size_of(client.get(f"{url}?preset=full")) == (280, 70)
    assert size_of(client.get(f"{url}?preset=display")) == (1920, 480)


def test_the_decoder_is_gone_before_the_encoder_starts(monkeypatch):
    """A WebP decoder keeps two copies of the pixels: 320 MiB at the pixel cap."""
    from weakref import ref

    from PIL import Image

    from grimoire import images

    opened, alive = [], []
    open_, save = Image.open, Image.Image.save

    def spy_open(*args, **kwargs):
        image = open_(*args, **kwargs)
        opened.append(ref(image))
        return image

    def spy_save(self, *args, **kwargs):
        alive.append(opened[0]() is not None)
        return save(self, *args, **kwargs)

    data = picture(10, fmt="WEBP")
    monkeypatch.setattr(Image, "open", spy_open)
    monkeypatch.setattr(Image.Image, "save", spy_save)
    assert images.render(data, "full")
    assert alive == [False]


def test_requests_for_one_new_image_render_it_once(buckets, monkeypatch):
    import time
    from concurrent.futures import ThreadPoolExecutor
    from threading import Barrier, current_thread

    from grimoire import images

    buckets.corpus.objects[IMAGE_KEY] = picture(10)
    both_missed = Barrier(2, timeout=30)
    get, render, misses, renders = buckets.derivatives.get_object, images.render, [], []

    def get_object(**kwargs):
        try:
            return get(**kwargs)
        except Exception:
            misses.append(kwargs["Key"])
            if len(misses) <= 2:
                both_missed.wait()
            raise

    def slow_render(data, preset):
        renders.append(current_thread().name)
        # Long enough for a second request that does not wait to start its own.
        time.sleep(0.2)
        return render(data, preset)

    monkeypatch.setattr(buckets.derivatives, "get_object", get_object)
    monkeypatch.setattr(images, "render", slow_render)
    with ThreadPoolExecutor(2) as pool:
        first, second = pool.map(
            lambda preset: images.derivative(IMAGE_KEY, preset), ["display"] * 2
        )
    assert first == second
    # Not on a request thread, because each thread keeps memory that it freed.
    assert renders == ["render_0"]
    assert len(buckets.derivatives.puts) == 1


def test_a_request_behind_a_long_render_is_503_and_leaves_the_queue(
    session, client, buckets, monkeypatch
):
    from threading import Event

    from grimoire import images

    assert images.RENDER_WAIT_SECONDS == 10
    url = image_chunk(session)
    buckets.corpus.objects[IMAGE_KEY] = picture(10)
    assert width_of(client.get(url)) == 10
    release = Event()
    # Its turn comes after 10 seconds, if the request does not give up first.
    images._renders.submit(release.wait, 10)
    try:
        # A stored image needs no render.
        assert width_of(client.get(url)) == 10
        monkeypatch.setattr(images, "RENDER_WAIT_SECONDS", 0.01)
        response = client.get(f"{url}?preset=full")
        assert response.status_code == 503
        assert response.json() == {"detail": "image storage unavailable"}
        assert response.headers["cache-control"] == NO_STORE
    finally:
        release.set()
    images._renders.submit(int).result(30)
    # The request that waited held no original, and nobody renders for it now.
    assert buckets.corpus.gets == [IMAGE_KEY]
    assert len(buckets.derivatives.puts) == 1


def test_a_render_goes_on_after_its_request_gave_up(
    session, client, buckets, monkeypatch
):
    from threading import Event

    from grimoire import images

    release, render, renders = Event(), images.render, []

    def slow_render(data, preset):
        renders.append(preset)
        assert release.wait(30)
        return render(data, preset)

    monkeypatch.setattr(images, "render", slow_render)
    monkeypatch.setattr(images, "RENDER_WAIT_SECONDS", 0.2)
    url = image_chunk(session)
    buckets.corpus.objects[IMAGE_KEY] = picture(10)
    try:
        assert client.get(url).status_code == 503
    finally:
        release.set()
    images._renders.submit(int).result(30)
    assert width_of(client.get(url)) == 10
    assert renders == ["display"]


def test_image_work_holds_no_database_transaction(
    session, client, buckets, monkeypatch
):
    url = image_chunk(session)
    buckets.corpus.objects[IMAGE_KEY] = picture(10)
    get, open_transactions = buckets.derivatives.get_object, []

    def get_object(**kwargs):
        open_transactions.append(session.in_transaction())
        return get(**kwargs)

    monkeypatch.setattr(buckets.derivatives, "get_object", get_object)
    assert width_of(client.get(url)) == 10
    assert open_transactions == [False, False]


@pytest.mark.parametrize("copyrighted", [True, None])
def test_image_of_a_copyrighted_or_unclassified_book_is_403(
    session, client, buckets, copyrighted
):
    url = image_chunk(session, copyrighted=True)
    buckets.corpus.objects[IMAGE_KEY] = picture(10)
    book = session.get(Book, "hb")
    # The column is NOT NULL here, so the NULL flag lives only on the loaded
    # row: the route reads the same row from the session.
    with session.no_autoflush:
        book.copyrighted_content = copyrighted
        response = client.get(url)
    session.rollback()
    assert response.status_code == 403
    assert response.headers["cache-control"] == NO_STORE
    assert not buckets.corpus.gets and not buckets.derivatives.gets


def test_image_of_a_chunk_with_no_book_row_is_403(session, client, buckets):
    url = image_chunk(session, book=None)
    buckets.corpus.objects[IMAGE_KEY] = picture(10)
    assert client.get(url).status_code == 403
    assert not buckets.corpus.gets and not buckets.derivatives.gets


def test_image_storage_without_settings_is_503_after_the_gates(
    session, client, monkeypatch
):
    from grimoire import images

    for name in ("BUCKET", *S3_SETTINGS):
        monkeypatch.delenv(name, raising=False)
        monkeypatch.delenv("DERIVATIVES_" + name, raising=False)
    images._client.cache_clear()
    url = image_chunk(session)
    locked = image_chunk(session, book="cr", copyrighted=True)
    response = client.get(url)
    assert response.status_code == 503
    assert response.json() == {"detail": "image storage unavailable"}
    assert response.headers["cache-control"] == NO_STORE
    assert client.get(locked).status_code == 403
    missing = client.get("/api/grimoire/chunks/missing/image")
    assert missing.status_code == 404
    assert missing.headers["cache-control"] == NO_STORE
    client.cookies.clear()
    response = client.get(url)
    assert response.status_code == 401
    assert response.headers["cache-control"] == NO_STORE


def storage_errors():
    from botocore.exceptions import (
        ClientError,
        ConnectionClosedError,
        EndpointConnectionError,
        IncompleteReadError,
        ReadTimeoutError,
        ResponseStreamingError,
    )
    from urllib3.exceptions import ProtocolError

    return [
        ClientError({"Error": {"Code": "AccessDenied"}}, "GetObject"),
        ClientError({"Error": {"Code": "NoSuchBucket"}}, "GetObject"),
        EndpointConnectionError(endpoint_url="http://garage.invalid"),
        ReadTimeoutError(endpoint_url="http://garage.invalid"),
        ConnectionClosedError(endpoint_url="http://garage.invalid"),
        IncompleteReadError(actual_bytes=1, expected_bytes=2),
        ResponseStreamingError(error="reset"),
        ProtocolError("reset"),
        ConnectionResetError("reset"),
    ]


@pytest.mark.parametrize("error", storage_errors(), ids=lambda e: type(e).__name__)
@pytest.mark.parametrize("bucket", ["corpus", "derivatives"])
@pytest.mark.parametrize("stage", ["get", "read"])
def test_image_storage_error_is_503(
    session, client, buckets, monkeypatch, error, bucket, stage
):
    from botocore.exceptions import BotoCoreError, ClientError

    if stage == "get" and not isinstance(error, (BotoCoreError, ClientError)):
        pytest.skip("botocore wraps transport errors of the call itself")

    class Body:
        def read(self, amt=None):
            raise error

        def close(self):
            pass

    def get_object(**_):
        if stage == "get":
            raise error
        if isinstance(error, ClientError):
            pytest.skip("a ClientError comes from the call, not from the body")
        return {"Body": Body(), "ContentLength": 10}

    url = image_chunk(session)
    buckets.corpus.objects[IMAGE_KEY] = picture(10)
    monkeypatch.setattr(getattr(buckets, bucket), "get_object", get_object)
    response = client.get(url)
    assert response.status_code == 503
    assert response.json() == {"detail": "image storage unavailable"}
    assert response.headers["cache-control"] == NO_STORE
    assert not buckets.derivatives.puts


def test_failed_store_still_serves_the_image(session, client, buckets, monkeypatch):
    from botocore.exceptions import ClientError

    def denied(**_):
        raise ClientError({"Error": {"Code": "AccessDenied"}}, "PutObject")

    url = image_chunk(session)
    buckets.corpus.objects[IMAGE_KEY] = picture(10)
    monkeypatch.setattr(buckets.derivatives, "put_object", denied)
    assert width_of(client.get(url)) == 10
    assert width_of(client.get(url)) == 10
    assert buckets.corpus.gets == [IMAGE_KEY, IMAGE_KEY]


def test_storage_clients_are_lazy_path_style_and_separate(monkeypatch):
    from grimoire import images

    images._client.cache_clear()
    for prefix, host in (("", "corpus"), ("DERIVATIVES_", "derivatives")):
        for name in S3_SETTINGS:
            monkeypatch.setenv(prefix + name, f"{host}-{name.lower()}")
        monkeypatch.setenv(prefix + "AWS_ENDPOINT_URL", f"http://{host}.invalid:3900")
        monkeypatch.setenv(prefix + "AWS_REGION", "garage")
    monkeypatch.delenv("DERIVATIVES_AWS_REGION")
    # A missing derivative setting does not stop the corpus client.
    assert images.storage().meta.endpoint_url == "http://corpus.invalid:3900"
    with pytest.raises(images.StorageUnavailable, match="DERIVATIVES_AWS_REGION"):
        images.derivative_storage()
    monkeypatch.setenv("DERIVATIVES_AWS_REGION", "not a region")
    with pytest.raises(images.StorageUnavailable, match="settings are not valid"):
        images.derivative_storage()
    monkeypatch.setenv("DERIVATIVES_AWS_REGION", "garage")
    client = images.derivative_storage()
    config = client.meta.config
    assert client.meta.endpoint_url == "http://derivatives.invalid:3900"
    assert config.s3["addressing_style"] == "path"
    assert (config.connect_timeout, config.read_timeout) == (3, 10)
    assert config.retries == {"total_max_attempts": 2, "mode": "standard"}
    assert client is images.derivative_storage()
    assert client is not images.storage()
    images._client.cache_clear()
