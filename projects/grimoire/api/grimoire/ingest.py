"""S3 chunk loader: NDJSON manifests -> knowledge_chunk + embedding.

Spec #4.1/#4.2 of the pg-first design: each book's
converted chunks land as NDJSON under ``books/<book_id>/chunks/*.ndjson`` in the bucket
(one chunk object per line), colocated with the verbatim third-party extraction
under ``books/<book_id>/raw/``. This module lists those manifests, upserts rows
into ``knowledge_chunk`` keyed on ``(book_id, chunk_ref)``, and embeds new/changed
content into the generic ``embedding`` table (``embeddable_kind="chunk"``).

The S3 client comes from ``grimoire.s3`` (path-style addressing, the private
bucket's endpoint and keys from the environment); ``build_s3_client`` is the reusable
constructor, while ``load_chunks`` itself takes an already-built client so
tests can pass a fake and a later scheduler job (Task 7) can pass a real one
without this module needing to know how it is wired.

All Session I/O (upserts) lives in plain sync helper functions, called
directly from ``load_chunks`` rather than written inline in its ``async
def`` body, mirroring ``hikes.jobs``'s ``_persist_walks`` /
``knowledge.store.KnowledgeStore.upsert_note`` pattern: the sync work is
callable on its own, and the caller (a job handler, Task 7) owns any
``asyncio.to_thread`` wrapping needed to keep it off the event loop. Each
upsert runs inside its own savepoint so one bad row does not roll back its
siblings in the same batch.
"""

from __future__ import annotations

import json
import logging
import os
from collections.abc import Callable, Collection, Iterable, Mapping
from typing import Any, Protocol

from sqlalchemy import and_, or_, update
from sqlmodel import Session, select

from grimoire.inference import embed_texts
from grimoire.models import Book, Embedding, KnowledgeChunk
from grimoire.s3 import shared_client

logger = logging.getLogger("monolith.grimoire.ingest")


def _default_display_name(book_id: str) -> str:
    """Human-friendly default title for a book id slug: "monster-manual" ->
    "Monster Manual".
    """
    return book_id.replace("-", " ").replace("_", " ").title()


# Book slugs whose full text is under an open license that permits public
# redistribution (Creative Commons CC BY 4.0 and/or the ORC License), so the
# public tier may serve their verbatim Reader. Everything else is treated as
# copyrighted and Reader-locked (grimoire.book.copyrighted_content defaults
# TRUE). Keeping this list here — the one place _upsert_book classifies a
# freshly seen book — means a future BFRD / A5E ingest self-classifies as open
# without a manual DB flip. The DB column stays the authoritative gate; this
# only seeds the default at first insert.
OPEN_LICENSE_BOOK_IDS = frozenset(
    {
        "system-reference-doc-5-1",  # D&D SRD 5.1, WotC, CC BY 4.0
        "system-reference-doc-5-2",  # D&D SRD 5.2, WotC, CC BY 4.0
        "black-flag-reference-document",  # Kobold Press BFRD, ORC + CC BY 4.0
        "a5e-srd",  # Level Up: Advanced 5e SRD, EN Publishing, ORC + CC BY 4.0
    }
)


DEFAULT_PREFIX = "books/"
_MANIFEST_SUFFIX = ".ndjson"
# Manifests live under ``<prefix><book_id>/chunks/``; this segment both filters
# chunk manifests from other book files and delimits the book id in the key.
_CHUNKS_SEGMENT = "/chunks/"

# Embedding.content_hash of a chunk vector that does not stand for the whole text.
# Search finds the chunk by it until a later run stores the vector of that text.
STALE = "stale"  # It stands for an older text.
# It stands for the beginning, because the embedder refused the text. The length of
# the beginning follows, for example ``cut6000``.
CUT = "cut"
# These lengths, in characters. The first one that the embedder takes is the best.
CUTS = (6_000, 3_000, 1_500)


class _Embedder(Protocol):
    model: str

    async def embed_batch(
        self, texts: list[str], *, final: Callable[[Exception], bool] = ...
    ) -> list[list[float]]: ...


def build_s3_client():
    """Build the private bucket's S3 client via grimoire.s3 (boto3 imported lazily)."""
    endpoint = os.environ.get("AWS_ENDPOINT_URL", "")
    if not endpoint:
        raise RuntimeError("AWS_ENDPOINT_URL unset; cannot load grimoire chunks")
    return shared_client(endpoint)


def parse_manifest_lines(book_id: str, lines: Iterable[str]) -> tuple[list[dict], int]:
    """Parse NDJSON manifest lines for one book (spec #4.1 shape).

    Required: ``chunk_ref`` (non-empty str), ``content`` (non-empty str).
    Optional: ``section_path`` (str, else dropped); ``section_hierarchy`` (str
    full ancestor breadcrumb for extraction context, else dropped); ``image_ref``
    (str S3 URI for image-derived chunks, else dropped); ``meta`` and any other
    field is ignored. A line that is invalid JSON, not an object, or missing a
    valid required field is counted as an error and logged at warning (never
    raised) so one bad line never fails the batch.

    Returns ``(valid_chunks, error_count)`` where each valid chunk is
    ``{"chunk_ref", "content", "section_path", "section_hierarchy", "image_ref"}``.
    """
    valid: list[dict] = []
    errors = 0
    for lineno, raw_line in enumerate(lines, start=1):
        line = raw_line.strip()
        if not line:
            continue
        try:
            obj: Any = json.loads(line)
        except json.JSONDecodeError:
            logger.warning(
                "grimoire ingest: invalid JSON in %s line %d", book_id, lineno
            )
            errors += 1
            continue
        if not isinstance(obj, dict):
            logger.warning(
                "grimoire ingest: non-object line in %s line %d", book_id, lineno
            )
            errors += 1
            continue

        chunk_ref = obj.get("chunk_ref")
        content = obj.get("content")
        if not isinstance(chunk_ref, str) or not chunk_ref:
            logger.warning(
                "grimoire ingest: missing/invalid chunk_ref in %s line %d",
                book_id,
                lineno,
            )
            errors += 1
            continue
        if not isinstance(content, str) or not content:
            logger.warning(
                "grimoire ingest: missing/invalid content in %s line %d",
                book_id,
                lineno,
            )
            errors += 1
            continue

        section_path = obj.get("section_path")
        if not isinstance(section_path, str):
            section_path = None

        section_hierarchy = obj.get("section_hierarchy")
        if not isinstance(section_hierarchy, str):
            section_hierarchy = None

        image_ref = obj.get("image_ref")
        if not isinstance(image_ref, str):
            image_ref = None

        valid.append(
            {
                "chunk_ref": chunk_ref,
                "content": content,
                "section_path": section_path,
                "section_hierarchy": section_hierarchy,
                "image_ref": image_ref,
            }
        )
    return valid, errors


def _texts_to_embed(
    session: Session, book_ids: Collection[str], model: str
) -> tuple[dict[str, str], dict[str, int]]:
    """The text of each chunk in ``book_ids`` without a vector of that text.

    These are the new and the changed chunks, those that an interrupted run left
    over, and those whose text the embedder refused. A chunk without any vector
    comes first, because search cannot find it. A chunk with the vector of its
    beginning comes last, and the second value holds the length of that beginning.
    """
    cut = Embedding.content_hash.startswith(CUT)
    rows = session.execute(
        select(KnowledgeChunk.id, KnowledgeChunk.content, Embedding.content_hash)
        .outerjoin(
            Embedding,
            and_(
                Embedding.embeddable_kind == "chunk",
                Embedding.embeddable_id == KnowledgeChunk.id,
                Embedding.model == model,
            ),
        )
        .where(
            KnowledgeChunk.book_id.in_(book_ids),
            or_(Embedding.id.is_(None), Embedding.content_hash == STALE, cut),
        )
        .order_by(
            Embedding.id.is_not(None),
            cut,
            KnowledgeChunk.book_id,
            KnowledgeChunk.seq,
        )
    ).all()
    beginnings = {
        chunk_id: int(mark.removeprefix(CUT))
        for chunk_id, _, mark in rows
        if mark and mark.startswith(CUT)
    }
    return {chunk_id: content for chunk_id, content, _ in rows}, beginnings


def _list_manifest_keys(s3_client, bucket: str, prefix: str) -> list[str]:
    """List chunk NDJSON manifest keys under ``prefix``, following pagination.

    Layout is ``<prefix><book_id>/chunks/*.ndjson`` (default prefix ``books/``),
    so only ``.ndjson`` keys under a ``/chunks/`` segment are manifests; a stray
    ``.ndjson`` elsewhere under a book (e.g. in ``raw/``) is ignored.
    """
    keys: list[str] = []
    continuation_token: str | None = None
    while True:
        kwargs: dict[str, str] = {"Bucket": bucket, "Prefix": prefix}
        if continuation_token:
            kwargs["ContinuationToken"] = continuation_token
        resp = s3_client.list_objects_v2(**kwargs)
        for obj in resp.get("Contents", []):
            key = obj["Key"]
            if key.endswith(_MANIFEST_SUFFIX) and _CHUNKS_SEGMENT in key:
                keys.append(key)
        if resp.get("IsTruncated"):
            continuation_token = resp.get("NextContinuationToken")
        else:
            break
    return keys


def _book_id_from_key(key: str, prefix: str) -> str:
    """Book id is the path segment between ``prefix`` and ``/chunks/``.

    e.g. ``books/monster-manual/chunks/chunks.ndjson`` -> ``monster-manual``.
    """
    rest = key[len(prefix) :] if key.startswith(prefix) else key
    return rest.split(_CHUNKS_SEGMENT, 1)[0].split("/", 1)[0]


def _upsert_book(session: Session, book_id: str) -> None:
    """Ensure a grimoire.book row exists for ``book_id`` (display_name defaults
    to the id until renamed from the Library UI). Never overwrites an existing
    display_name: a rename must survive re-uploads. Own savepoint so a book-row
    failure cannot roll back the chunk upserts that follow. The row stays locked
    until those upserts are committed (see _store_vectors).
    """
    with session.begin_nested():
        if session.get(Book, book_id, with_for_update=True) is None:
            session.add(
                Book(
                    id=book_id,
                    display_name=_default_display_name(book_id),
                    copyrighted_content=book_id not in OPEN_LICENSE_BOOK_IDS,
                )
            )


def _upsert_book_chunks(session: Session, book_id: str, parsed: list[dict]) -> int:
    """Sync upsert of one book's parsed chunks, keyed on (book_id, chunk_ref).

    Inserts new chunks, updates changed content/section_path/image_ref, and
    keeps ``seq`` in lockstep with NDJSON line order (the ``parsed`` list is in
    manifest order). seq is rewritten on every run, so a re-upload that reorders
    or inserts lines produces correct reading order even for chunks whose
    content is otherwise unchanged. A pure seq move does not touch the vector.
    Each chunk gets its own savepoint so one bad row cannot roll back the rest
    of the batch. Returns how many chunks were upserted (inserted or
    content/metadata-changed; a seq-only shift does not count as an upsert).
    """
    upserted = 0
    for seq, item in enumerate(parsed):
        with session.begin_nested():
            existing = session.execute(
                select(KnowledgeChunk).where(
                    KnowledgeChunk.book_id == book_id,
                    KnowledgeChunk.chunk_ref == item["chunk_ref"],
                )
            ).scalar_one_or_none()

            if existing is None:
                row = KnowledgeChunk(
                    book_id=book_id,
                    chunk_ref=item["chunk_ref"],
                    content=item["content"],
                    section_path=item["section_path"],
                    section_hierarchy=item["section_hierarchy"],
                    image_ref=item["image_ref"],
                    seq=seq,
                )
                session.add(row)
                upserted += 1
            else:
                content_changed = existing.content != item["content"]
                # section_hierarchy is extraction-context metadata (not embedded),
                # so a change to it is a metadata-only upsert like section_path:
                # it updates in place and does NOT re-embed. This is what makes the
                # v2 hierarchy backfill a cheap metadata reload, not a 40k re-embed.
                #
                # A None hierarchy in the NDJSON must NOT clobber a stored
                # breadcrumb: the original books' NDJSONs predate hierarchy baking,
                # so a scheduled load-chunks re-run would silently erase the whole
                # hierarchy backfill (it did, 2026-07-06, mid extraction run). The
                # stored value wins until a re-uploaded NDJSON actually carries a
                # hierarchy of its own.
                incoming_hierarchy = item["section_hierarchy"]
                if incoming_hierarchy is None:
                    incoming_hierarchy = existing.section_hierarchy
                meta_changed = (
                    existing.section_path != item["section_path"]
                    or existing.section_hierarchy != incoming_hierarchy
                    or existing.image_ref != item["image_ref"]
                )
                # seq is corrected on every run but is not itself an "upsert":
                # reading order shifting on a re-upload should not report the
                # whole book as changed nor trigger re-embedding.
                if existing.seq != seq:
                    existing.seq = seq
                if content_changed or meta_changed:
                    existing.content = item["content"]
                    existing.section_path = item["section_path"]
                    existing.section_hierarchy = incoming_hierarchy
                    existing.image_ref = item["image_ref"]
                    upserted += 1
                    # Only re-embed when the embedded text (content) changed; a
                    # metadata-only fix does not move the vector. The mark is in
                    # the transaction of the new text, so it survives a run that
                    # stops before it embeds.
                    if content_changed:
                        session.execute(
                            update(Embedding)
                            .where(
                                Embedding.embeddable_kind == "chunk",
                                Embedding.embeddable_id == existing.id,
                            )
                            .values(content_hash=STALE)
                        )
                # else: content/metadata unchanged (seq may have been corrected).
    session.commit()
    return upserted


def upsert_embedding_batch(
    session: Session,
    model: str,
    embeddable_kind: str,
    vectors: Mapping[str, list[float]],
    mark: str | None = None,
) -> int:
    """Sync upsert of one batch's embedding rows. Returns the count embedded.

    ``vectors`` holds the vector of each row id. ``mark`` goes into
    ``content_hash``, and is None for a vector that stands for the whole text.

    Public (not module-private) because it is shared across every
    embeddable kind: chunks here, entities in ``extract.py``.
    ``model``/``dim`` are recorded from the embed call itself (``model`` is
    the client's own model name, ``dim`` is ``len(vector)``), not a separate
    hardcoded constant. Each row gets its own savepoint, mirroring
    ``_upsert_book_chunks``.
    """
    for row_id, vector in vectors.items():
        with session.begin_nested():
            existing = session.execute(
                select(Embedding).where(
                    Embedding.embeddable_kind == embeddable_kind,
                    Embedding.embeddable_id == row_id,
                    Embedding.model == model,
                )
            ).scalar_one_or_none()
            if existing is None:
                session.add(
                    Embedding(
                        embeddable_kind=embeddable_kind,
                        embeddable_id=row_id,
                        model=model,
                        dim=len(vector),
                        vector=vector,
                        content_hash=mark,
                    )
                )
            else:
                existing.vector = vector
                existing.dim = len(vector)
                existing.content_hash = mark
    session.commit()
    return len(vectors)


def _store_vectors(
    session: Session,
    model: str,
    texts: Mapping[str, str],
    vectors: Mapping[str, list[float] | None],
    mark: str | None,
) -> int:
    """Store the vectors of the chunks that still have the text in ``texts``.

    Another run of the loader can store a newer text during the request. The row
    of the book is the lock: one run at a time changes the chunks of a book.
    """
    books = select(KnowledgeChunk.book_id).where(KnowledgeChunk.id.in_(vectors))
    session.execute(
        select(Book.id).where(Book.id.in_(books)).order_by(Book.id).with_for_update()
    )
    rows = session.execute(
        select(KnowledgeChunk.id, KnowledgeChunk.content).where(
            KnowledgeChunk.id.in_(vectors)
        )
    )
    now = {chunk_id: content for chunk_id, content in rows}
    current = {
        key: vector
        for key, vector in vectors.items()
        if vector is not None and now.get(key) == texts[key]
    }
    return upsert_embedding_batch(session, model, "chunk", current, mark)


async def _embed_chunks(
    session: Session,
    client: _Embedder,
    texts: Mapping[str, str],
    size: int | None = None,
    mark: str | None = None,
) -> tuple[int, set[str]]:
    """Embed the first ``size`` characters of each text, or all of it.

    Returns the number of stored vectors and the ids of the refused texts. Each
    part is stored before the next request, so an interrupted run keeps it.
    """
    stored, refused = 0, set()
    asked = {chunk_id: text[:size] for chunk_id, text in texts.items()}
    async for vectors in embed_texts(client, asked):
        stored += _store_vectors(session, client.model, texts, vectors, mark)
        refused |= {chunk_id for chunk_id, vector in vectors.items() if vector is None}
    return stored, refused


async def load_chunks(
    session: Session,
    s3_client,
    embed_client: _Embedder,
    bucket: str,
    prefix: str = DEFAULT_PREFIX,
) -> dict:
    """List, parse, and upsert every book manifest under ``prefix``.

    Lists and reads manifests from S3, parses them, and delegates the
    Session I/O to sync helpers (see module docstring); the embed call is
    the only ``await`` in this function.

    Returns ``{"books", "chunks_upserted", "chunks_embedded", "errors"}``.
    """
    keys = _list_manifest_keys(s3_client, bucket, prefix)

    chunks_upserted = 0
    errors = 0

    # Concatenate every manifest belonging to a book before upserting, so ``seq``
    # is assigned once over the book's full chunk sequence. A book may span
    # several ``<book_id>/chunks/*.ndjson`` files (see _list_manifest_keys); if
    # each file were enumerated independently, seq would restart at 0 per file
    # and collide within the book, breaking the reading-order reads in library.py
    # (keyset pagination, prev/next, section order) that assume seq is unique per
    # book. Keys are sorted so multi-file books have a deterministic order
    # (e.g. chunks-001, chunks-002).
    parsed_by_book: dict[str, list[dict]] = {}
    for key in sorted(keys):
        book_id = _book_id_from_key(key, prefix)
        body = s3_client.get_object(Bucket=bucket, Key=key)["Body"].read()
        if isinstance(body, bytes):
            body = body.decode("utf-8")
        parsed, err_count = parse_manifest_lines(book_id, body.splitlines())
        errors += err_count
        parsed_by_book.setdefault(book_id, []).extend(parsed)

    books = len(parsed_by_book)

    for book_id, parsed in parsed_by_book.items():
        _upsert_book(session, book_id)
        chunks_upserted += _upsert_book_chunks(session, book_id, parsed)

    texts, beginnings = _texts_to_embed(session, parsed_by_book, embed_client.model)
    chunks_embedded, refused = await _embed_chunks(session, embed_client, texts)
    errors += len(refused)
    # The next run asks for these texts again: the fault can be the embedder's. Until
    # then the beginning of a text must do, if it is longer than the stored one.
    for size in CUTS:
        longer = {
            chunk_id: text
            for chunk_id, text in texts.items()
            if chunk_id in refused and len(text) > size > beginnings.get(chunk_id, 0)
        }
        stored, again = await _embed_chunks(
            session, embed_client, longer, size, f"{CUT}{size}"
        )
        chunks_embedded += stored
        refused -= longer.keys() - again

    summary = {
        "books": books,
        "chunks_upserted": chunks_upserted,
        "chunks_embedded": chunks_embedded,
        "errors": errors,
    }
    logger.info("grimoire ingest: %s", summary)
    return summary
