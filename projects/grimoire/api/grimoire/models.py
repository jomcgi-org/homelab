"""SQLModel definitions for the grimoire schema.

Mirrors chart/migrations/20260703070000_grimoire_schema.sql - keep in sync.
CTI entity spine + typed detail tables per the Grimoire hot-tier schema
(projects/monolith/ARCHITECTURE.md, section 6); jsonb reserved for
irregular nested display-only payloads (speed/ability_scores/actions/traits,
classes, sheet, properties, revealed_details).
"""

import uuid
from datetime import UTC, datetime, timezone
from typing import Literal

from pgvector.sqlalchemy import Vector
from sqlalchemy import (
    BigInteger,
    Boolean,
    CheckConstraint,
    Column,
    Computed,
    DateTime,
    ForeignKey,
    Index,
    Integer,
    REAL,
    String,
    UniqueConstraint,
    false,
    func,
    text,
)
from sqlalchemy.dialects.postgresql import ARRAY, JSONB
from sqlalchemy.dialects.postgresql import UUID as PG_UUID
from sqlmodel import JSON, Field, SQLModel

from grimoire.audience import (
    AUDIENCE_PC_IDS_TYPE,
    AUDIENCE_TYPE,
    AUTHOR_MEMBER_ID_TYPE,
    NULLABLE_AUDIENCE_PC_IDS_TYPE,
    AudienceKind,
)

# Mirror of the CHECK constraint in
# chart/migrations/20260703070000_grimoire_schema.sql, expanded by
# 20260705150000_grimoire_extraction_v4.sql to the generic typed-extraction set
# (lore + gameplay + mechanics) and by 20260706010000_grimoire_table_type.sql with
# the mechanics `table` type - keep in sync. Grouped by the DERIVED category: lore
# (unchanged from v1), gameplay (event/quest), mechanics (D&D game rules).
EntityType = Literal[
    # lore
    "creature",
    "spell",
    "location",
    "npc",
    "faction",
    "deity",
    "item",
    # gameplay
    "event",
    "quest",
    # mechanics
    "condition",
    "feat",
    "race",
    "background",
    "class",
    "subclass",
    "class_feature",
    "action",
    "rule",
    # a table/list of options captured as ONE entity (v6): a treasure or magic-item
    # table, a spell list, a class progression, a random-encounter table.
    "table",
]
# Category is DERIVED from entity_type by a stored generated column (see
# _ENTITY_CATEGORY_EXPR / the migration), never written by the app.
Category = Literal["lore", "gameplay", "mechanics"]
# Temporality is set only for event/quest (nullable everywhere else).
Temporality = Literal["historical", "present", "future"]
SourceType = Literal["extracted", "homebrew"]
MemberRole = Literal["dm", "player"]
CharacterSheetStatus = Literal["draft", "submitted", "approved", "returned"]
EmbeddableKind = Literal["entity", "chunk", "transcript", "note", "event", "fact"]
AliasCandidateStatus = Literal["pending", "approved", "rejected", "stale", "merged"]
SessionStatus = Literal["active", "paused", "ended"]
TranscriptState = Literal["off", "on", "paused"]
EventKind = Literal[
    "narration", "action", "roll", "reveal", "handout", "turn", "system", "utterance"
]
GrantScope = Literal["full", "partial", "name_only"]
# Mirror of the CHECK constraint in
# chart/migrations/20260703120000_grimoire_chunk_extraction.sql - keep in sync.
ExtractionStatus = Literal["ok", "empty"]
VerificationStatus = Literal["verified", "corrected", "unverifiable"]

# Postgres stores true UUIDs; SQLite (test fixtures) falls back to a plain
# string column, matching the pattern in knowledge/models.py's _STRING_ARRAY
# / _JSONB variant columns.
_UUID = PG_UUID(as_uuid=False).with_variant(String(36), "sqlite")
# Postgres uses JSONB (matching the migration); SQLite falls back to JSON.
_JSONB = JSONB().with_variant(JSON(), "sqlite")
_UUID_ARRAY = ARRAY(PG_UUID(as_uuid=False)).with_variant(JSON(), "sqlite")


def _uuid_column(
    *,
    primary_key: bool = False,
    nullable: bool = True,
    fk: str | None = None,
    ondelete: str | None = None,
) -> Column:
    # SQLModel's Field(foreign_key=...) is not supported alongside sa_column,
    # so the FK constraint is attached directly to the Column here.
    args = [_UUID] if fk is None else [_UUID, ForeignKey(fk, ondelete=ondelete)]
    return Column(*args, primary_key=primary_key, nullable=nullable)


# Type -> category derivation (spec v4): a stored generated column so category is
# ALWAYS a clean function of entity_type on both Postgres (the migration) and
# SQLite (create_all fixtures). spell stays in lore here; the mechanics surface
# unions spell in at QUERY time (category='mechanics' OR entity_type='spell'), not
# at the column level. Mirror of the CASE in
# 20260705150000_grimoire_extraction_v4.sql - keep in sync.
_ENTITY_CATEGORY_EXPR = (
    "CASE "
    "WHEN entity_type IN ("
    "'creature', 'spell', 'location', 'npc', 'faction', 'deity', 'item'"
    ") THEN 'lore' "
    "WHEN entity_type IN ('event', 'quest') THEN 'gameplay' "
    "ELSE 'mechanics' END"
)


class Entity(SQLModel, table=True):
    __tablename__ = "entity"
    __table_args__ = (
        CheckConstraint(
            "entity_type IN ("
            "'creature', 'spell', 'location', 'npc', 'faction', 'deity', 'item', "
            "'event', 'quest', "
            "'condition', 'feat', 'race', 'background', 'class', 'subclass', "
            "'class_feature', 'action', 'rule', 'table')",
            name="entity_entity_type_chk",
        ),
        CheckConstraint(
            "source_type IN ('extracted', 'homebrew')",
            name="entity_source_type_chk",
        ),
        CheckConstraint(
            "temporality IS NULL OR temporality IN ('historical', 'present', 'future')",
            name="entity_temporality_chk",
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    # Generated app-side (not relying on the migration's DEFAULT
    # gen_random_uuid(), which SQLite create_all fixtures cannot run) so the
    # id is populated the same way on both backends.
    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    entity_type: EntityType = Field(sa_column=Column(String, nullable=False))
    name: str
    # DERIVED, never written: a stored generated column over entity_type. Read
    # after a flush/refresh; the app must not pass a value (the DB computes it).
    category: Category | None = Field(
        default=None,
        sa_column=Column(
            String, Computed(_ENTITY_CATEGORY_EXPR, persisted=True), nullable=False
        ),
    )
    # Set only for event/quest (the DB CHECK allows NULL for every other type).
    temporality: Temporality | None = Field(
        default=None, sa_column=Column(String, nullable=True)
    )
    # Generic typed-detail payload for the gameplay/mechanics types that have no
    # dedicated detail table (event/quest/condition/feat/.../rule). creature,
    # location, npc, and spell keep their own typed detail tables and do NOT use
    # this column. Postgres JSONB, SQLite JSON.
    detail: dict | None = Field(default=None, sa_column=Column(_JSONB))
    source_type: SourceType = Field(
        default="extracted", sa_column=Column(String, nullable=False)
    )
    is_global: bool = True
    source_book: str | None = None
    # Parent-place key for a location that is its own keyed entry (a dungeon
    # room's containing site), lower-cased. Keeps same-named rooms in different
    # dungeons/books distinct under the otherwise-global (entity_type,
    # lower(name)) dedup; NULL for non-location entities and for prose location
    # references that name no site. Mirror of the column added in
    # 20260706000000_grimoire_extraction_hardening.sql.
    site: str | None = None
    created_in_session: str | None = Field(default=None, sa_column=_uuid_column())
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True)),
    )


class EntityCreature(SQLModel, table=True):
    __tablename__ = "entity_creature"
    __table_args__ = {"schema": "grimoire", "extend_existing": True}

    entity_id: str = Field(
        sa_column=_uuid_column(
            primary_key=True, nullable=False, fk="grimoire.entity.id"
        ),
    )
    size: str | None = None
    creature_type: str | None = None
    ac: int | None = None
    hp_avg: int | None = None
    cr: float | None = None
    speed: dict = Field(default_factory=dict, sa_column=Column(_JSONB))
    ability_scores: dict = Field(default_factory=dict, sa_column=Column(_JSONB))
    actions: dict = Field(default_factory=dict, sa_column=Column(_JSONB))
    traits: dict = Field(default_factory=dict, sa_column=Column(_JSONB))


class EntitySpell(SQLModel, table=True):
    __tablename__ = "entity_spell"
    __table_args__ = {"schema": "grimoire", "extend_existing": True}

    entity_id: str = Field(
        sa_column=_uuid_column(
            primary_key=True, nullable=False, fk="grimoire.entity.id"
        ),
    )
    level: int | None = None
    school: str | None = None
    casting_time: str | None = None
    range: str | None = None
    components: str | None = None
    duration: str | None = None
    classes: dict = Field(default_factory=dict, sa_column=Column(_JSONB))
    description: str | None = None


class EntityLocation(SQLModel, table=True):
    __tablename__ = "entity_location"
    __table_args__ = {"schema": "grimoire", "extend_existing": True}

    entity_id: str = Field(
        sa_column=_uuid_column(
            primary_key=True, nullable=False, fk="grimoire.entity.id"
        ),
    )
    location_type: str | None = None
    region: str | None = None
    description: str | None = None


class EntityNpc(SQLModel, table=True):
    __tablename__ = "entity_npc"
    __table_args__ = {"schema": "grimoire", "extend_existing": True}

    entity_id: str = Field(
        sa_column=_uuid_column(
            primary_key=True, nullable=False, fk="grimoire.entity.id"
        ),
    )
    race: str | None = None
    occupation: str | None = None
    disposition: str | None = None
    description: str | None = None


class KnowledgeChunk(SQLModel, table=True):
    __tablename__ = "knowledge_chunk"
    __table_args__ = (
        UniqueConstraint(
            "book_id", "chunk_ref", name="knowledge_chunk_book_id_chunk_ref_key"
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    # Generated app-side (not relying on the migration's DEFAULT
    # gen_random_uuid(), which SQLite create_all fixtures cannot run) so the
    # id is populated the same way on both backends.
    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    book_id: str
    chunk_ref: str
    content: str
    section_path: str | None = None
    # Full section-ancestry breadcrumb (e.g. "Chapter 3: Magic Items > Armor >
    # Armor of Vulnerability"), joined by " > ", shallowest ancestor first. Used
    # ONLY as extraction context (the user message's Section: line), never for the
    # reader/nav (that stays on the 2-level section_path). NULL for chunks loaded
    # before the backfill; extraction falls back to section_path. Extraction-only
    # metadata, so a change never re-embeds. Mirror of the column added in
    # 20260705130000_grimoire_chunk_section_hierarchy.sql.
    section_hierarchy: str | None = None
    # Reading-order position within a book, 0-based, assigned by the loader from
    # NDJSON line order (ingest._upsert_book_chunks). created_at is unreliable for
    # ordering (bulk upserts share a timestamp; re-uploads mutate in place), so
    # every reading-order read path (section tree, chunk reader, paged list)
    # orders by seq instead. Mirror of the column added in
    # 20260703250000_grimoire_chunk_seq_and_book.sql.
    seq: int | None = None
    # Full object storage URI of the source illustration for image-derived chunks (Marker
    # Picture blocks); NULL for text chunks. Stored so the app can later render
    # the image (via imgproxy) alongside the retrieved chunk. Mirror of the
    # column added in 20260703130000_grimoire_chunk_image_ref.sql.
    image_ref: str | None = None
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True)),
    )


class Book(SQLModel, table=True):
    """Human-facing metadata for a loaded book.

    book_id is a slug/UUID everywhere else in the schema; this table gives it a
    display_name (defaulting to the id until renamed from the Library UI) so the
    app never has to show a raw id. The loader upserts one row per book it sees
    (ingest._upsert_book), and PATCH /books/{book_id} renames it. Mirror of
    20260703250000_grimoire_chunk_seq_and_book.sql.
    """

    __tablename__ = "book"
    __table_args__ = {"schema": "grimoire", "extend_existing": True}

    # book_id is a caller-supplied slug/UUID (the S3 path segment), not a
    # generated surrogate, so the string id is the primary key directly.
    id: str = Field(sa_column=Column(String, primary_key=True, nullable=False))
    display_name: str
    # Gates the public full-text Reader: copyrighted books are listed on the
    # public Library and power the transformative surfaces (Entities/Chat/
    # Explore), but their verbatim text/images are never served publicly. See
    # library.is_book_copyrighted and 20260709120000_grimoire_book_copyrighted.sql.
    # Defaults TRUE so a newly ingested book fails closed (Reader locked) until
    # explicitly classified open (ingest.OPEN_LICENSE_BOOK_IDS).
    copyrighted_content: bool = Field(
        default=True,
        sa_column=Column(Boolean, nullable=False, server_default=text("true")),
    )
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True)),
    )


class Adventure(SQLModel, table=True):
    """One self-contained runnable module within a book (structural layer).

    Boundaries are a contiguous ``seq`` range over the book's chunks; entity
    membership is derived by join (see grimoire.adventure_entity), never
    re-extracted. Mirror of 20260705160000_grimoire_adventure.sql.
    """

    __tablename__ = "adventure"
    __table_args__ = (
        UniqueConstraint("book_id", "name", name="adventure_book_id_name_key"),
        UniqueConstraint("book_id", "seq", name="adventure_book_id_seq_key"),
        {"schema": "grimoire", "extend_existing": True},
    )

    # Generated app-side (not relying on the migration's DEFAULT
    # gen_random_uuid(), which SQLite create_all fixtures cannot run) so the
    # id is populated the same way on both backends.
    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    book_id: str
    name: str
    seq: int
    summary: str | None = None
    level_range: str | None = None
    start_seq: int
    end_seq: int | None = None
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True)),
    )


class ChunkEntityMention(SQLModel, table=True):
    __tablename__ = "chunk_entity_mention"
    # Pure association table: the (chunk_id, entity_id) pair is the natural key,
    # so it is the composite PRIMARY KEY (matching the migration) rather than a
    # surrogate id column. A separate id would be the only non-UUID surrogate PK
    # in the schema, and it was never read for its value (only as an existence
    # probe), so dropping it keeps model and migration in lockstep.
    __table_args__ = {"schema": "grimoire", "extend_existing": True}

    chunk_id: str = Field(
        sa_column=_uuid_column(
            primary_key=True, nullable=False, fk="grimoire.knowledge_chunk.id"
        ),
    )
    entity_id: str = Field(
        sa_column=_uuid_column(
            primary_key=True, nullable=False, fk="grimoire.entity.id"
        ),
    )
    mention_text: str | None = None


class ChunkExtraction(SQLModel, table=True):
    """Processed-marker: one row per (chunk, model, prompt_version) successfully
    extracted. Presence means "this chunk is done under this exact model +
    prompt version"; absence means pending. The key stores the prompt VERSION
    LABEL (``v1``, ``v2``, ...), not a sha256 of the prompt text, so promoting a
    prompt is a deliberate pointer move rather than an accidental byte-diff (see
    extract.PROMPT_VERSIONS). We record status='empty' for zero-yield chunks (so
    they aren't re-run forever) but write NOTHING here on failure:
    ChunkExtractionAttempt says when the chunk may run again. The key deliberately
    excludes a chunk content hash (in-place content edits are out of scope;
    re-loading a changed chunk under a seen model+version will not re-extract
    until content hashing is added). Mirror of the column swap in
    chart/migrations/20260705120000_grimoire_prompt_version.sql."""

    __tablename__ = "chunk_extraction"
    __table_args__ = (
        CheckConstraint(
            "status IN ('ok', 'empty')",
            name="chunk_extraction_status_chk",
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    chunk_id: str = Field(
        sa_column=_uuid_column(
            primary_key=True, nullable=False, fk="grimoire.knowledge_chunk.id"
        )
    )
    model: str = Field(sa_column=Column(String, primary_key=True, nullable=False))
    prompt_version: str = Field(
        sa_column=Column(String, primary_key=True, nullable=False)
    )
    status: ExtractionStatus = Field(sa_column=Column(String, nullable=False))
    extracted_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True), nullable=False),
    )


class ChunkExtractionAttempt(SQLModel, table=True):
    """One row per (chunk, model, prompt_version) that was tried and has no
    ChunkExtraction marker yet. The chunk is not selected again before
    ``retry_at``. No hub migration made this table: data/resources/schema.sql
    adds it to the restored schema (HOME-2069)."""

    __tablename__ = "chunk_extraction_attempt"
    __table_args__ = ({"schema": "grimoire", "extend_existing": True},)

    chunk_id: str = Field(
        sa_column=_uuid_column(
            primary_key=True,
            nullable=False,
            fk="grimoire.knowledge_chunk.id",
            ondelete="CASCADE",
        )
    )
    model: str = Field(sa_column=Column(String, primary_key=True, nullable=False))
    prompt_version: str = Field(
        sa_column=Column(String, primary_key=True, nullable=False)
    )
    attempts: int = Field(sa_column=Column(Integer, nullable=False))
    retry_at: datetime = Field(
        sa_column=Column(DateTime(timezone=True), nullable=False)
    )


class EntityVerification(SQLModel, table=True):
    """Successful verifier marker keyed by entity and verifier version.

    Corrections and this marker are committed in the same transaction. A missing
    row therefore always means the entity is safe to retry for that version.
    """

    __tablename__ = "entity_verification"
    __table_args__ = (
        CheckConstraint(
            "status IN ('verified', 'corrected', 'unverifiable')",
            name="entity_verification_status_chk",
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    entity_id: str = Field(
        sa_column=_uuid_column(
            primary_key=True, nullable=False, fk="grimoire.entity.id"
        )
    )
    verifier_version: str = Field(
        sa_column=Column(String, primary_key=True, nullable=False)
    )
    status: VerificationStatus = Field(sa_column=Column(String, nullable=False))
    # Validated field outcomes, including correction values and cited mention
    # chunk ids. Source text is not duplicated here.
    result: dict = Field(default_factory=dict, sa_column=Column(_JSONB, nullable=False))
    verified_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True), nullable=False),
    )


class Relationship(SQLModel, table=True):
    __tablename__ = "relationship"
    __table_args__ = (
        UniqueConstraint(
            "from_entity_id",
            "to_entity_id",
            "rel_type",
            name="relationship_from_entity_id_to_entity_id_rel_type_key",
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    # Generated app-side (not relying on the migration's DEFAULT
    # gen_random_uuid(), which SQLite create_all fixtures cannot run) so the
    # id is populated the same way on both backends.
    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    from_entity_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.entity.id"),
    )
    to_entity_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.entity.id"),
    )
    rel_type: str
    properties: dict = Field(default_factory=dict, sa_column=Column(_JSONB))
    # The knowledge_chunk this edge was first extracted from (provenance). Dedup
    # is on the (from, to, rel_type) triple, so the first writer's chunk wins and
    # a later duplicate never overwrites it. Nullable: edges written before this
    # column, and any future non-extraction writer, have NULL. Mirror of the
    # column added in 20260706000000_grimoire_extraction_hardening.sql.
    chunk_id: str | None = Field(
        default=None,
        sa_column=_uuid_column(nullable=True, fk="grimoire.knowledge_chunk.id"),
    )


class Embedding(SQLModel, table=True):
    __tablename__ = "embedding"
    __table_args__ = (
        CheckConstraint(
            "embeddable_kind IN ('entity', 'chunk', 'transcript', 'note', 'event', 'fact')",
            name="embedding_embeddable_kind_chk",
        ),
        CheckConstraint(
            "(embeddable_kind IN ('entity', 'chunk') AND campaign_id IS NULL "
            "AND audience IS NULL AND audience_pc_ids IS NULL AND dm_readable IS NULL) OR "
            "(embeddable_kind IN ('note', 'event', 'transcript', 'fact') "
            "AND campaign_id IS NOT NULL AND audience IS NOT NULL "
            "AND audience_pc_ids IS NOT NULL AND "
            "((embeddable_kind = 'note' AND audience IN ('character', 'party', 'dm') "
            "AND dm_readable IS NOT NULL) OR "
            "(embeddable_kind IN ('event', 'transcript') "
            "AND audience IN ('table', 'dm', 'pcs')) OR "
            "(embeddable_kind = 'fact' AND audience IN ('table', 'pcs') "
            "AND author_member_id IS NULL AND dm_readable IS NULL)))",
            name="embedding_play_audience_chk",
        ),
        Index(
            "embedding_campaign_kind_idx",
            "campaign_id",
            "embeddable_kind",
            postgresql_where=text("campaign_id IS NOT NULL"),
            sqlite_where=text("campaign_id IS NOT NULL"),
        ),
        UniqueConstraint(
            "embeddable_kind",
            "embeddable_id",
            "model",
            name="embedding_embeddable_kind_embeddable_id_model_key",
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    # Generated app-side (not relying on the migration's DEFAULT
    # gen_random_uuid(), which SQLite create_all fixtures cannot run) so the
    # id is populated the same way on both backends.
    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    embeddable_kind: EmbeddableKind = Field(sa_column=Column(String, nullable=False))
    embeddable_id: str = Field(sa_column=_uuid_column(nullable=False))
    model: str
    dim: int
    vector: list[float] = Field(sa_column=Column(Vector(1024), nullable=False))
    campaign_id: str | None = Field(
        default=None,
        sa_column=_uuid_column(fk="grimoire.campaign.id", ondelete="CASCADE"),
    )
    audience: str | None = Field(default=None, sa_column=Column(String))
    audience_pc_ids: list[str] | None = Field(
        default=None, sa_column=Column(NULLABLE_AUDIENCE_PC_IDS_TYPE, nullable=True)
    )
    author_member_id: str | None = Field(
        default=None, sa_column=Column(AUTHOR_MEMBER_ID_TYPE, nullable=True)
    )
    dm_readable: bool | None = Field(default=None, sa_column=Column(Boolean))
    content_hash: str | None = Field(default=None, sa_column=Column(String))


class AliasCandidate(SQLModel, table=True):
    """Durable review record for one conservative short/full-name alias pair.

    Entity ids deliberately are not foreign keys. A successfully merged candidate
    remains an audit record after the short-name entity is deleted.
    """

    __tablename__ = "alias_candidate"
    __table_args__ = (
        CheckConstraint(
            "status IN ('pending', 'approved', 'rejected', 'stale', 'merged')",
            name="alias_candidate_status_chk",
        ),
        UniqueConstraint(
            "short_entity_id",
            "full_entity_id",
            name="alias_candidate_short_entity_id_full_entity_id_key",
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    short_entity_id: str = Field(sa_column=_uuid_column(nullable=False))
    full_entity_id: str = Field(sa_column=_uuid_column(nullable=False))
    entity_type: str
    source_book: str
    short_name: str
    full_name: str
    short_site: str | None = None
    full_site: str | None = None
    short_temporality: str | None = None
    full_temporality: str | None = None
    signal_version: str
    evidence: list = Field(
        default_factory=list, sa_column=Column(_JSONB, nullable=False)
    )
    evidence_count: int = 0
    state_hash: str
    status: AliasCandidateStatus = Field(
        default="pending", sa_column=Column(String, nullable=False)
    )
    survivor_entity_id: str | None = Field(
        default=None, sa_column=_uuid_column(nullable=True)
    )
    approved_state_hash: str | None = None
    approved_by: str | None = None
    approved_at: datetime | None = Field(
        default=None, sa_column=Column(DateTime(timezone=True))
    )
    rejected_state_hash: str | None = None
    rejected_by: str | None = None
    rejected_at: datetime | None = Field(
        default=None, sa_column=Column(DateTime(timezone=True))
    )
    reopened_by: str | None = None
    reopened_at: datetime | None = Field(
        default=None, sa_column=Column(DateTime(timezone=True))
    )
    merged_at: datetime | None = Field(
        default=None, sa_column=Column(DateTime(timezone=True))
    )
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True)),
    )
    updated_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True)),
    )


class AppUser(SQLModel, table=True):
    __tablename__ = "app_user"
    __table_args__ = (
        CheckConstraint(
            "email = lower(trim(email)) AND email <> ''",
            name="app_user_email_normalized_chk",
        ),
        UniqueConstraint("email", name="app_user_email_key"),
        UniqueConstraint("issuer", "subject", name="app_user_identity_key"),
        CheckConstraint(
            "(issuer IS NULL) = (subject IS NULL)", name="app_user_identity_pair_chk"
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    email: str = Field(sa_column=Column(String, nullable=False))
    issuer: str | None = Field(default=None, sa_column=Column(String))
    subject: str | None = Field(default=None, sa_column=Column(String))
    display_name: str | None = None
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True)),
    )


class CampaignInvitation(SQLModel, table=True):
    __tablename__ = "campaign_invitation"
    __table_args__ = (
        Index("campaign_invitation_inbox_idx", "invitee_id", "status"),
        UniqueConstraint(
            "campaign_id", "invitee_id", name="campaign_invitation_recipient_key"
        ),
        CheckConstraint(
            "status IN ('pending', 'accepted', 'declined', 'revoked')",
            name="campaign_invitation_status_chk",
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    campaign_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.campaign.id")
    )
    invitee_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.app_user.id")
    )
    invited_by_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.app_user.id")
    )
    status: str = Field(default="pending", sa_column=Column(String, nullable=False))
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True)),
    )


class CampaignJoinLink(SQLModel, table=True):
    __tablename__ = "campaign_join_link"
    __table_args__ = (
        UniqueConstraint("token_digest", name="campaign_join_link_digest_key"),
        Index("campaign_join_link_campaign_idx", "campaign_id", "status"),
        CheckConstraint(
            "status IN ('pending', 'accepted', 'revoked')",
            name="campaign_join_link_status_chk",
        ),
        CheckConstraint(
            "status = 'revoked' OR ((status = 'accepted') = (accepted_by_id IS NOT NULL))",
            name="campaign_join_link_acceptance_chk",
        ),
        {"schema": "grimoire", "extend_existing": True},
    )
    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    campaign_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.campaign.id")
    )
    recipient_id: str | None = Field(
        default=None, sa_column=_uuid_column(fk="grimoire.app_user.id")
    )
    invitee_email: str = Field(sa_column=Column(String, nullable=False))
    issued_by_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.app_user.id")
    )
    token_digest: str = Field(sa_column=Column(String, nullable=False))
    status: str = Field(default="pending", sa_column=Column(String, nullable=False))
    expires_at: datetime = Field(
        sa_column=Column(DateTime(timezone=True), nullable=False)
    )
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True), nullable=False),
    )
    accepted_by_id: str | None = Field(
        default=None, sa_column=_uuid_column(fk="grimoire.app_user.id")
    )
    enrollment_allowed: bool = Field(
        default=False, sa_column=Column(Boolean, nullable=False)
    )
    enrollment_username: str = Field(sa_column=Column(String, nullable=False))
    # Authentik's UUID is itself a credential. Never include it in API views,
    # exception messages, logs or telemetry. Needed only for retry/revocation.
    enrollment_id: str | None = Field(
        default=None, repr=False, sa_column=_uuid_column()
    )


class Campaign(SQLModel, table=True):
    __tablename__ = "campaign"
    __table_args__ = (
        CheckConstraint(
            "transcript_retention_days BETWEEN 1 AND 365",
            name="campaign_transcript_retention_days_chk",
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    # Generated app-side (not relying on the migration's DEFAULT
    # gen_random_uuid(), which SQLite create_all fixtures cannot run) so the
    # id is populated the same way on both backends.
    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    name: str
    transcript_retention_days: int = Field(
        default=30,
        sa_column=Column(Integer, nullable=False, server_default=text("30")),
    )
    dm_name: str | None = None
    notes_dm_readable_default: bool = Field(
        default=False,
        sa_column=Column(Boolean, nullable=False, server_default=text("false")),
    )
    owner_app_user_id: str | None = Field(
        default=None,
        sa_column=_uuid_column(fk="grimoire.app_user.id"),
    )
    # The book adventure the campaign starts from, or None. The factory adds
    # this column to the restored schema (data/resources/schema.sql, HOME-1861).
    adventure_id: str | None = Field(
        default=None,
        sa_column=_uuid_column(fk="grimoire.adventure.id"),
    )
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True)),
    )


class CampaignVoice(SQLModel, table=True):
    __tablename__ = "campaign_voice"
    __table_args__ = (
        UniqueConstraint(
            "campaign_id",
            "speaker_key",
            name="campaign_voice_campaign_id_speaker_key_key",
        ),
        CheckConstraint("rate BETWEEN 0.5 AND 2", name="campaign_voice_rate_chk"),
        CheckConstraint("pitch BETWEEN 0 AND 2", name="campaign_voice_pitch_chk"),
        {"schema": "grimoire", "extend_existing": True},
    )

    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    campaign_id: str = Field(
        sa_column=_uuid_column(
            nullable=False, fk="grimoire.campaign.id", ondelete="CASCADE"
        ),
    )
    speaker_key: str = Field(sa_column=Column(String, nullable=False))
    voice_hint: dict = Field(
        default_factory=dict,
        sa_column=Column(_JSONB, nullable=False, server_default=text("'{}'")),
    )
    rate: float = Field(
        default=1, sa_column=Column(REAL, nullable=False, server_default=text("1"))
    )
    pitch: float = Field(
        default=1, sa_column=Column(REAL, nullable=False, server_default=text("1"))
    )
    updated_at: datetime = Field(
        default_factory=lambda: datetime.now(timezone.utc),
        sa_column=Column(
            DateTime(timezone=True), nullable=False, server_default=func.now()
        ),
    )


class PlayerCharacter(SQLModel, table=True):
    __tablename__ = "player_character"
    __table_args__ = {"schema": "grimoire", "extend_existing": True}

    # Generated app-side (not relying on the migration's DEFAULT
    # gen_random_uuid(), which SQLite create_all fixtures cannot run) so the
    # id is populated the same way on both backends.
    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    campaign_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.campaign.id"),
    )
    player_name: str | None = None
    character_name: str
    class_name: str | None = None
    level: int | None = None
    sheet: dict = Field(default_factory=dict, sa_column=Column(_JSONB))


class CharacterSheetVersion(SQLModel, table=True):
    """One immutable-after-submission snapshot of a player's sheet."""

    __tablename__ = "character_sheet_version"
    __table_args__ = (
        CheckConstraint(
            "status IN ('draft', 'submitted', 'approved', 'returned')",
            name="character_sheet_version_status_chk",
        ),
        CheckConstraint(
            "version > 0",
            name="character_sheet_version_version_chk",
        ),
        CheckConstraint(
            "contract_version = 1",
            name="character_sheet_version_contract_version_chk",
        ),
        CheckConstraint(
            "(status = 'draft' AND submitted_at IS NULL AND decided_at IS NULL "
            "AND decided_by_email IS NULL AND decision_comment IS NULL) OR "
            "(status = 'submitted' AND submitted_at IS NOT NULL "
            "AND decided_at IS NULL AND decided_by_email IS NULL "
            "AND decision_comment IS NULL) OR "
            "(status = 'approved' AND submitted_at IS NOT NULL "
            "AND decided_at IS NOT NULL AND decided_by_email IS NOT NULL) OR "
            "(status = 'returned' AND submitted_at IS NOT NULL "
            "AND decided_at IS NOT NULL AND decided_by_email IS NOT NULL "
            "AND trim(decision_comment) <> '')",
            name="character_sheet_version_state_chk",
        ),
        UniqueConstraint(
            "player_character_id",
            "version",
            name="character_sheet_version_character_version_key",
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    campaign_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.campaign.id"),
    )
    player_character_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.player_character.id"),
    )
    version: int = Field(sa_column=Column(Integer, nullable=False))
    contract_version: int = Field(default=1, sa_column=Column(Integer, nullable=False))
    status: CharacterSheetStatus = Field(
        default="draft", sa_column=Column(String, nullable=False)
    )
    sheet: dict = Field(default_factory=dict, sa_column=Column(_JSONB, nullable=False))
    derived: dict = Field(
        default_factory=dict, sa_column=Column(_JSONB, nullable=False)
    )
    created_by_email: str = Field(sa_column=Column(String, nullable=False))
    submitted_at: datetime | None = Field(
        default=None, sa_column=Column(DateTime(timezone=True))
    )
    decided_at: datetime | None = Field(
        default=None, sa_column=Column(DateTime(timezone=True))
    )
    decision_comment: str | None = None
    decided_by_email: str | None = None
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True)),
    )
    updated_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True)),
    )


# ended_at is intentionally NULL until the session ends
class CampaignMember(SQLModel, table=True):
    __tablename__ = "campaign_member"
    __table_args__ = (
        CheckConstraint(
            "role IN ('dm', 'player')",
            name="campaign_member_role_chk",
        ),
        CheckConstraint(
            "role = 'player' OR player_character_id IS NULL",
            name="campaign_member_dm_character_chk",
        ),
        UniqueConstraint(
            "campaign_id",
            "app_user_id",
            name="campaign_member_campaign_id_app_user_id_key",
        ),
        UniqueConstraint(
            "campaign_id",
            "player_character_id",
            name="campaign_member_campaign_id_player_character_id_key",
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    campaign_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.campaign.id"),
    )
    app_user_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.app_user.id"),
    )
    role: MemberRole = Field(sa_column=Column(String, nullable=False))
    player_character_id: str | None = Field(
        default=None,
        sa_column=_uuid_column(fk="grimoire.player_character.id"),
    )
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True)),
    )


# revoked_at is NULL until consent is revoked
class TranscriptConsent(SQLModel, table=True):
    __tablename__ = "transcript_consent"
    __table_args__ = (
        CheckConstraint(
            "length(processor) BETWEEN 1 AND 120",
            name="transcript_consent_processor_chk",
        ),
        CheckConstraint(
            "revoked_at IS NULL OR revoked_at >= granted_at",
            name="transcript_consent_revoked_at_chk",
        ),
        Index(
            "transcript_consent_active_idx",
            "campaign_id",
            "member_id",
            unique=True,
            postgresql_where=text("revoked_at IS NULL"),
            sqlite_where=text("revoked_at IS NULL"),
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    campaign_id: str = Field(
        sa_column=_uuid_column(
            nullable=False, fk="grimoire.campaign.id", ondelete="CASCADE"
        ),
    )
    member_id: str = Field(
        sa_column=_uuid_column(
            nullable=False, fk="grimoire.campaign_member.id", ondelete="CASCADE"
        ),
    )
    processor: str = Field(sa_column=Column(String, nullable=False))
    granted_at: datetime = Field(
        default_factory=lambda: datetime.now(timezone.utc),
        sa_column=Column(
            DateTime(timezone=True), nullable=False, server_default=func.now()
        ),
    )
    revoked_at: datetime | None = Field(
        default=None, sa_column=Column(DateTime(timezone=True))
    )


# ended_at is NULL until the session ends
class GameSession(SQLModel, table=True):
    __tablename__ = "game_session"
    __table_args__ = (
        CheckConstraint(
            "status IN ('active', 'paused', 'ended')",
            name="game_session_status_chk",
        ),
        CheckConstraint(
            "transcript_state IN ('off', 'on', 'paused')",
            name="game_session_transcript_state_chk",
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    # Generated app-side (not relying on the migration's DEFAULT
    # gen_random_uuid(), which SQLite create_all fixtures cannot run) so the
    # id is populated the same way on both backends.
    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    campaign_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.campaign.id"),
    )
    status: SessionStatus = Field(
        default="active", sa_column=Column(String, nullable=False)
    )
    transcript_state: TranscriptState = Field(
        default="off",
        sa_column=Column(String, nullable=False, server_default=text("'off'")),
    )
    started_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True)),
    )
    ended_at: datetime | None = Field(
        default=None, sa_column=Column(DateTime(timezone=True))
    )
    # The single-active-session invariant (at most one non-ended session per
    # campaign) is a Postgres partial unique index
    # (idx_grimoire_game_session_one_active), not representable in SQLite
    # create_all fixtures; enforce it in application code on the write path.


# deleted_at is NULL until deletion
class InventoryItem(SQLModel, table=True):
    __tablename__ = "inventory_item"
    __table_args__ = (
        CheckConstraint(
            "owner_kind IN ('party', 'character')", name="inventory_item_kind_chk"
        ),
        CheckConstraint(
            "(owner_kind = 'party') = (player_character_id IS NULL)",
            name="inventory_item_owner_chk",
        ),
        CheckConstraint(
            "length(name) BETWEEN 1 AND 200", name="inventory_item_name_chk"
        ),
        CheckConstraint(
            "quantity BETWEEN 0 AND 1000000", name="inventory_item_quantity_chk"
        ),
        Index(
            "inventory_item_campaign_live_idx",
            "campaign_id",
            "owner_kind",
            "player_character_id",
            postgresql_where=text("deleted_at IS NULL"),
            sqlite_where=text("deleted_at IS NULL"),
        ),
        {"schema": "grimoire", "extend_existing": True},
    )
    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    campaign_id: str = Field(
        sa_column=_uuid_column(
            nullable=False, fk="grimoire.campaign.id", ondelete="CASCADE"
        )
    )
    owner_kind: Literal["party", "character"] = Field(
        sa_column=Column(String, nullable=False)
    )
    player_character_id: str | None = Field(
        default=None,
        sa_column=_uuid_column(fk="grimoire.player_character.id", ondelete="CASCADE"),
    )
    name: str = Field(sa_column=Column(String, nullable=False))
    entity_id: str | None = Field(
        default=None,
        sa_column=_uuid_column(fk="grimoire.entity.id", ondelete="SET NULL"),
    )
    quantity: int = Field(default=1, sa_column=Column(Integer, nullable=False))
    notes: str = Field(
        default="", sa_column=Column(String, nullable=False, server_default=text("''"))
    )
    hidden_from_party: bool = Field(
        default=False,
        sa_column=Column(Boolean, nullable=False, server_default=text("false")),
    )
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(
            DateTime(timezone=True), nullable=False, server_default=func.now()
        ),
    )
    updated_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(
            DateTime(timezone=True), nullable=False, server_default=func.now()
        ),
    )
    deleted_at: datetime | None = Field(
        default=None, sa_column=Column(DateTime(timezone=True))
    )


class InventoryChange(SQLModel, table=True):
    """Append-only audit; PostgreSQL's migration also guards direct UPDATE."""

    __tablename__ = "inventory_change"
    __table_args__ = (
        CheckConstraint(
            "action IN ('create', 'update', 'move', 'delete')",
            name="inventory_change_action_chk",
        ),
        CheckConstraint(
            "quantity_after BETWEEN 0 AND 1000000", name="inventory_change_quantity_chk"
        ),
        CheckConstraint("length(reason) <= 500", name="inventory_change_reason_chk"),
        CheckConstraint(
            "jsonb_typeof(changes) = 'object'", name="inventory_change_object_chk"
        ).ddl_if(dialect="postgresql"),
        CheckConstraint(
            "json_type(changes) = 'object'", name="inventory_change_object_chk"
        ).ddl_if(dialect="sqlite"),
        Index(
            "inventory_change_campaign_item_idx", "campaign_id", "item_id", "created_at"
        ),
        {"schema": "grimoire", "extend_existing": True},
    )
    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    campaign_id: str = Field(
        sa_column=_uuid_column(
            nullable=False, fk="grimoire.campaign.id", ondelete="CASCADE"
        )
    )
    item_id: str = Field(
        sa_column=_uuid_column(
            nullable=False, fk="grimoire.inventory_item.id", ondelete="CASCADE"
        )
    )
    who_member_id: str | None = Field(
        default=None,
        sa_column=_uuid_column(fk="grimoire.campaign_member.id", ondelete="SET NULL"),
    )
    action: Literal["create", "update", "move", "delete"] = Field(
        sa_column=Column(String, nullable=False)
    )
    delta: int = Field(sa_column=Column(Integer, nullable=False))
    quantity_after: int = Field(sa_column=Column(Integer, nullable=False))
    reason: str = Field(
        default="", sa_column=Column(String, nullable=False, server_default=text("''"))
    )
    changes: dict = Field(
        default_factory=dict,
        sa_column=Column(_JSONB, nullable=False, server_default=text("'{}'")),
    )
    session_id: str | None = Field(
        default=None,
        sa_column=_uuid_column(fk="grimoire.game_session.id", ondelete="SET NULL"),
    )
    event_id: str | None = Field(
        default=None,
        sa_column=_uuid_column(fk="grimoire.session_event.id", ondelete="SET NULL"),
    )
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(
            DateTime(timezone=True), nullable=False, server_default=func.now()
        ),
    )


class SessionInitiative(SQLModel, table=True):
    """Private encounter order; turn events store only the player projection."""

    __tablename__ = "session_initiative"
    __table_args__ = (
        CheckConstraint("round >= 1", name="session_initiative_round_chk"),
        CheckConstraint(
            "active_index >= 0", name="session_initiative_active_index_chk"
        ),
        CheckConstraint(
            "hidden_display IN ('mask', 'omit')",
            name="session_initiative_hidden_display_chk",
        ),
        CheckConstraint(
            "jsonb_typeof(entries) = 'array'", name="session_initiative_entries_chk"
        ).ddl_if(dialect="postgresql"),
        CheckConstraint(
            "json_type(entries) = 'array'", name="session_initiative_entries_chk"
        ).ddl_if(dialect="sqlite"),
        {"schema": "grimoire", "extend_existing": True},
    )

    session_id: str = Field(
        sa_column=_uuid_column(
            primary_key=True,
            nullable=False,
            fk="grimoire.game_session.id",
            ondelete="CASCADE",
        )
    )
    campaign_id: str = Field(
        sa_column=_uuid_column(
            nullable=False,
            fk="grimoire.campaign.id",
            ondelete="CASCADE",
        )
    )
    entries: list[dict] = Field(
        default_factory=list,
        sa_column=Column(_JSONB, nullable=False, server_default=text("'[]'")),
    )
    round: int = Field(
        default=1, sa_column=Column(Integer, nullable=False, server_default=text("1"))
    )
    active_index: int = Field(
        default=0, sa_column=Column(Integer, nullable=False, server_default=text("0"))
    )
    hidden_display: Literal["mask", "omit"] = Field(
        default="mask",
        sa_column=Column(String, nullable=False, server_default=text("'mask'")),
    )
    updated_at: datetime = Field(
        default_factory=lambda: datetime.now(timezone.utc),
        sa_column=Column(
            DateTime(timezone=True), nullable=False, server_default=func.now()
        ),
    )


# deleted_at is NULL until soft delete
class Note(SQLModel, table=True):
    __tablename__ = "note"
    __table_args__ = (
        CheckConstraint("kind IN ('character', 'party', 'dm')", name="note_kind_chk"),
        CheckConstraint(
            "COALESCE(jsonb_typeof(links) = 'object' AND "
            "jsonb_typeof(links->'entity_ids') = 'array' AND "
            "jsonb_typeof(links->'event_ids') = 'array', false)",
            name="note_links_chk",
        ).ddl_if(dialect="postgresql"),
        CheckConstraint(
            "COALESCE(json_type(links) = 'object' AND "
            "json_type(links, '$.entity_ids') = 'array' AND "
            "json_type(links, '$.event_ids') = 'array', false)",
            name="note_links_chk",
        ).ddl_if(dialect="sqlite"),
        Index(
            "note_campaign_live_idx",
            "campaign_id",
            "pinned",
            "updated_at",
            "id",
            postgresql_where=text("deleted_at IS NULL"),
            sqlite_where=text("deleted_at IS NULL"),
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    campaign_id: str = Field(
        sa_column=_uuid_column(
            nullable=False,
            fk="grimoire.campaign.id",
            ondelete="CASCADE",
        )
    )
    author_member_id: str | None = Field(
        default=None,
        sa_column=_uuid_column(
            fk="grimoire.campaign_member.id",
            ondelete="SET NULL",
        ),
    )
    player_character_id: str | None = Field(
        default=None,
        sa_column=_uuid_column(
            fk="grimoire.player_character.id",
            ondelete="SET NULL",
        ),
    )
    kind: Literal["character", "party", "dm"] = Field(
        sa_column=Column(String, nullable=False)
    )
    dm_readable: bool = Field(
        default=False,
        sa_column=Column(
            Boolean,
            nullable=False,
            server_default=text("false"),
        ),
    )
    title: str = Field(sa_column=Column(String, nullable=False))
    markdown: str = Field(
        default="",
        sa_column=Column(
            String,
            nullable=False,
            server_default=text("''"),
        ),
    )
    links: dict = Field(
        default_factory=lambda: {"entity_ids": [], "event_ids": []},
        sa_column=Column(_JSONB, nullable=False),
    )
    pinned: bool = Field(
        default=False,
        sa_column=Column(
            Boolean,
            nullable=False,
            server_default=text("false"),
        ),
    )
    created_in_session: str | None = Field(
        default=None,
        sa_column=_uuid_column(
            fk="grimoire.game_session.id",
            ondelete="SET NULL",
        ),
    )
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(
            DateTime(timezone=True), nullable=False, server_default=func.now()
        ),
    )
    updated_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(
            DateTime(timezone=True), nullable=False, server_default=func.now()
        ),
    )
    deleted_at: datetime | None = Field(
        default=None, sa_column=Column(DateTime(timezone=True))
    )


# retracted_at is NULL until retraction
class SessionEvent(SQLModel, table=True):
    """Audience-scoped log row, written only through session_events.append_event."""

    __tablename__ = "session_event"
    __table_args__ = (
        CheckConstraint(
            "kind IN ('narration', 'action', 'roll', 'reveal', 'handout', 'turn', 'system', 'utterance')",
            name="session_event_kind_chk",
        ),
        CheckConstraint(
            "audience IN ('table', 'dm', 'pcs')", name="session_event_audience_chk"
        ),
        CheckConstraint("seq > 0", name="session_event_seq_chk"),
        CheckConstraint(
            "CASE WHEN jsonb_typeof(audience_pc_ids) = 'array' THEN "
            "CASE WHEN audience = 'pcs' THEN jsonb_array_length(audience_pc_ids) > 0 "
            "ELSE jsonb_array_length(audience_pc_ids) = 0 END ELSE false END",
            name="session_event_audience_pc_ids_chk",
        ).ddl_if(dialect="postgresql"),
        CheckConstraint(
            "CASE WHEN json_type(audience_pc_ids) = 'array' THEN "
            "CASE WHEN audience = 'pcs' THEN json_array_length(audience_pc_ids) > 0 "
            "ELSE json_array_length(audience_pc_ids) = 0 END ELSE false END",
            name="session_event_audience_pc_ids_chk",
        ).ddl_if(dialect="sqlite"),
        UniqueConstraint("session_id", "seq", name="session_event_session_id_seq_key"),
        {"schema": "grimoire", "extend_existing": True},
    )

    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    campaign_id: str = Field(
        sa_column=_uuid_column(
            nullable=False, fk="grimoire.campaign.id", ondelete="CASCADE"
        )
    )
    session_id: str = Field(
        sa_column=_uuid_column(
            nullable=False, fk="grimoire.game_session.id", ondelete="CASCADE"
        )
    )
    seq: int = Field(sa_column=Column(BigInteger, nullable=False))
    kind: EventKind = Field(sa_column=Column(String, nullable=False))
    author_member_id: str | None = Field(
        default=None,
        sa_column=Column(
            AUTHOR_MEMBER_ID_TYPE,
            ForeignKey("grimoire.campaign_member.id", ondelete="SET NULL"),
            nullable=True,
        ),
    )
    audience: AudienceKind = Field(sa_column=Column(AUDIENCE_TYPE, nullable=False))
    audience_pc_ids: list[str] = Field(
        default_factory=list,
        sa_column=Column(
            AUDIENCE_PC_IDS_TYPE, nullable=False, server_default=text("'[]'")
        ),
    )
    body: dict = Field(
        default_factory=dict,
        sa_column=Column(_JSONB, nullable=False, server_default=text("'{}'")),
    )
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(
            DateTime(timezone=True),
            nullable=False,
            server_default=text("CURRENT_TIMESTAMP"),
        ),
    )
    retracted_at: datetime | None = Field(
        default=None, sa_column=Column(DateTime(timezone=True))
    )


class CharacterFact(SQLModel, table=True):
    """Viewer-owned campaign knowledge, never an atom in knowledge tables."""

    __tablename__ = "character_fact"
    __table_args__ = (
        CheckConstraint(
            "(viewer_key = 'party' AND player_character_id IS NULL) OR "
            "(player_character_id IS NOT NULL AND viewer_key = CAST(player_character_id AS TEXT))",
            name="character_fact_viewer_chk",
        ),
        CheckConstraint(
            "status IN ('active', 'disputed', 'retracted')",
            name="character_fact_status_chk",
        ),
        CheckConstraint(
            "cardinality(evidence_event_ids) > 0 AND array_position(evidence_event_ids, NULL) IS NULL",
            name="character_fact_evidence_chk",
        ).ddl_if(dialect="postgresql"),
        CheckConstraint(
            "json_type(evidence_event_ids) = 'array' AND json_array_length(evidence_event_ids) > 0 "
            "AND instr(evidence_event_ids, 'null') = 0",
            name="character_fact_evidence_chk",
        ).ddl_if(dialect="sqlite"),
        UniqueConstraint(
            "session_id",
            "viewer_key",
            "extraction_version",
            "statement",
            name="character_fact_replay_key",
        ),
        Index(
            "character_fact_viewer_status_idx", "campaign_id", "viewer_key", "status"
        ),
        Index(
            "character_fact_evidence_idx", "evidence_event_ids", postgresql_using="gin"
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    campaign_id: str = Field(
        sa_column=_uuid_column(
            nullable=False, fk="grimoire.campaign.id", ondelete="CASCADE"
        )
    )
    session_id: str = Field(
        sa_column=_uuid_column(
            nullable=False, fk="grimoire.game_session.id", ondelete="CASCADE"
        )
    )
    player_character_id: str | None = Field(
        default=None,
        sa_column=_uuid_column(fk="grimoire.player_character.id", ondelete="CASCADE"),
    )
    viewer_key: str = Field(sa_column=Column(String, nullable=False))
    statement: str = Field(sa_column=Column(String, nullable=False))
    entity_id: str | None = Field(
        default=None,
        sa_column=_uuid_column(fk="grimoire.entity.id", ondelete="SET NULL"),
    )
    evidence_event_ids: list[str] = Field(sa_column=Column(_UUID_ARRAY, nullable=False))
    extraction_version: str = Field(sa_column=Column(String, nullable=False))
    status: Literal["active", "disputed", "retracted"] = Field(
        default="active", sa_column=Column(String, nullable=False)
    )
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(
            DateTime(timezone=True), nullable=False, server_default=func.now()
        ),
    )


class KnowledgeGrant(SQLModel, table=True):
    __tablename__ = "knowledge_grant"
    __table_args__ = (
        CheckConstraint(
            "grant_scope IN ('full', 'partial', 'name_only')",
            name="knowledge_grant_grant_scope_chk",
        ),
        UniqueConstraint(
            "entity_id",
            "player_character_id",
            name="knowledge_grant_entity_id_player_character_id_key",
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    # Generated app-side (not relying on the migration's DEFAULT
    # gen_random_uuid(), which SQLite create_all fixtures cannot run) so the
    # id is populated the same way on both backends.
    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    campaign_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.campaign.id"),
    )
    entity_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.entity.id"),
    )
    player_character_id: str = Field(
        sa_column=_uuid_column(nullable=False, fk="grimoire.player_character.id"),
    )
    grant_scope: GrantScope = Field(sa_column=Column(String, nullable=False))
    revealed_details: dict | None = Field(default=None, sa_column=Column(_JSONB))
    granted_in_session: str | None = Field(default=None, sa_column=_uuid_column())
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True)),
    )


FeedbackStatus = Literal["new", "filed", "dismissed"]
FeedbackIssueState = Literal["open", "completed", "not_planned"]


class Feedback(SQLModel, table=True):
    """In-app feedback and its roadmap state. Mirrors
    chart/migrations/20261112120000_grimoire_feedback.sql and
    20261113090000_grimoire_feedback_roadmap.sql - keep in sync. The factory
    adds `tracker_issue_id` (projects/grimoire/data/resources/schema.sql).

    `author_email`, `page` and `campaign_id` leave only through the operator
    triage API. `text` reaches the roadmap only for `shared` rows and the
    author's own. Nothing from the row is sent to itsaplan.
    """

    __tablename__ = "feedback"
    __table_args__ = (
        Index("feedback_status_created_idx", "status", "created_at"),
        Index("feedback_author_created_idx", "author_email", "created_at"),
        CheckConstraint(
            "status IN ('new', 'filed', 'dismissed')", name="feedback_status_chk"
        ),
        CheckConstraint("length(text) BETWEEN 1 AND 2000", name="feedback_text_chk"),
        CheckConstraint("length(page) <= 200", name="feedback_page_chk"),
        CheckConstraint(
            "(status = 'filed') = (issue_number IS NOT NULL)",
            name="feedback_issue_chk",
        ),
        CheckConstraint(
            "(status = 'new') = (resolved_at IS NULL)", name="feedback_resolved_chk"
        ),
        CheckConstraint("length(title) BETWEEN 1 AND 120", name="feedback_title_chk"),
        CheckConstraint("length(reason) BETWEEN 1 AND 200", name="feedback_reason_chk"),
        CheckConstraint(
            "issue_state IN ('open', 'completed', 'not_planned')",
            name="feedback_issue_state_chk",
        ),
        {"schema": "grimoire", "extend_existing": True},
    )

    id: str | None = Field(
        default_factory=lambda: str(uuid.uuid4()),
        sa_column=_uuid_column(primary_key=True),
    )
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True), nullable=False),
    )
    author_email: str = Field(sa_column=Column(String, nullable=False))
    campaign_id: str | None = Field(
        default=None,
        sa_column=_uuid_column(fk="grimoire.campaign.id", ondelete="SET NULL"),
    )
    page: str = Field(sa_column=Column(String, nullable=False))
    text: str = Field(sa_column=Column(String, nullable=False))
    status: FeedbackStatus = Field(
        default="new", sa_column=Column(String, nullable=False)
    )
    # The issue's number: HOME-<n> when tracker_issue_id is set, otherwise a
    # hub-era GitHub issue in jomcgi-org/homelab.
    issue_number: int | None = Field(default=None, sa_column=Column(Integer))
    # The itsaplan issue's id, for reading its state (HOME-1859).
    tracker_issue_id: int | None = Field(default=None, sa_column=Column(BigInteger))
    resolved_at: datetime | None = Field(
        default=None, sa_column=Column(DateTime(timezone=True))
    )
    # False for rows sent before the roadmap existed: they were private notes.
    shared: bool = Field(
        default=False,
        sa_column=Column(Boolean, nullable=False, server_default=false()),
    )
    # The operator's issue title, shown on the roadmap in place of `text`.
    title: str | None = Field(default=None, sa_column=Column(String))
    # Why the operator dismissed it, shown on the roadmap.
    reason: str | None = Field(default=None, sa_column=Column(String))
    # The issue's state as last read; the tracker is the source of truth.
    issue_state: FeedbackIssueState | None = Field(
        default=None, sa_column=Column(String)
    )
    issue_checked_at: datetime | None = Field(
        default=None, sa_column=Column(DateTime(timezone=True))
    )


class FeedbackVote(SQLModel, table=True):
    """One "me too" per voter and feedback row. Mirrors
    chart/migrations/20261113090000_grimoire_feedback_roadmap.sql - keep in sync.
    """

    __tablename__ = "feedback_vote"
    __table_args__ = ({"schema": "grimoire", "extend_existing": True},)

    feedback_id: str = Field(
        sa_column=_uuid_column(
            primary_key=True,
            nullable=False,
            fk="grimoire.feedback.id",
            ondelete="CASCADE",
        )
    )
    voter_email: str = Field(sa_column=Column(String, primary_key=True, nullable=False))
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(DateTime(timezone=True), nullable=False),
    )


class FactExtractionJob(SQLModel, table=True):
    """One queued fact extraction for one viewer of one ended session.

    The Grimoire-owned replacement for the hub's shared routine-jobs table.
    A row holds identities only, never campaign text. No hub migration made
    this table: ``grimoire-create-fact-queue`` creates it from this model.
    """

    __tablename__ = "fact_extraction_job"
    __table_args__ = (
        CheckConstraint(
            "status IN ('queued', 'done', 'failed')",
            name="fact_extraction_job_status_chk",
        ),
        Index("fact_extraction_job_status_idx", "status", "created_at"),
        {"schema": "grimoire", "extend_existing": True},
    )

    name: str = Field(sa_column=Column(String, primary_key=True))
    campaign_id: str = Field(
        sa_column=_uuid_column(
            nullable=False, fk="grimoire.campaign.id", ondelete="CASCADE"
        )
    )
    session_id: str = Field(
        sa_column=_uuid_column(
            nullable=False, fk="grimoire.game_session.id", ondelete="CASCADE"
        )
    )
    viewer_key: str = Field(sa_column=Column(String, nullable=False))
    status: Literal["queued", "done", "failed"] = Field(
        default="queued",
        sa_column=Column(String, nullable=False, server_default=text("'queued'")),
    )
    attempts: int = Field(
        default=0, sa_column=Column(Integer, nullable=False, server_default=text("0"))
    )
    claimed_by: str | None = Field(default=None, sa_column=Column(String))
    claimed_at: datetime | None = Field(
        default=None, sa_column=Column(DateTime(timezone=True))
    )
    finished_at: datetime | None = Field(
        default=None, sa_column=Column(DateTime(timezone=True))
    )
    summary: str | None = Field(default=None, sa_column=Column(String))
    created_at: datetime = Field(
        default_factory=lambda: datetime.now(UTC),
        sa_column=Column(
            DateTime(timezone=True), nullable=False, server_default=func.now()
        ),
    )


# Entity types with no row here (faction, deity, item) are spine-only per
# ADR 011: extraction can emit them but no typed detail table exists yet.
ENTITY_DETAIL_MODELS: dict[str, type[SQLModel]] = {
    "creature": EntityCreature,
    "spell": EntitySpell,
    "location": EntityLocation,
    "npc": EntityNpc,
}
