"""Transform a Marker (Datalab) JSON extraction into grimoire chunk NDJSON.

Marker (https://github.com/datalab-to/marker) renders a PDF to a ``JSONOutput``:
a recursive block tree we consume by its documented *output contract* rather
than by depending on the ``marker-pdf`` package (which pulls the full torch +
surya inference stack, absurd for reading JSON we already have). The contract,
mirrored from ``marker.renderers.json`` and treated as our stable interface:

    JSONBlockOutput = {
        "id": str,                       # e.g. "/page/192/SectionHeader/1"
        "block_type": str,               # Page | Text | SectionHeader | Picture | Table | ...
        "html": str,                     # block content as HTML
        "children": list[JSONBlockOutput] | None,
        "section_hierarchy": {level: block_id} | None,  # running header stack
        "images": {filename: base64} | None,            # Picture blocks only
    }
    JSONOutput = {"children": [Page blocks], "block_type": "Document", "metadata": {...}}

Chunking (ADR 012): text chunks are contiguous runs of blocks sharing the same
section *name*. ``section_hierarchy`` maps heading-level -> the governing
SectionHeader's block **id** (not its text); the deepest entry is the nearest
preceding header, but the level numbering is noisy (stale ancestors leak in) and
a monster's lore and stat block often sit under two separate same-named headers,
so we resolve each block to its nearest non-continuation header *name* and group
adjacent blocks that share it. That keeps each monster (lore + stat block +
ACTIONS/REACTIONS, which are continuation sub-headers folded into the parent) in
one chunk without depending on the noisy level ancestry.

Two chunk kinds, both emitted as ``{chunk_ref, content, section_path, image_ref?}``
NDJSON lines that ``ingest.parse_manifest_lines`` consumes:

  - text chunk: a run's blocks, HTML-stripped and joined in document order, with
    the section name prepended as a title line. ``image_ref`` omitted.
  - image chunk: one per Picture block. ``content`` is Marker's LLM-generated
    caption (the ``img-description``), falling back to the ``alt`` text;
    ``image_ref`` is the full S3 URI of the cropped image, so the app can
    render the picture on retrieval. The caption text still flows through
    embedding + entity extraction like any other chunk.

Pure stdlib (json/re/html) so it runs identically on a workstation, in CI, and
in-cluster. Import the functions for tests; run the file directly as a CLI.
"""

from __future__ import annotations

import argparse
import html as _html
import json
import re
import sys
from collections.abc import Iterator

from grimoire.s3 import s3_uri

# Block types that are page furniture, not content: excluded from text chunks.
_NON_CONTENT = frozenset({"Page", "PageFooter", "PageHeader"})

# 5e stat blocks nest these as sub-headers under a monster, so keying on the
# deepest leaf splits a creature's actions off from its stat block (36% of text
# chunks on the Monster Manual). Attribute their blocks to the nearest
# non-continuation ancestor instead, reuniting the monster's stat block, traits,
# and actions in one chunk. Compared uppercased/stripped against header text.
_CONTINUATION_HEADERS = frozenset(
    {
        "ACTIONS",
        "BONUS ACTIONS",
        "REACTIONS",
        "LEGENDARY ACTIONS",
        "LAIR ACTIONS",
        "REGIONAL EFFECTS",
    }
)

# What counts as a chapter for the Chapters nav: an explicit "CHAPTER N",
# "APPENDIX X", or "PART" header. This is the one signal that survives Marker's
# noisy running section_hierarchy across every book here: rulebooks and
# adventures mark chapters this way, while alphabetical bestiaries have none and
# so stay (correctly) flat. Structural page headers (CONTENTS/INDEX) and running
# titles (MONSTER MANUAL®) never match, so they can't masquerade as a chapter.
_CHAPTER_RE = re.compile(r"^\s*(chapter|appendix|part)\b", re.IGNORECASE)

_TAG_RE = re.compile(r"<[^>]+>")
# Tags whose boundary should become a newline when flattening HTML to text.
_BLOCK_BREAK_RE = re.compile(
    r"</(?:p|div|h[1-6]|tr|li|ul|ol|table|caption)>|<br\s*/?>", re.IGNORECASE
)
_CELL_BREAK_RE = re.compile(r"</(?:td|th)>", re.IGNORECASE)
_WS_RUN_RE = re.compile(r"[ \t]+")
_BLANKLINES_RE = re.compile(r"\n{3,}")

_IMG_SRC_RE = re.compile(r'<img\b[^>]*\bsrc="([^"]+)"', re.IGNORECASE)
_IMG_ALT_RE = re.compile(r'<img\b[^>]*\balt="([^"]*)"', re.IGNORECASE)
# Marker nests the LLM caption as <div class="img-description" ...><p>CAPTION</p>
# <div class="img-alt">ALT</div></div>. Capture up to the nested img-alt (no
# closing </div> separates them); fall back to the description's own close.
_IMG_DESC_RE = re.compile(
    r'<div class="img-description"[^>]*>(.*?)<div class="img-alt"',
    re.IGNORECASE | re.DOTALL,
)
_IMG_DESC_FALLBACK_RE = re.compile(
    r'<div class="img-description"[^>]*>(.*?)</div>', re.IGNORECASE | re.DOTALL
)


def html_to_text(html: str) -> str:
    """Flatten a block's HTML to readable plain text.

    Table cells become space-separated, block-level tags become newlines, so a
    stat table keeps its values in reading order without HTML noise polluting
    embeddings. Entities are unescaped and runs of whitespace collapsed.
    """
    if not html:
        return ""
    text = _CELL_BREAK_RE.sub(" ", html)
    text = _BLOCK_BREAK_RE.sub("\n", text)
    text = _TAG_RE.sub("", text)
    text = _html.unescape(text)
    text = _WS_RUN_RE.sub(" ", text)
    # Trim trailing spaces on each line, then squeeze blank-line runs.
    text = "\n".join(line.strip() for line in text.split("\n"))
    text = _BLANKLINES_RE.sub("\n\n", text)
    return text.strip()


def iter_blocks(doc: dict) -> Iterator[dict]:
    """Yield every block in the tree, parents before children, in document order."""
    stack = list(reversed(doc.get("children") or []))
    while stack:
        block = stack.pop()
        if not isinstance(block, dict):
            continue
        yield block
        children = block.get("children") or []
        stack.extend(reversed(children))


def build_header_text(doc: dict) -> dict[str, str]:
    """Map every SectionHeader block id -> its plain-text heading.

    Headers with no id are skipped: an empty-string key would collide with the
    ``headers.get(sid or "")`` lookups used for section-less blocks and mislabel
    them with an unrelated heading.
    """
    headers: dict[str, str] = {}
    for block in iter_blocks(doc):
        if block.get("block_type") == "SectionHeader":
            hid = block.get("id")
            if hid:
                headers[hid] = html_to_text(block.get("html"))
    return headers


def effective_section_id(block: dict, headers: dict[str, str]) -> str | None:
    """Grouping key: nearest ancestor header that is not a stat-block continuation.

    Walks the section_hierarchy from deepest to shallowest and returns the first
    id whose header text is not in ``_CONTINUATION_HEADERS`` (so ACTIONS /
    REACTIONS / LEGENDARY ACTIONS blocks merge into their monster). Falls back to
    the deepest id if every level is a continuation header.

    A non-continuation SectionHeader block keys on *itself*, regardless of what
    section_hierarchy claims: a heading definitionally names the section it
    opens. Real Marker output for a heading that starts a new section often
    still lists the *previous* header at this block's deepest level (its own
    entry is not pushed onto the running stack until after the block is
    emitted), which would otherwise fold the new heading into the prior
    section's chunk (its title bleeding in as a trailing line). Continuation
    headers (ACTIONS/REACTIONS/...) are excluded here so they still resolve up
    to their parent monster via the hierarchy walk below.
    """
    if block.get("block_type") == "SectionHeader":
        hid = block.get("id")
        if hid and headers.get(hid, "").strip().upper() not in _CONTINUATION_HEADERS:
            return hid
    sh = block.get("section_hierarchy") or {}
    if not sh:
        return None
    for level in sorted(sh, key=lambda k: int(k), reverse=True):
        sid = sh[level]
        if headers.get(sid, "").strip().upper() not in _CONTINUATION_HEADERS:
            return sid
    return sh[max(sh, key=lambda k: int(k))]


def _page_of(block: dict) -> str:
    """Fallback grouping key for blocks with no section: their page id prefix."""
    bid = block.get("id", "")
    m = re.match(r"(/page/\d+)/", bid)
    return f"{m.group(1)}/_nosection" if m else "/_nosection"


def _section_breadcrumb(
    hier_block: dict | None, headers: dict[str, str], leaf: str | None
) -> str | None:
    """A ``chapter/leaf`` breadcrumb for the run whose leaf section is ``leaf``,
    so the reader and Chapters nav can group sections under their chapter (they
    split ``section_path`` on ``/``).

    Deliberately only TWO levels: chapter + leaf. The full ``section_hierarchy``
    ancestry is noisy (see this module's docstring: "stale ancestors leak in") —
    on the real 2024 PHB it roots every section under the table-of-contents page
    ("CONTENTS/CHAPTER 1.../DICE NOTATION/PERCENTILE DICE"), which is neither a
    real hierarchy nor a usable menu. So the chapter is the shallowest ancestor
    whose header is an explicit chapter marker (``_CHAPTER_RE``): "CHAPTER 3
    CHARACTER CLASSES", "APPENDIX A ...". Ancestors that are subsections, running
    titles, or the ToC never match, and a section with no chapter marker above it
    (e.g. a monster in an alphabetical bestiary) stays flat.

    Only a *content* block (never a SectionHeader) should be passed as
    ``hier_block``: a header block's own ``section_hierarchy`` is stale (it still
    lists the previous sibling at its level, see ``effective_section_id``), which
    would graft a sibling on as a bogus parent. Callers pass ``None`` for
    header-only runs, degrading to the bare ``leaf`` rather than risk that.
    """
    if not leaf:
        return leaf
    sh = (hier_block or {}).get("section_hierarchy") or {}
    for level in sorted(sh, key=lambda k: int(k)):  # shallowest first
        txt = headers.get(sh[level], "").strip()
        if not txt or txt == leaf:
            continue
        # The shallowest chapter-marked ancestor is this section's chapter; pair
        # it with the leaf and stop. Non-chapter ancestors (subsections, running
        # titles, the ToC) are skipped, so a section with no chapter above it
        # stays flat rather than nesting under noise.
        if _CHAPTER_RE.match(txt):
            return f"{txt}/{leaf}"
    return leaf


# Structural furniture headers that leak into Marker's running section_hierarchy
# (the ToC page roots every early section under CONTENTS). Dropped from the
# extraction-context breadcrumb so it reflects real nesting, not page furniture.
_HIERARCHY_FURNITURE = frozenset({"CONTENTS", "TABLE OF CONTENTS", "INDEX"})


def _section_hierarchy_path(
    hier_block: dict | None, headers: dict[str, str], leaf: str | None
) -> str | None:
    """Full ancestor breadcrumb for the run's section, shallowest first, joined by
    " > " and ending at ``leaf`` (e.g. "Chapter 3: Magic Items > Armor > Armor of
    Vulnerability"). Extraction CONTEXT ONLY: it never feeds the reader/nav (which
    keep the 2-level ``section_path``), so its extra ancestry depth is a feature
    here, not the noise it would be in a menu.

    Same trust rule as ``_section_breadcrumb``: read ancestry only off a *content*
    block (a SectionHeader's own ``section_hierarchy`` is stale, listing the
    previous sibling at its level), so ``hier_block`` must be a content block and
    header-only runs pass ``None`` (degrading to the bare ``leaf``). Structural
    furniture (CONTENTS/INDEX), empty headers, adjacent duplicates, and a level
    equal to the leaf are dropped so the path reflects real nesting. Returns the
    bare ``leaf`` when there is no usable ancestry, matching how a chunk with no
    hierarchy still gets its leaf heading.
    """
    if not leaf:
        return leaf
    sh = (hier_block or {}).get("section_hierarchy") or {}
    parts: list[str] = []
    for level in sorted(sh, key=lambda k: int(k)):  # shallowest first
        txt = headers.get(sh[level], "").strip()
        if not txt or txt.upper() in _HIERARCHY_FURNITURE or txt == leaf:
            continue
        if parts and parts[-1] == txt:
            continue
        parts.append(txt)
    parts.append(leaf)
    if len(parts) == 1:
        return leaf
    return " > ".join(parts)


def parse_image_block(html: str) -> tuple[str, str, str]:
    """From a Picture block's html, return (src_filename, alt, caption)."""
    src_m = _IMG_SRC_RE.search(html)
    alt_m = _IMG_ALT_RE.search(html)
    desc_m = _IMG_DESC_RE.search(html) or _IMG_DESC_FALLBACK_RE.search(html)
    src = src_m.group(1) if src_m else ""
    alt = alt_m.group(1) if alt_m else ""
    caption = html_to_text(desc_m.group(1)) if desc_m else ""
    return _html.unescape(src), _html.unescape(alt), caption


def _image_content(alt: str, caption: str) -> str:
    """Image-chunk content: prefer the rich LLM caption, fall back to alt text."""
    return caption.strip() or alt.strip()


def to_chunks(doc: dict, *, image_key_prefix: str) -> list[dict]:
    """Convert a Marker ``JSONOutput`` dict to grimoire chunk dicts.

    ``image_key_prefix`` is prepended to each image's src filename to form its
    ``image_ref`` (our S3 key), e.g.
    the S3 URI of ``books/monster-manual/raw/img/`` in the bucket.

    Text chunks are contiguous runs of blocks sharing the same section name (in
    document order): Marker emits a monster's lore and its stat block under two
    separate same-named SectionHeaders, so grouping by run-of-same-name (not by
    header id) keeps each monster whole in one chunk. A new, differently-named
    header breaks the run. Image chunks are one per Picture and never break a
    run. Empty-content chunks are dropped (the loader requires non-empty content).
    """
    headers = build_header_text(doc)
    # (document_order, chunk) pairs: the reader reconstructs the printed book
    # from manifest line order (the loader assigns seq from it), so image
    # chunks must interleave where their Picture block sits, not append after
    # every text chunk. Order key is the emitting block's index in document
    # order (a run keys on its FIRST block, so a picture inside or after a run
    # sorts between that run and the next). Text chunking itself is untouched:
    # runs never break at pictures, so chunk_refs and content stay identical
    # and a reload rewrites seq without re-embedding.
    ordered: list[tuple[int, dict]] = []
    run: dict | None = None  # {key, chunk_ref, section_path, parts, order}

    def flush() -> None:
        if not run or not run["parts"]:
            return
        body = "\n\n".join(run["parts"]).strip()
        if not body:
            return
        leaf = run["section_path"]
        # The extractor sees only `content`, so the section/monster name must
        # live in the text itself (not just section_path) for the entity to be
        # named reliably. Prepend the *leaf* name (never the full breadcrumb) as
        # a title line unless already leading.
        if leaf and not body.upper().startswith(leaf.upper()):
            body = f"{leaf}\n\n{body}"
        # Stored path is the chapter/section/leaf breadcrumb (from the run's
        # first content block's trustworthy ancestry); the leaf alone when the
        # run has no content block to read ancestry from. section_hierarchy is the
        # FULL ancestor path (extraction context only); both read the same
        # trustworthy hier_block, so neither changes the run's boundaries.
        sp = _section_breadcrumb(run["hier_block"], headers, leaf)
        sh = _section_hierarchy_path(run["hier_block"], headers, leaf)
        ordered.append(
            (
                run["order"],
                {
                    "chunk_ref": run["chunk_ref"],
                    "content": body,
                    "section_path": sp,
                    "section_hierarchy": sh,
                },
            )
        )

    for idx, block in enumerate(iter_blocks(doc)):
        btype = block.get("block_type")
        if btype in _NON_CONTENT:
            continue

        if btype == "Picture":
            src, alt, caption = parse_image_block(block.get("html") or "")
            content = _image_content(alt, caption)
            if content:
                img_sid = effective_section_id(block, headers)
                img_leaf = headers.get(img_sid) if img_sid else None
                # A Picture is a content block, so its own section_hierarchy is
                # trustworthy ancestry: read the breadcrumb straight off it.
                ordered.append(
                    (
                        idx,
                        {
                            "chunk_ref": block.get("id", ""),
                            "content": content,
                            "section_path": _section_breadcrumb(
                                block, headers, img_leaf
                            ),
                            "section_hierarchy": _section_hierarchy_path(
                                block, headers, img_leaf
                            ),
                            "image_ref": (image_key_prefix + src) if src else None,
                        },
                    )
                )
            continue

        text = html_to_text(block.get("html"))
        if not text:
            continue
        sid = effective_section_id(block, headers)
        section_path = headers.get(sid) if sid else None
        # Run key is the section *name* so two adjacent same-named sections
        # merge; nameless blocks fall back to their page so they do not all
        # collapse into one giant None run.
        key = section_path or _page_of(block)
        if run is None or run["key"] != key:
            flush()
            run = {
                "key": key,
                # chunk_ref must be unique per run (it is the upsert key with
                # book_id). Use the run's first block id, which is globally
                # unique in Marker output: the effective section id is NOT unique
                # because same-name runs deliberately share it, and non-adjacent
                # runs (the family-of-monsters layout) would collide and
                # overwrite each other on load.
                "chunk_ref": block.get("id") or _page_of(block),
                "section_path": section_path or None,
                # First non-header block of the run, read at flush for the
                # section's ancestry. A SectionHeader's own hierarchy is stale
                # (see _section_breadcrumb), so headers never fill this slot.
                "hier_block": None,
                "parts": [],
                "order": idx,
            }
        if btype != "SectionHeader" and run["hier_block"] is None:
            run["hier_block"] = block
        run["parts"].append(text)
    flush()

    # Stable sort: an image emitted at idx between two runs' first-block
    # indices lands between them, reconstructing print order.
    ordered.sort(key=lambda pair: pair[0])
    return [chunk for _order, chunk in ordered]


def write_ndjson(chunks: list[dict], out) -> int:
    """Write chunk dicts as NDJSON (image_ref omitted when None). Returns count."""
    n = 0
    for c in chunks:
        line = {k: v for k, v in c.items() if v is not None}
        out.write(json.dumps(line, ensure_ascii=False) + "\n")
        n += 1
    return n


def convert_file(
    input_json: str, *, book_id: str, bucket: str = "grimoire"
) -> list[dict]:
    with open(input_json, encoding="utf-8") as f:
        doc = json.load(f)
    # Full S3 URI so image_ref is the complete, self-describing location
    # imgproxy consumes directly (bucket and key), no bucket-prefixing needed
    # at render time.
    image_key_prefix = s3_uri(bucket, f"books/{book_id}/raw/img/")
    return to_chunks(doc, image_key_prefix=image_key_prefix)


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("input", help="Marker output.json")
    ap.add_argument("--book-id", required=True, help="book id (S3 path + source_book)")
    ap.add_argument("--bucket", default="grimoire", help="S3 bucket for image_ref URIs")
    ap.add_argument(
        "-o", "--out", default="-", help="output NDJSON path ('-' for stdout)"
    )
    args = ap.parse_args(argv)

    chunks = convert_file(args.input, book_id=args.book_id, bucket=args.bucket)
    if args.out == "-":
        n = write_ndjson(chunks, sys.stdout)
    else:
        with open(args.out, "w", encoding="utf-8") as f:
            n = write_ndjson(chunks, f)
    texts = sum(1 for c in chunks if c.get("image_ref") is None)
    print(
        f"wrote {n} chunks ({texts} text, {n - texts} image) to {args.out}",
        file=sys.stderr,
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
