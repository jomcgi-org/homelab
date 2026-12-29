"""Grimoire campaign CRUD + grant-filtered entity read HTTP API (private tier).

Covers campaigns, player characters, knowledge grants (the DM's visibility
overlay), game sessions, and the grant-filtered entity/relationship read
paths. Vector search lives in a later module (search.py).

CRUD handlers return a Pydantic response model, never a SQLModel table
object (ADR 010: keep the DB row shape off the wire). The entity read paths
are the exception: their projected shape is scope-dependent (full spine,
partial identity + revealed_details, or a DM view with grant annotations),
so they return plain dicts, matching the heterogeneous-payload pattern
already used elsewhere (e.g. knowledge/router.py's `-> dict` handlers).
"""

from __future__ import annotations

import base64
import binascii
import json
import logging
import os
from collections.abc import Collection
from datetime import datetime, timedelta, timezone
from typing import Annotated, Any, Literal
from uuid import UUID

from auth.api import Authority, Principal, PrincipalKind, get_principal
from grimoire.db import get_session
from fastapi import (
    APIRouter,
    Depends,
    File,
    Header,
    HTTPException,
    Query,
    Response,
    UploadFile,
)
from fastapi.encoders import jsonable_encoder
from fastapi.responses import StreamingResponse
from grimoire.embedding import get_embedding_client
from pydantic import (
    AwareDatetime,
    BaseModel,
    ConfigDict,
    Field,
    StrictBool,
    StringConstraints,
    ValidationError,
    field_validator,
    model_validator,
)
from grimoire.embedding import EmbeddingClient
from sqlalchemy import func
from sqlalchemy.exc import IntegrityError
from sqlmodel import Session, or_, select

from grimoire import aliases, images, library, public
from grimoire.access import (
    can_create_game,
    get_authenticated_email,
    get_authenticated_identity,
    get_game_creator_email,
    is_operator,
)
from grimoire.accounts import find_registered_user
from grimoire.audience import (
    Audience,
    AudienceKind,
    audience_predicate,
    inventory_predicate,
    note_predicate,
)
from grimoire.character_facts import project_fact
from grimoire.dice import DiceFormulaError, DiceRng, get_dice_rng, roll
from grimoire.handouts import (
    MAX_UPLOAD_BYTES,
    handout_bucket,
    handout_entity_ids,
    image_chunk,
    new_upload_key,
    project_handout_body,
    sniff_image,
    valid_upload_key,
    validate_handout_body,
)
from grimoire import initiative as initiative_logic
from grimoire.invitation_provider import enrollment_enabled
from grimoire.join_links import router as join_links_router
from grimoire.journal import Journal, journal, narration_entity_ids, visible_rows
from grimoire.models import (
    ENTITY_DETAIL_MODELS,
    Adventure,
    AppUser,
    Campaign,
    CampaignInvitation,
    CampaignJoinLink,
    CampaignMember,
    CampaignVoice,
    CharacterFact,
    CharacterSheetStatus,
    CharacterSheetVersion,
    Entity,
    EntityType,
    EventKind,
    GameSession,
    GrantScope,
    InventoryChange,
    InventoryItem,
    KnowledgeChunk,
    KnowledgeGrant,
    MemberRole,
    Note,
    PlayerCharacter,
    SessionEvent,
    SessionInitiative,
    SessionStatus,
    TranscriptConsent,
    TranscriptState,
)
from grimoire.play_embeddings import (
    event_note_markdown as _event_note_markdown,
)
from grimoire.play_embeddings import (
    sync_events_embeddings,
    sync_fact_embeddings,
    sync_note_embeddings,
)
from grimoire.reveals import reveal_items
from grimoire.search import search_knowledge
from grimoire.session_events import (
    EventRequestConflictError,
    InvalidEventAudienceError,
    SessionEndedError,
    append_event,
    require_transcript_enabled,
)
from grimoire.sheets import (
    CharacterSheetV1,
    SheetValidationError,
    derive_sheet,
    sheet_options,
)
from grimoire.visibility import (
    Viewer,
    entity_belongs_to_campaign,
    project_entity,
    visible_entities_query,
)
from grimoire.voices import (
    DmVoiceView,
    VoiceRequest,
    VoiceView,
    delete_voice,
    dm_voice_views,
    speaker_ref,
    upsert_voice,
    validate_speaker_key,
    voice_view,
)

logger = logging.getLogger("monolith.grimoire.router")

router = APIRouter(prefix="/api/grimoire", tags=["grimoire"])


# --- Alias review ------------------------------------------------------


class AliasApprovalRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    survivor_entity_id: str
    expected_state_hash: str = Field(pattern=r"^[0-9a-f]{64}$")


class AliasDecisionRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    expected_state_hash: str = Field(pattern=r"^[0-9a-f]{64}$")


def _alias_operator(principal: Principal = Depends(get_principal)) -> Principal:
    if (
        principal.authority is not Authority.STANDING
        or principal.kind is not PrincipalKind.HUMAN
        or not is_operator(principal)
    ):
        raise HTTPException(status_code=403, detail="operator access required")
    return principal


def _alias_http_error(exc: aliases.AliasError) -> HTTPException:
    status_code = 404 if isinstance(exc, aliases.AliasNotFound) else 409
    return HTTPException(status_code=status_code, detail=str(exc))


@router.post("/alias-candidates/scan")
def scan_alias_candidates(
    session: Session = Depends(get_session),
    _principal: Principal = Depends(_alias_operator),
) -> dict[str, Any]:
    """Refresh and publish the conservative candidate report for human review."""
    return aliases.generate_candidates(session)


@router.get("/alias-candidates")
def get_alias_candidates(
    status: Literal["pending", "approved", "rejected", "stale", "merged"] | None = None,
    session: Session = Depends(get_session),
    _principal: Principal = Depends(_alias_operator),
) -> list[dict[str, Any]]:
    """List durable candidates with bounded co-mention snippets and approvals."""
    return aliases.list_candidates(session, status=status)


@router.post("/alias-candidates/{candidate_id}/approve")
def approve_alias_candidate(
    candidate_id: str,
    body: AliasApprovalRequest,
    session: Session = Depends(get_session),
    principal: Principal = Depends(_alias_operator),
) -> dict[str, Any]:
    """Record explicit reviewer approval for the exact current candidate state."""
    try:
        return aliases.approve_candidate(
            session,
            candidate_id,
            reviewer=principal.subject,
            survivor_id=body.survivor_entity_id,
            expected_state_hash=body.expected_state_hash,
        )
    except aliases.AliasError as exc:
        raise _alias_http_error(exc) from exc


@router.post("/alias-candidates/{candidate_id}/reject")
def reject_alias_candidate(
    candidate_id: str,
    body: AliasDecisionRequest,
    session: Session = Depends(get_session),
    principal: Principal = Depends(_alias_operator),
) -> dict[str, Any]:
    """Persist a human rejection for the exact reviewed candidate state."""
    try:
        return aliases.reject_candidate(
            session,
            candidate_id,
            reviewer=principal.subject,
            expected_state_hash=body.expected_state_hash,
        )
    except aliases.AliasError as exc:
        raise _alias_http_error(exc) from exc


@router.post("/alias-candidates/{candidate_id}/reopen")
def reopen_alias_candidate(
    candidate_id: str,
    body: AliasDecisionRequest,
    session: Session = Depends(get_session),
    principal: Principal = Depends(_alias_operator),
) -> dict[str, Any]:
    """Deliberately return a rejected or stale candidate to pending review."""
    try:
        return aliases.reopen_candidate(
            session,
            candidate_id,
            reviewer=principal.subject,
            expected_state_hash=body.expected_state_hash,
        )
    except aliases.AliasError as exc:
        raise _alias_http_error(exc) from exc


@router.post("/alias-candidates/{candidate_id}/execute")
async def execute_alias_candidate(
    candidate_id: str,
    session: Session = Depends(get_session),
    embed_client: EmbeddingClient = Depends(get_embedding_client),
    _principal: Principal = Depends(_alias_operator),
) -> dict[str, Any]:
    """Transactionally execute one still-current, explicitly approved pair."""
    try:
        return await aliases.execute_approved_candidate(
            session, candidate_id, embed_client
        )
    except aliases.AliasError as exc:
        raise _alias_http_error(exc) from exc


# --- Campaigns --------------------------------------------------------


class CampaignCreateRequest(BaseModel):
    model_config = ConfigDict(extra="forbid", str_strip_whitespace=True)

    name: str = Field(min_length=1, max_length=120)
    dm_name: str | None = Field(default=None, max_length=120)
    # A book adventure to start from (HOME-1861). Only the DM sees it.
    adventure_id: str | None = Field(default=None, max_length=64)


class CampaignView(BaseModel):
    id: str
    name: str
    dm_name: str | None
    created_at: datetime
    notes_dm_readable_default: bool = False


def _require_pg_uuid(session: Session, value: str, detail: str) -> None:
    """Reject non-UUID identifiers before PostgreSQL raises 22P02 DataError."""
    if session.get_bind().dialect.name != "postgresql":
        return
    try:
        UUID(value)
    except ValueError as exc:
        raise HTTPException(status_code=404, detail=detail) from exc


def _get_campaign_or_404(session: Session, campaign_id: str) -> Campaign:
    _require_pg_uuid(session, campaign_id, "campaign not found")
    campaign = session.get(Campaign, campaign_id)
    if campaign is None:
        raise HTTPException(status_code=404, detail="campaign not found")
    return campaign


def _get_member_or_404(
    session: Session, campaign_id: str, email: str
) -> CampaignMember:
    """Read current membership without revealing whether the campaign exists."""
    _require_pg_uuid(session, campaign_id, "campaign not found")
    member = session.exec(
        select(CampaignMember)
        .join(AppUser, AppUser.id == CampaignMember.app_user_id)
        .where(
            CampaignMember.campaign_id == campaign_id,
            AppUser.id == session.info["grimoire_user_id"]
            if "grimoire_user_id" in session.info
            else AppUser.email == email,
        )
    ).first()
    if member is None:
        raise HTTPException(status_code=404, detail="campaign not found")
    return member


def _require_dm(session: Session, campaign_id: str, email: str) -> CampaignMember:
    member = _get_member_or_404(session, campaign_id, email)
    if member.role != "dm":
        raise HTTPException(status_code=403, detail="campaign DM role required")
    return member


def _require_owner(session: Session, campaign_id: str, email: str) -> AppUser:
    _get_member_or_404(session, campaign_id, email)
    campaign = _get_campaign_or_404(session, campaign_id)
    user = _request_user(session, email)
    if user is None or campaign.owner_app_user_id != user.id:
        raise HTTPException(403, detail="campaign owner required")
    return user


def _viewer_for_member(
    session: Session, campaign_id: str, member: CampaignMember
) -> Viewer:
    if member.role == "dm":
        return "dm"
    if member.player_character_id is None:
        return None
    _get_character_in_campaign_or_404(session, campaign_id, member.player_character_id)
    return member.player_character_id


def _request_user(session: Session, email: str) -> AppUser | None:
    user_id = session.info.get("grimoire_user_id")
    if user_id is not None:
        return session.get(AppUser, user_id)
    # Compatibility for the existing dependency seam and legacy operator jobs.
    return session.exec(select(AppUser).where(AppUser.email == email)).first()


def _get_or_create_user(session: Session, email: str) -> AppUser:
    user = session.exec(select(AppUser).where(AppUser.email == email)).first()
    if user is None:
        user = AppUser(email=email)
        session.add(user)
        session.flush()
    return user


@router.post("/campaigns", response_model=CampaignView)
def create_campaign(
    body: CampaignCreateRequest,
    email: str = Depends(get_game_creator_email),
    session: Session = Depends(get_session),
) -> Campaign:
    adventure_id = (
        _adventure_or_404(session, body.adventure_id).id
        if body.adventure_id is not None
        else None
    )
    user = _request_user(session, email) or _get_or_create_user(session, email)
    campaign = Campaign(
        name=body.name,
        dm_name=body.dm_name,
        owner_app_user_id=user.id,
        adventure_id=adventure_id,
    )
    session.add(campaign)
    session.flush()
    session.add(
        CampaignMember(
            campaign_id=campaign.id,
            app_user_id=user.id,
            role="dm",
        )
    )
    session.commit()
    session.refresh(campaign)
    return campaign


@router.get("/campaigns", response_model=list[CampaignView])
def list_campaigns(
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> list[Campaign]:
    return session.exec(
        select(Campaign)
        .join(CampaignMember, CampaignMember.campaign_id == Campaign.id)
        .join(AppUser, AppUser.id == CampaignMember.app_user_id)
        .where(
            AppUser.id == session.info["grimoire_user_id"]
            if "grimoire_user_id" in session.info
            else AppUser.email == email
        )
        .order_by(Campaign.created_at)
    ).all()


@router.get("/campaigns/{campaign_id}", response_model=CampaignView)
def get_campaign(
    campaign_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> Campaign:
    _get_member_or_404(session, campaign_id, email)
    return _get_campaign_or_404(session, campaign_id)


# --- Campaign from a book adventure (HOME-1861) -----------------------------


def _adventure_or_404(session: Session, adventure_id: str) -> Adventure:
    _validate_reveal_id(adventure_id, "adventure not found")
    adventure = session.get(Adventure, adventure_id.casefold())
    if adventure is None:
        raise HTTPException(status_code=404, detail="adventure not found")
    return adventure


class CampaignAdventureRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    adventure_id: str | None = Field(max_length=64)


class PrepGrant(BaseModel):
    id: str
    player_character_id: str
    grant_scope: GrantScope


class PrepEntity(BaseModel):
    id: str
    name: str
    entity_type: str
    category: str | None = None
    grants: list[PrepGrant]


class PrepAdventure(BaseModel):
    id: str
    book_id: str
    book_display_name: str | None = None
    name: str
    summary: str | None = None
    level_range: str | None = None


class CampaignAdventureView(BaseModel):
    """The DM's prep view: the adventure and who knows each of its entities."""

    adventure: PrepAdventure | None
    entities: list[PrepEntity]


def _adventure_prep(session: Session, campaign: Campaign) -> CampaignAdventureView:
    if campaign.adventure_id is None:
        return CampaignAdventureView(adventure=None, entities=[])
    roster = public.adventure_entities_public(session, campaign.adventure_id)
    if roster is None:
        return CampaignAdventureView(adventure=None, entities=[])
    ids = [entity["id"] for entity in roster["entities"]]
    grants: dict[str, list[PrepGrant]] = {}
    if ids:
        for grant in session.exec(
            select(KnowledgeGrant)
            .where(
                KnowledgeGrant.campaign_id == campaign.id,
                KnowledgeGrant.entity_id.in_(ids),
            )
            .order_by(KnowledgeGrant.created_at)
        ).all():
            grants.setdefault(grant.entity_id, []).append(
                PrepGrant(
                    id=grant.id,
                    player_character_id=grant.player_character_id,
                    grant_scope=grant.grant_scope,
                )
            )
    return CampaignAdventureView(
        adventure=PrepAdventure(**roster),
        entities=[
            PrepEntity(**entity, grants=grants.get(entity["id"], []))
            for entity in roster["entities"]
        ],
    )


@router.get("/campaigns/{campaign_id}/adventure", response_model=CampaignAdventureView)
def get_campaign_adventure(
    campaign_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> CampaignAdventureView:
    """The DM's prep view of the campaign's book adventure."""
    _require_dm(session, campaign_id, email)
    return _adventure_prep(session, _get_campaign_or_404(session, campaign_id))


@router.put("/campaigns/{campaign_id}/adventure", response_model=CampaignAdventureView)
def set_campaign_adventure(
    campaign_id: str,
    body: CampaignAdventureRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> CampaignAdventureView:
    """Link the campaign to a book adventure, or unlink it with null.

    Grants already made stay: unlinking hides no knowledge from a player.
    """
    _require_dm(session, campaign_id, email)
    campaign = _get_campaign_or_404(session, campaign_id)
    campaign.adventure_id = (
        _adventure_or_404(session, body.adventure_id).id
        if body.adventure_id is not None
        else None
    )
    session.add(campaign)
    session.commit()
    session.refresh(campaign)
    return _adventure_prep(session, campaign)


@router.get(
    "/campaigns/{campaign_id}/voices",
    response_model=list[DmVoiceView] | list[VoiceView],
)
def list_campaign_voices(
    campaign_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> list[DmVoiceView] | list[VoiceView]:
    member = _get_member_or_404(session, campaign_id, email)
    rows = session.exec(
        select(CampaignVoice)
        .where(CampaignVoice.campaign_id == campaign_id)
        .order_by(CampaignVoice.speaker_key)
    ).all()
    if member.role == "dm":
        return dm_voice_views(session, campaign_id, rows)
    return [voice_view(row, dm=False) for row in rows]


@router.put("/campaigns/{campaign_id}/voices/{speaker_key}", response_model=VoiceView)
def put_campaign_voice(
    campaign_id: str,
    speaker_key: str,
    body: VoiceRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> VoiceView:
    _require_dm(session, campaign_id, email)
    return voice_view(upsert_voice(session, campaign_id, speaker_key, body), dm=True)


@router.delete("/campaigns/{campaign_id}/voices/{speaker_key}", status_code=204)
def delete_campaign_voice(
    campaign_id: str,
    speaker_key: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> None:
    _require_dm(session, campaign_id, email)
    delete_voice(session, campaign_id, speaker_key)


# --- Player and party notes --------------------------------------------


class NoteLinks(BaseModel):
    model_config = ConfigDict(extra="forbid")
    entity_ids: list[str] = Field(default_factory=list)
    event_ids: list[str] = Field(default_factory=list)

    @field_validator("entity_ids", "event_ids")
    @classmethod
    def bounded_unique(cls, values):
        # Retain persisted spelling for SQLite fixtures; PostgreSQL UUIDs
        # canonicalize on storage. Deduplicate UUID identity, including case.
        unique = {}
        for value in values:
            unique.setdefault(str(UUID(value)), value)
        values = list(unique.values())
        if len(values) > 50:
            raise ValueError("At most 50 links of each kind")
        return values

    def stored(self) -> dict:
        return {
            "entity_ids": [str(v) for v in self.entity_ids],
            "event_ids": [str(v) for v in self.event_ids],
        }


class NoteCreateRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")
    kind: Literal["character", "party", "dm"]
    title: str = Field(default="", max_length=200)
    markdown: str = Field(default="", max_length=20000)
    dm_readable: bool | None = None
    links: NoteLinks = Field(default_factory=NoteLinks)
    pinned: bool = False
    created_in_session: str | None = None
    from_event_id: UUID | None = None

    @model_validator(mode="after")
    def title_or_event(self):
        if not self.title and self.from_event_id is None:
            raise ValueError("Choose a note title")
        return self

    @field_validator("created_in_session")
    @classmethod
    def session_uuid(cls, value):
        if value is not None:
            UUID(value)
        return value

    @field_validator("dm_readable")
    @classmethod
    def readable_not_null(cls, value):
        if value is None:
            raise ValueError("dm_readable must be a boolean")
        return value


class NotePatchRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")
    title: str | None = Field(default=None, min_length=1, max_length=200)
    markdown: str | None = Field(default=None, max_length=20000)
    pinned: bool | None = None
    dm_readable: bool | None = None
    links: NoteLinks | None = None

    @field_validator("title", "markdown", "pinned", "dm_readable", "links")
    @classmethod
    def fields_not_null(cls, value):
        if value is None:
            raise ValueError("Note fields cannot be null")
        return value


def _note_entities(
    session: Session, campaign_id: str, viewer: Viewer, ids: list
) -> list[dict]:
    if not ids or viewer is None:
        return []
    entities = {}
    for entity, grant in session.exec(
        visible_entities_query(campaign_id, viewer).where(Entity.id.in_(ids))
    ).all():
        # Unknown grants fail closed. Chips are relationship-context identity,
        # so name-only recognition is permitted without any typed details.
        if grant is not None and grant.grant_scope not in (
            "full",
            "partial",
            "name_only",
        ):
            continue
        if not entity_belongs_to_campaign(session, campaign_id, entity):
            continue
        projected = project_entity(entity, None, grant, viewer, context="relationship")
        if projected is not None:
            entities[str(UUID(entity.id))] = {
                "id": entity.id,
                "name": projected["name"],
                "type": projected["entity_type"],
            }
    return [
        entities[str(UUID(entity_id))]
        for entity_id in ids
        if str(UUID(entity_id)) in entities
    ]


def _validate_note_links(
    session: Session, campaign_id: str, viewer: Viewer, links: NoteLinks
):
    ids = [str(value) for value in links.entity_ids]
    visible = _note_entities(session, campaign_id, viewer, ids)
    if len(visible) != len(ids):
        raise HTTPException(404, detail="entity not found")


def _note_view(
    session: Session, row: Note, viewer: Viewer, member: CampaignMember
) -> dict:
    mine = row.author_member_id is not None and row.author_member_id == member.id

    # Normalize SQLite's naive TIMESTAMPTZ mirror to the PostgreSQL wire shape.
    def iso(value):
        return (
            value.replace(tzinfo=timezone.utc) if value.tzinfo is None else value
        ).isoformat()

    result = {
        "id": row.id,
        "title": row.title,
        "markdown": row.markdown,
        "kind": row.kind,
        "pinned": row.pinned,
        "created_in_session": row.created_in_session,
        "created_at": iso(row.created_at),
        "updated_at": iso(row.updated_at),
        "is_mine": mine,
        "can_edit": mine or (row.kind in ("party", "dm") and member.role == "dm"),
        "links": {
            "entities": _note_entities(
                session, row.campaign_id, viewer, row.links["entity_ids"]
            ),
            # Opaque provenance only. Do not read a feed event from these ids.
            "event_ids": row.links["event_ids"],
        },
    }
    if mine:
        result["dm_readable"] = row.dm_readable
    if mine or viewer == "dm":
        result["author_member_id"] = row.author_member_id
        result["player_character_id"] = row.player_character_id
    return result


def _get_note_or_404(
    session: Session,
    campaign_id: str,
    note_id: str,
    viewer: Viewer,
    member: CampaignMember,
    *,
    lock=False,
) -> Note:
    _require_pg_uuid(session, note_id, "note not found")
    query = select(Note).where(
        Note.campaign_id == campaign_id,
        Note.id == note_id,
        note_predicate(Note, viewer, member),
    )
    if lock:
        query = query.with_for_update().execution_options(populate_existing=True)
    row = session.exec(query).one_or_none()
    if row is None:
        raise HTTPException(404, detail="note not found")
    return row


def _require_note_editor(row: Note, member: CampaignMember):
    if row.author_member_id == member.id or (
        row.kind in ("party", "dm") and member.role == "dm"
    ):
        return
    raise HTTPException(403, detail="note edit not permitted")


@router.get("/campaigns/{campaign_id}/notes")
def list_notes(
    campaign_id: str,
    kind: Literal["character", "party", "dm"] | None = None,
    q: str = Query(default="", max_length=20000),
    limit: int = Query(default=100, ge=1, le=500),
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> list[dict]:
    member = _get_member_or_404(session, campaign_id, email)
    viewer = _viewer_for_member(session, campaign_id, member)
    query = select(Note).where(
        Note.campaign_id == campaign_id, note_predicate(Note, viewer, member)
    )
    if kind is not None:
        query = query.where(Note.kind == kind)
    if q:
        pattern = (
            "%" + q.replace("\\", "\\\\").replace("%", "\\%").replace("_", "\\_") + "%"
        )
        query = query.where(
            or_(
                func.lower(Note.title).like(func.lower(pattern), escape="\\"),
                func.lower(Note.markdown).like(func.lower(pattern), escape="\\"),
            )
        )
    rows = session.exec(
        query.order_by(Note.pinned.desc(), Note.updated_at.desc(), Note.id).limit(limit)
    ).all()
    return [_note_view(session, row, viewer, member) for row in rows]


@router.post("/campaigns/{campaign_id}/notes")
def create_note(
    campaign_id: str,
    body: NoteCreateRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict:
    member = _get_member_or_404(session, campaign_id, email)
    viewer = _viewer_for_member(session, campaign_id, member)
    if (
        viewer is None
        or (viewer == "dm" and body.kind not in ("party", "dm"))
        or (viewer != "dm" and body.kind == "dm")
    ):
        raise HTTPException(403, detail="note creation not permitted")
    campaign = _get_campaign_or_404(session, campaign_id)
    if body.from_event_id is not None:
        event = session.exec(
            select(SessionEvent).where(
                SessionEvent.id == str(body.from_event_id),
                SessionEvent.campaign_id == campaign_id,
                audience_predicate(SessionEvent, viewer, member),
            )
        ).first()
        if event is None or event.retracted_at is not None:
            raise HTTPException(404, detail="event not found")
        visible = _visible_handout_entities(session, campaign_id, viewer, [event])
        projection = _event_view(event, member, visible).body
        if not projection or projection.get("retracted"):
            raise HTTPException(404, detail="event not found")
        body.markdown = _event_note_markdown(projection, event.kind)
        if event.kind == "handout":
            # Link the entity only when this viewer can already see it: a pin
            # never fails or leaks because of the handout's entity reference.
            linked = [visible[c] for c in handout_entity_ids([event]) if c in visible]
            title = projection.get("title")
            body.title = (title if isinstance(title, str) else "") or "Handout"
            body.links = NoteLinks(entity_ids=linked, event_ids=[event.id])
        else:
            items = reveal_items(projection)
            body.title = (
                projection.get("name")
                or ", ".join(item["name"] for item in items)
                or body.title
                or "Session note"
            )
            body.links = NoteLinks(
                entity_ids=[item["entity_id"] for item in items],
                event_ids=[event.id],
            )
        body.created_in_session = event.session_id
        body.pinned = True
    if body.created_in_session is not None:
        if (
            session.exec(
                select(GameSession.id).where(
                    GameSession.id == str(body.created_in_session),
                    GameSession.campaign_id == campaign_id,
                )
            ).first()
            is None
        ):
            raise HTTPException(404, detail="session not found")
    _validate_note_links(session, campaign_id, viewer, body.links)
    now = datetime.now(timezone.utc)
    row = Note(
        campaign_id=campaign_id,
        author_member_id=member.id,
        player_character_id=member.player_character_id,
        kind=body.kind,
        title=body.title,
        markdown=body.markdown,
        pinned=body.pinned,
        dm_readable=campaign.notes_dm_readable_default
        if body.dm_readable is None
        else body.dm_readable,
        links=body.links.stored(),
        created_in_session=str(body.created_in_session)
        if body.created_in_session
        else None,
        created_at=now,
        updated_at=now,
    )
    session.add(row)
    session.commit()
    session.refresh(row)
    return _note_view(session, row, viewer, member)


@router.get("/campaigns/{campaign_id}/notes/{note_id}")
def get_note(
    campaign_id: str,
    note_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict:
    member = _get_member_or_404(session, campaign_id, email)
    viewer = _viewer_for_member(session, campaign_id, member)
    row = _get_note_or_404(session, campaign_id, note_id, viewer, member)
    return _note_view(session, row, viewer, member)


@router.patch("/campaigns/{campaign_id}/notes/{note_id}")
def patch_note(
    campaign_id: str,
    note_id: str,
    body: NotePatchRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict:
    member = _get_member_or_404(session, campaign_id, email)
    viewer = _viewer_for_member(session, campaign_id, member)
    row = _get_note_or_404(session, campaign_id, note_id, viewer, member, lock=True)
    _require_note_editor(row, member)
    changes = body.model_dump(exclude_unset=True, exclude={"links"})
    if "dm_readable" in changes and (
        row.kind != "character" or row.author_member_id != member.id
    ):
        raise HTTPException(403, detail="note sharing change not permitted")
    if body.links is not None:
        _validate_note_links(session, campaign_id, viewer, body.links)
        row.links = body.links.stored()
    for field, value in changes.items():
        setattr(row, field, value)
    row.updated_at = datetime.now(timezone.utc)
    sync_note_embeddings(session, row)
    session.commit()
    session.refresh(row)
    return _note_view(session, row, viewer, member)


@router.delete("/campaigns/{campaign_id}/notes/{note_id}", status_code=204)
def delete_note(
    campaign_id: str,
    note_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
):
    member = _get_member_or_404(session, campaign_id, email)
    viewer = _viewer_for_member(session, campaign_id, member)
    row = _get_note_or_404(session, campaign_id, note_id, viewer, member, lock=True)
    _require_note_editor(row, member)
    row.deleted_at = row.updated_at = datetime.now(timezone.utc)
    sync_note_embeddings(session, row)
    session.commit()


# --- Inventory --------------------------------------------------------


class InventoryCreateRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")
    owner: str
    name: str = Field(min_length=1, max_length=200)
    quantity: int = Field(default=1, ge=1, le=1000000)
    notes: str = Field(default="", max_length=20000)
    entity_id: str | None = None
    hidden_from_party: bool = False
    reason: str = Field(default="", max_length=500)
    source_event_id: str | None = None

    @field_validator("entity_id", "source_event_id")
    @classmethod
    def link_uuid(cls, value):
        if value is not None:
            UUID(value)
        return value


class InventoryPatchRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")
    name: str | None = Field(default=None, min_length=1, max_length=200)
    notes: str | None = Field(default=None, max_length=20000)
    entity_id: str | None = None
    hidden_from_party: bool | None = None
    quantity: int | None = Field(default=None, ge=0, le=1000000)
    reason: str = Field(default="", max_length=500)

    @field_validator("name", "notes", "entity_id", "hidden_from_party", "quantity")
    @classmethod
    def fields_not_null(cls, value):
        if value is None:
            raise ValueError("Inventory fields cannot be null")
        return value

    @field_validator("entity_id")
    @classmethod
    def entity_uuid(cls, value):
        UUID(value)
        return value


class InventoryMoveRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")
    owner: str
    quantity: int | None = Field(default=None, ge=1, le=1000000)
    reason: str = Field(default="", max_length=500)
    # The item's ``updated_at`` on the caller's screen. A repeated split would
    # move the quantity twice.
    expected_updated_at: AwareDatetime | None = None

    @field_validator("quantity")
    @classmethod
    def quantity_not_null(cls, value):
        if value is None:
            raise ValueError("Move quantity cannot be null")
        return value


def _inventory_iso(value):
    return (
        (value.replace(tzinfo=timezone.utc) if value.tzinfo is None else value)
        .astimezone(timezone.utc)
        .isoformat()
    )


def _inventory_owner(row):
    return "party" if row.owner_kind == "party" else row.player_character_id


def _inventory_destination(session, campaign_id, owner):
    if owner == "party":
        return "party", None
    try:
        UUID(owner)
    except ValueError as exc:
        raise HTTPException(
            404, detail="player character not found in this campaign"
        ) from exc
    pc = _get_character_in_campaign_or_404(session, campaign_id, owner)
    return "character", pc.id


def _inventory_view(session, row, viewer):
    entities = _note_entities(
        session, row.campaign_id, viewer, [row.entity_id] if row.entity_id else []
    )
    return {
        "id": row.id,
        "owner": _inventory_owner(row),
        "is_mine": viewer not in (None, "dm") and row.player_character_id == viewer,
        "name": row.name,
        "quantity": row.quantity,
        "notes": row.notes,
        "hidden_from_party": row.hidden_from_party,
        "entity": entities[0] if entities else None,
        "created_at": _inventory_iso(row.created_at),
        "updated_at": _inventory_iso(row.updated_at),
    }


def _get_inventory_or_404(session, campaign_id, item_id, viewer, *, lock=False):
    _require_pg_uuid(session, item_id, "item not found")
    query = select(InventoryItem).where(
        InventoryItem.campaign_id == campaign_id,
        InventoryItem.id == item_id,
        inventory_predicate(InventoryItem, viewer),
    )
    if lock:
        query = query.with_for_update().execution_options(populate_existing=True)
    row = session.exec(query).one_or_none()
    if row is None:
        raise HTTPException(404, detail="item not found")
    return row


def _inventory_change(row, member, action, delta, reason, changes):
    return InventoryChange(
        campaign_id=row.campaign_id,
        item_id=row.id,
        who_member_id=member.id,
        action=action,
        delta=delta,
        quantity_after=row.quantity,
        reason=reason,
        changes=changes,
    )


def _record_inventory(session, row, member, changes):
    """Flush the event before inserting audit rows, never update an audit row."""
    current = _current_reveal_session(session, row.campaign_id)
    event = None
    if current is not None:
        if not row.hidden_from_party:
            owner = (
                "the party pool"
                if row.owner_kind == "party"
                else "a character's inventory"
            )
            try:
                event = append_event(
                    session,
                    game_session=current,
                    kind="system",
                    audience=Audience("table", frozenset(), author_member_id=member.id),
                    author_member_id=member.id,
                    body={
                        "text": f"Inventory changed in {owner}.",
                        "inventory_change_ids": [change.id for change in changes],
                        "action": changes[0].action,
                    },
                )
            except SessionEndedError as exc:
                session.rollback()
                raise HTTPException(409, detail=str(exc)) from exc
            except Exception:
                session.rollback()
                raise
        for change in changes:
            change.session_id = current.id
            change.event_id = event.id if event else None
    session.add_all(changes)
    session.commit()


def _inventory_change_view(session, row, viewer, member):
    changes = dict(row.changes)
    if viewer != "dm":
        if "owner" in changes:
            changes["owner"] = {
                key: "party"
                if value == "party"
                else "you"
                if value == viewer
                else "character"
                for key, value in changes["owner"].items()
            }
        # Audit edits must not bypass entity/event audience projections.
        if "entity_id" in changes:
            changes["entity_id"] = {
                key: value
                if value and _note_entities(session, row.campaign_id, viewer, [value])
                else None
                for key, value in changes["entity_id"].items()
            }
        if "source_event_id" in changes:
            visible = session.exec(
                select(SessionEvent.id).where(
                    SessionEvent.id == changes["source_event_id"],
                    SessionEvent.campaign_id == row.campaign_id,
                    audience_predicate(SessionEvent, viewer, member),
                )
            ).first()
            if visible is None:
                changes.pop("source_event_id")
    result = {
        "id": row.id,
        "item_id": row.item_id,
        "action": row.action,
        "delta": row.delta,
        "quantity_after": row.quantity_after,
        "reason": row.reason,
        "session_id": row.session_id,
        "event_id": row.event_id,
        "created_at": _inventory_iso(row.created_at),
        "is_mine": row.who_member_id is not None and row.who_member_id == member.id,
        "changes": changes,
    }
    if viewer == "dm":
        result["who_member_id"] = row.who_member_id
    return result


@router.get("/campaigns/{campaign_id}/inventory")
def list_inventory(
    campaign_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> list[dict]:
    member = _get_member_or_404(session, campaign_id, email)
    viewer = _viewer_for_member(session, campaign_id, member)
    rows = session.exec(
        select(InventoryItem)
        .where(
            InventoryItem.campaign_id == campaign_id,
            inventory_predicate(InventoryItem, viewer),
        )
        .order_by(
            (InventoryItem.owner_kind == "party").desc(),
            InventoryItem.player_character_id,
            InventoryItem.name,
            InventoryItem.id,
        )
    ).all()
    return [_inventory_view(session, row, viewer) for row in rows]


@router.get("/campaigns/{campaign_id}/inventory/changes")
def list_inventory_changes(
    campaign_id: str,
    item_id: str | None = None,
    limit: int = Query(default=100, ge=1, le=500),
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> list[dict]:
    member = _get_member_or_404(session, campaign_id, email)
    viewer = _viewer_for_member(session, campaign_id, member)
    query = (
        select(InventoryChange)
        .join(InventoryItem, InventoryItem.id == InventoryChange.item_id)
        .where(
            InventoryChange.campaign_id == campaign_id,
            InventoryItem.campaign_id == campaign_id,
        )
    )
    if viewer != "dm":
        query = query.where(inventory_predicate(InventoryItem, viewer))
    if item_id is not None:
        try:
            UUID(item_id)
        except ValueError as exc:
            raise HTTPException(422, detail="invalid item id") from exc
        # A requested invisible item is indistinguishable from a missing one.
        if viewer != "dm":
            _get_inventory_or_404(session, campaign_id, str(item_id), viewer)
        query = query.where(InventoryChange.item_id == str(item_id))
    rows = session.exec(
        query.order_by(
            InventoryChange.created_at.desc(), InventoryChange.id.desc()
        ).limit(limit)
    ).all()
    return [_inventory_change_view(session, row, viewer, member) for row in rows]


@router.post("/campaigns/{campaign_id}/inventory")
def create_inventory(
    campaign_id: str,
    body: InventoryCreateRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict:
    member = _require_dm(session, campaign_id, email)
    viewer = _viewer_for_member(session, campaign_id, member)
    kind, pc_id = _inventory_destination(session, campaign_id, body.owner)
    if body.entity_id is not None:
        _validate_note_links(
            session, campaign_id, viewer, NoteLinks(entity_ids=[body.entity_id])
        )
    changes = {}
    if body.source_event_id is not None:
        event = session.exec(
            select(SessionEvent).where(
                SessionEvent.id == str(body.source_event_id),
                SessionEvent.campaign_id == campaign_id,
            )
        ).first()
        if event is None:
            raise HTTPException(404, detail="event not found")
        changes["source_event_id"] = event.id
    row = InventoryItem(
        campaign_id=campaign_id,
        owner_kind=kind,
        player_character_id=pc_id,
        name=body.name,
        quantity=body.quantity,
        notes=body.notes,
        entity_id=str(body.entity_id) if body.entity_id else None,
        hidden_from_party=body.hidden_from_party,
    )
    session.add(row)
    _record_inventory(
        session,
        row,
        member,
        [_inventory_change(row, member, "create", row.quantity, body.reason, changes)],
    )
    session.refresh(row)
    return _inventory_view(session, row, viewer)


@router.patch("/campaigns/{campaign_id}/inventory/{item_id}")
def patch_inventory(
    campaign_id: str,
    item_id: str,
    body: InventoryPatchRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict:
    member = _get_member_or_404(session, campaign_id, email)
    viewer = _viewer_for_member(session, campaign_id, member)
    row = _get_inventory_or_404(session, campaign_id, item_id, viewer, lock=True)
    fields = body.model_dump(exclude_unset=True, exclude={"reason"})
    if viewer != "dm" and (
        row.player_character_id != viewer or set(fields) - {"quantity"}
    ):
        raise HTTPException(403, detail="inventory edit not permitted")
    if body.entity_id is not None:
        _validate_note_links(
            session, campaign_id, viewer, NoteLinks(entity_ids=[body.entity_id])
        )
        fields["entity_id"] = str(body.entity_id)
    old_quantity = row.quantity
    changes = {
        key: {"from": getattr(row, key), "to": value} for key, value in fields.items()
    }
    for key, value in fields.items():
        setattr(row, key, value)
    row.updated_at = datetime.now(timezone.utc)
    _record_inventory(
        session,
        row,
        member,
        [
            _inventory_change(
                row, member, "update", row.quantity - old_quantity, body.reason, changes
            )
        ],
    )
    session.refresh(row)
    return _inventory_view(session, row, viewer)


@router.post("/campaigns/{campaign_id}/inventory/{item_id}/move")
def move_inventory(
    campaign_id: str,
    item_id: str,
    body: InventoryMoveRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict:
    member = _get_member_or_404(session, campaign_id, email)
    viewer = _viewer_for_member(session, campaign_id, member)
    row = _get_inventory_or_404(session, campaign_id, item_id, viewer, lock=True)
    expected = body.expected_updated_at
    updated_at = datetime.fromisoformat(_inventory_iso(row.updated_at))
    # Compared as instants: a date at either end of the calendar has no UTC form.
    if expected is not None and expected != updated_at:
        raise HTTPException(
            409, detail="This item changed. Close this form and open it again."
        )
    if viewer != "dm" and not (
        not row.hidden_from_party
        and (
            row.player_character_id == viewer
            and body.owner == "party"
            or row.owner_kind == "party"
            and body.owner == viewer
        )
    ):
        raise HTTPException(403, detail="inventory move not permitted")
    kind, pc_id = _inventory_destination(session, campaign_id, body.owner)
    quantity = row.quantity if body.quantity is None else body.quantity
    if not 0 < quantity <= row.quantity:
        raise HTTPException(422, detail="move quantity exceeds available inventory")
    changes = {
        "owner": {
            "from": _inventory_owner(row),
            "to": "party" if kind == "party" else pc_id,
        }
    }
    row.updated_at = datetime.now(timezone.utc)
    if quantity == row.quantity:
        row.owner_kind, row.player_character_id = kind, pc_id
        destination = row
        audit = [_inventory_change(row, member, "move", 0, body.reason, changes)]
    else:
        row.quantity -= quantity
        destination = InventoryItem(
            campaign_id=campaign_id,
            owner_kind=kind,
            player_character_id=pc_id,
            name=row.name,
            quantity=quantity,
            notes=row.notes,
            entity_id=row.entity_id,
            hidden_from_party=row.hidden_from_party,
        )
        session.add_all([row, destination])
        audit = [
            _inventory_change(row, member, "move", -quantity, body.reason, changes),
            _inventory_change(
                destination, member, "move", quantity, body.reason, changes
            ),
        ]
    _record_inventory(session, destination, member, audit)
    session.refresh(destination)
    return _inventory_view(session, destination, viewer)


@router.delete("/campaigns/{campaign_id}/inventory/{item_id}", status_code=204)
def delete_inventory(
    campaign_id: str,
    item_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
):
    member = _require_dm(session, campaign_id, email)
    row = _get_inventory_or_404(session, campaign_id, item_id, "dm", lock=True)
    row.deleted_at = row.updated_at = datetime.now(timezone.utc)
    _record_inventory(
        session, row, member, [_inventory_change(row, member, "delete", 0, "", {})]
    )


# --- Player characters --------------------------------------------------


class CharacterCreateRequest(BaseModel):
    character_name: str
    player_name: str | None = None
    class_name: str | None = None
    level: int | None = None
    sheet: dict = {}


class CharacterView(BaseModel):
    id: str
    campaign_id: str
    player_name: str | None
    character_name: str
    class_name: str | None
    level: int | None
    sheet: dict


class CharacterNameRequest(BaseModel):
    model_config = ConfigDict(extra="forbid", str_strip_whitespace=True)

    name: str = Field(min_length=1, max_length=120)


@router.post(
    "/campaigns/{campaign_id}/characters",
    response_model=CharacterView,
)
def create_character(
    campaign_id: str,
    body: CharacterCreateRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> PlayerCharacter:
    _require_dm(session, campaign_id, email)
    character = PlayerCharacter(
        campaign_id=campaign_id,
        character_name=body.character_name,
        player_name=body.player_name,
        class_name=body.class_name,
        level=body.level,
        sheet=body.sheet,
    )
    session.add(character)
    session.commit()
    session.refresh(character)
    return character


@router.post(
    "/campaigns/{campaign_id}/characters/self",
    response_model=CharacterView,
)
def create_own_character(
    campaign_id: str,
    body: CharacterNameRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> PlayerCharacter:
    member = _get_member_or_404(session, campaign_id, email)
    if member.role != "player":
        raise HTTPException(status_code=403, detail="campaign player role required")
    # Refresh after the lock: another request may have assigned this member.
    member = session.exec(
        select(CampaignMember)
        .where(CampaignMember.id == member.id)
        .with_for_update()
        .execution_options(populate_existing=True)
    ).one()
    if member.player_character_id is not None:
        raise HTTPException(status_code=409, detail="player already has a character")
    character = PlayerCharacter(campaign_id=campaign_id, character_name=body.name)
    session.add(character)
    session.flush()
    member.player_character_id = character.id
    session.add(member)
    session.commit()
    session.refresh(character)
    return character


@router.get(
    "/campaigns/{campaign_id}/characters",
    response_model=list[CharacterView],
)
def list_characters(
    campaign_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> list[PlayerCharacter]:
    member = _get_member_or_404(session, campaign_id, email)
    query = select(PlayerCharacter).where(PlayerCharacter.campaign_id == campaign_id)
    if member.role != "dm":
        if member.player_character_id is None:
            return []
        query = query.where(PlayerCharacter.id == member.player_character_id)
    return session.exec(query.order_by(PlayerCharacter.character_name)).all()


# --- Versioned character sheets ----------------------------------------


class CharacterSheetView(BaseModel):
    id: str
    campaign_id: str
    player_character_id: str
    version: int
    contract_version: int
    status: CharacterSheetStatus
    sheet: dict
    derived: dict
    created_by_email: str
    submitted_at: datetime | None
    decided_at: datetime | None
    decision_comment: str | None
    decided_by_email: str | None
    created_at: datetime
    updated_at: datetime


class CharacterSheetHistoryView(BaseModel):
    character: CharacterView
    viewer_role: MemberRole
    versions: list[CharacterSheetView]


class SheetAncestryOption(BaseModel):
    id: str
    name: str
    size: str | None
    speed: str | None


class SheetClassOption(BaseModel):
    id: str
    name: str
    hit_die: str | None
    primary_ability: str | None
    saves: str | None


class SheetOptionsView(BaseModel):
    ancestries: list[SheetAncestryOption]
    classes: list[SheetClassOption]


class SheetDecisionRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    comment: str | None = Field(default=None, max_length=1000)

    @field_validator("comment")
    @classmethod
    def normalize_comment(cls, value: str | None) -> str | None:
        if value is None:
            return None
        normalized = " ".join(value.split())
        return normalized or None


class CharacterSheetDraftUpdate(CharacterSheetV1):
    expected_updated_at: AwareDatetime | None = None


def _sheet_editor_email(
    expected_user_id: Annotated[str, Header(alias="X-Grimoire-Expected-User-Id")],
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> str:
    """Check the editor's account before a sheet write. Only login supplies identity."""
    user = _request_user(session, email)
    if user is None or user.id != expected_user_id:
        raise HTTPException(
            status_code=409,
            detail="Your account changed. Reload Grimoire before editing this sheet.",
        )
    return email


def _require_character_reader(
    session: Session,
    campaign_id: str,
    player_character_id: str,
    email: str,
) -> tuple[CampaignMember, PlayerCharacter]:
    member = _get_member_or_404(session, campaign_id, email)
    character = _get_character_in_campaign_or_404(
        session, campaign_id, player_character_id
    )
    if member.role == "player" and member.player_character_id != character.id:
        raise HTTPException(status_code=404, detail="player character not found")
    return member, character


def _require_character_owner(
    session: Session,
    campaign_id: str,
    player_character_id: str,
    email: str,
) -> tuple[CampaignMember, PlayerCharacter]:
    member, character = _require_character_reader(
        session, campaign_id, player_character_id, email
    )
    if member.role != "player":
        raise HTTPException(status_code=403, detail="player role required")
    if member.player_character_id != character.id:
        raise HTTPException(status_code=404, detail="player character not found")
    return member, character


def _get_sheet_version_or_404(
    session: Session,
    campaign_id: str,
    player_character_id: str,
    sheet_version_id: str,
) -> CharacterSheetVersion:
    _require_pg_uuid(session, sheet_version_id, "character sheet version not found")
    # Every caller mutates this version. Re-read its status under the lock so
    # another tab's submit or decision cannot turn a valid check into a 500.
    version = session.exec(
        select(CharacterSheetVersion)
        .where(
            CharacterSheetVersion.id == sheet_version_id,
            CharacterSheetVersion.campaign_id == campaign_id,
            CharacterSheetVersion.player_character_id == player_character_id,
        )
        .with_for_update()
        .execution_options(populate_existing=True)
    ).one_or_none()
    if version is None:
        raise HTTPException(status_code=404, detail="character sheet version not found")
    return version


def _derive_sheet_or_422(
    session: Session,
    campaign_id: str,
    player_character_id: str,
    sheet: CharacterSheetV1,
) -> dict:
    try:
        return derive_sheet(session, campaign_id, player_character_id, sheet)
    except SheetValidationError as exc:
        raise HTTPException(status_code=422, detail=str(exc)) from exc


@router.get(
    "/campaigns/{campaign_id}/characters/{player_character_id}/sheets",
    response_model=CharacterSheetHistoryView,
)
def list_character_sheet_versions(
    campaign_id: str,
    player_character_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> CharacterSheetHistoryView:
    member, character = _require_character_reader(
        session, campaign_id, player_character_id, email
    )
    versions = session.exec(
        select(CharacterSheetVersion)
        .where(
            CharacterSheetVersion.campaign_id == campaign_id,
            CharacterSheetVersion.player_character_id == player_character_id,
        )
        .order_by(CharacterSheetVersion.version.desc())
    ).all()
    return CharacterSheetHistoryView(
        character=CharacterView.model_validate(character, from_attributes=True),
        viewer_role=member.role,
        versions=[
            CharacterSheetView.model_validate(version, from_attributes=True)
            for version in versions
        ],
    )


@router.get(
    "/campaigns/{campaign_id}/characters/{player_character_id}/sheets/options",
    response_model=SheetOptionsView,
)
def list_character_sheet_options(
    campaign_id: str,
    player_character_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict:
    """The corpus ancestries and classes a sheet for this character may name.

    The same selection ``derive_sheet`` validates against, with the class
    facts it calculates from, so the form offers only what a draft accepts.
    """
    _require_character_reader(session, campaign_id, player_character_id, email)
    return sheet_options(session, campaign_id, player_character_id)


@router.post(
    "/campaigns/{campaign_id}/characters/{player_character_id}/sheets/drafts",
    response_model=CharacterSheetView,
)
def create_character_sheet_draft(
    campaign_id: str,
    player_character_id: str,
    body: CharacterSheetV1,
    email: str = Depends(_sheet_editor_email),
    session: Session = Depends(get_session),
) -> CharacterSheetVersion:
    _require_character_owner(session, campaign_id, player_character_id, email)
    session.exec(
        select(PlayerCharacter)
        .where(PlayerCharacter.id == player_character_id)
        .with_for_update()
    ).first()
    latest = session.exec(
        select(CharacterSheetVersion)
        .where(CharacterSheetVersion.player_character_id == player_character_id)
        .order_by(CharacterSheetVersion.version.desc())
    ).first()
    if latest is not None and latest.status in ("draft", "submitted"):
        raise HTTPException(
            status_code=409, detail="character already has an open draft"
        )

    version_number = 1 if latest is None else latest.version + 1
    derived = _derive_sheet_or_422(session, campaign_id, player_character_id, body)
    version = CharacterSheetVersion(
        campaign_id=campaign_id,
        player_character_id=player_character_id,
        version=version_number,
        sheet=body.model_dump(),
        derived=derived,
        created_by_email=email,
    )
    session.add(version)
    session.commit()
    session.refresh(version)
    return version


@router.patch(
    "/campaigns/{campaign_id}/characters/{player_character_id}/sheets/"
    "{sheet_version_id}",
    response_model=CharacterSheetView,
)
def update_character_sheet_draft(
    campaign_id: str,
    player_character_id: str,
    sheet_version_id: str,
    body: CharacterSheetDraftUpdate,
    email: str = Depends(_sheet_editor_email),
    session: Session = Depends(get_session),
) -> CharacterSheetVersion:
    _require_character_owner(session, campaign_id, player_character_id, email)
    version = _get_sheet_version_or_404(
        session, campaign_id, player_character_id, sheet_version_id
    )
    if version.status != "draft":
        raise HTTPException(status_code=409, detail="only a draft can be edited")
    current_updated_at = version.updated_at
    if current_updated_at.tzinfo is None:
        # SQLite fixtures reload timezone-aware columns as naive UTC values.
        current_updated_at = current_updated_at.replace(tzinfo=timezone.utc)
    if (
        body.expected_updated_at is not None
        and body.expected_updated_at != current_updated_at
    ):
        raise HTTPException(
            status_code=409,
            detail=(
                "This sheet changed since you opened it. "
                "Review the latest version before saving."
            ),
        )
    sheet = CharacterSheetV1.model_validate(
        body.model_dump(exclude={"expected_updated_at"})
    )
    version.sheet = sheet.model_dump()
    version.derived = _derive_sheet_or_422(
        session, campaign_id, player_character_id, sheet
    )
    version.updated_at = max(
        datetime.now(timezone.utc), current_updated_at + timedelta(microseconds=1)
    )
    session.add(version)
    session.commit()
    session.refresh(version)
    return version


@router.post(
    "/campaigns/{campaign_id}/characters/{player_character_id}/sheets/"
    "{sheet_version_id}/submit",
    response_model=CharacterSheetView,
)
def submit_character_sheet_draft(
    campaign_id: str,
    player_character_id: str,
    sheet_version_id: str,
    email: str = Depends(_sheet_editor_email),
    session: Session = Depends(get_session),
) -> CharacterSheetVersion:
    _require_character_owner(session, campaign_id, player_character_id, email)
    version = _get_sheet_version_or_404(
        session, campaign_id, player_character_id, sheet_version_id
    )
    if version.status != "draft":
        raise HTTPException(status_code=409, detail="only a draft can be submitted")
    now = datetime.now(timezone.utc)
    version.status = "submitted"
    version.submitted_at = now
    version.updated_at = now
    session.add(version)
    session.commit()
    session.refresh(version)
    return version


def _decide_character_sheet(
    *,
    session: Session,
    campaign_id: str,
    player_character_id: str,
    sheet_version_id: str,
    email: str,
    status: Literal["approved", "returned"],
    comment: str | None,
) -> CharacterSheetVersion:
    _require_dm(session, campaign_id, email)
    character = _get_character_in_campaign_or_404(
        session, campaign_id, player_character_id
    )
    version = _get_sheet_version_or_404(
        session, campaign_id, player_character_id, sheet_version_id
    )
    if version.status != "submitted":
        raise HTTPException(
            status_code=409, detail="only a submitted sheet can be decided"
        )
    if status == "returned" and comment is None:
        raise HTTPException(status_code=422, detail="a return comment is required")

    now = datetime.now(timezone.utc)
    version.status = status
    version.decision_comment = comment
    version.decided_by_email = email
    version.decided_at = now
    version.updated_at = now
    if status == "approved":
        character.class_name = version.sheet["class_name"]
        character.level = version.sheet["level"]
        character.sheet = version.sheet
        session.add(character)
    session.add(version)
    session.commit()
    session.refresh(version)
    return version


@router.post(
    "/campaigns/{campaign_id}/characters/{player_character_id}/sheets/"
    "{sheet_version_id}/approve",
    response_model=CharacterSheetView,
)
def approve_character_sheet(
    campaign_id: str,
    player_character_id: str,
    sheet_version_id: str,
    body: SheetDecisionRequest,
    email: str = Depends(_sheet_editor_email),
    session: Session = Depends(get_session),
) -> CharacterSheetVersion:
    return _decide_character_sheet(
        session=session,
        campaign_id=campaign_id,
        player_character_id=player_character_id,
        sheet_version_id=sheet_version_id,
        email=email,
        status="approved",
        comment=body.comment,
    )


@router.post(
    "/campaigns/{campaign_id}/characters/{player_character_id}/sheets/"
    "{sheet_version_id}/return",
    response_model=CharacterSheetView,
)
def return_character_sheet(
    campaign_id: str,
    player_character_id: str,
    sheet_version_id: str,
    body: SheetDecisionRequest,
    email: str = Depends(_sheet_editor_email),
    session: Session = Depends(get_session),
) -> CharacterSheetVersion:
    return _decide_character_sheet(
        session=session,
        campaign_id=campaign_id,
        player_character_id=player_character_id,
        sheet_version_id=sheet_version_id,
        email=email,
        status="returned",
        comment=body.comment,
    )


# --- Campaign membership -----------------------------------------------


class MemberCharacterRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    player_character_id: str | None = None
    new: CharacterNameRequest | None = None

    @model_validator(mode="after")
    def exactly_one_character(self) -> MemberCharacterRequest:
        has_id = "player_character_id" in self.model_fields_set
        has_new = "new" in self.model_fields_set
        if has_id == has_new or (has_new and self.new is None):
            raise ValueError("provide exactly one of player_character_id or new")
        return self


class MemberView(BaseModel):
    id: str
    email: str
    role: MemberRole
    player_character_id: str | None
    character_name: str | None
    created_at: datetime


def _member_view(session: Session, member: CampaignMember) -> MemberView:
    user = session.get(AppUser, member.app_user_id)
    if user is None:
        raise HTTPException(status_code=500, detail="campaign member user missing")
    return MemberView(
        id=member.id,
        email=user.email,
        role=member.role,
        player_character_id=member.player_character_id,
        character_name=_member_character_name(session, member),
        created_at=member.created_at,
    )


def _member_character_name(session: Session, member: CampaignMember) -> str | None:
    if member.player_character_id is None:
        return None
    return _get_character_in_campaign_or_404(
        session, member.campaign_id, member.player_character_id
    ).character_name


@router.put(
    "/campaigns/{campaign_id}/members/{member_id}/character",
    response_model=MemberView,
)
def assign_member_character(
    campaign_id: str,
    member_id: str,
    body: MemberCharacterRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> MemberView:
    _require_dm(session, campaign_id, email)
    _require_pg_uuid(session, member_id, "player membership not found")
    session.exec(
        select(Campaign)
        .where(Campaign.id == campaign_id)
        .with_for_update(key_share=True)
    ).one()
    # Self creation locks this row too; serialize against it before reading the link.
    # FOR NO KEY UPDATE still serializes concurrent PUTs but does not block
    # the FOR KEY SHARE a concurrent self-create insert takes on this row.
    member = session.exec(
        select(CampaignMember)
        .where(
            CampaignMember.id == member_id,
            CampaignMember.campaign_id == campaign_id,
            CampaignMember.role == "player",
        )
        .with_for_update()
        .execution_options(populate_existing=True)
    ).first()
    if member is None:
        raise HTTPException(status_code=404, detail="player membership not found")
    try:
        if body.new is not None:
            character = PlayerCharacter(
                campaign_id=campaign_id, character_name=body.new.name
            )
            session.add(character)
            session.flush()
            character_id = character.id
        else:
            character_id = body.player_character_id
            if character_id is not None:
                _get_character_in_campaign_or_404(session, campaign_id, character_id)
                assigned = session.exec(
                    select(CampaignMember).where(
                        CampaignMember.campaign_id == campaign_id,
                        CampaignMember.player_character_id == character_id,
                        CampaignMember.id != member.id,
                    )
                ).first()
                if assigned is not None:
                    raise HTTPException(
                        status_code=409, detail="character already assigned"
                    )
        member.player_character_id = character_id
        session.add(member)
        session.commit()
    except IntegrityError as exc:
        session.rollback()
        raise HTTPException(
            status_code=409, detail="character already assigned"
        ) from exc
    session.refresh(member)
    return _member_view(session, member)


@router.get("/campaigns/{campaign_id}/members", response_model=list[MemberView])
def list_members(
    campaign_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> list[MemberView]:
    _require_dm(session, campaign_id, email)
    members = session.exec(
        select(CampaignMember)
        .where(CampaignMember.campaign_id == campaign_id)
        .order_by(CampaignMember.created_at)
    ).all()
    return [_member_view(session, member) for member in members]


@router.delete(
    "/campaigns/{campaign_id}/members/{member_id}",
    status_code=204,
)
def revoke_player(
    campaign_id: str,
    member_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> None:
    _require_owner(session, campaign_id, email)
    _require_pg_uuid(session, member_id, "player membership not found")
    session.exec(
        select(Campaign)
        .where(Campaign.id == campaign_id)
        .with_for_update(key_share=True)
    ).one()
    member = session.get(CampaignMember, member_id)
    if member is None or member.campaign_id != campaign_id or member.role != "player":
        raise HTTPException(status_code=404, detail="player membership not found")
    invitation = session.exec(
        select(CampaignInvitation)
        .where(
            CampaignInvitation.campaign_id == campaign_id,
            CampaignInvitation.invitee_id == member.app_user_id,
        )
        .with_for_update()
    ).first()
    if invitation is not None:
        invitation.status = "revoked"
        session.add(invitation)
    links = session.exec(
        select(CampaignJoinLink)
        .where(
            CampaignJoinLink.campaign_id == campaign_id,
            CampaignJoinLink.recipient_id == member.app_user_id,
            CampaignJoinLink.status.in_(["pending", "accepted"]),
        )
        .with_for_update()
    ).all()
    for link in links:
        link.status = "revoked"
    session.delete(member)
    session.commit()


# --- Knowledge grants ----------------------------------------------------


class GrantUpdateRequest(BaseModel):
    grant_scope: GrantScope | None = None
    revealed_details: dict | None = None


class BulkGrantItem(BaseModel):
    model_config = ConfigDict(extra="forbid")

    entity_id: str
    player_character_id: str
    grant_scope: GrantScope
    revealed_details: dict | None = None


class BulkGrantRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    grants: list[BulkGrantItem] = Field(min_length=1, max_length=50)
    granted_in_session: str | None = None

    @model_validator(mode="after")
    def shared_axis_and_unique_pairs(self):
        pairs = {
            (item.entity_id.casefold(), item.player_character_id.casefold())
            for item in self.grants
        }
        if len(pairs) != len(self.grants):
            raise ValueError("duplicate entity and character pair")
        if (
            len({item.entity_id.casefold() for item in self.grants}) != 1
            and len({item.player_character_id.casefold() for item in self.grants}) != 1
        ):
            raise ValueError("grants must share an entity or a player character")
        return self


class GrantView(BaseModel):
    id: str
    campaign_id: str
    entity_id: str
    player_character_id: str
    grant_scope: GrantScope
    revealed_details: dict | None
    granted_in_session: str | None
    created_at: datetime


def _validate_reveal_id(value: str, detail: str) -> None:
    """Accept dashed UUIDs in either case, preserving SQLite fixture spelling."""
    try:
        if value.casefold() != str(UUID(value)):
            raise ValueError("identifier must use dashed UUID spelling")
    except ValueError as exc:
        raise HTTPException(status_code=404, detail=detail) from exc


@router.post("/campaigns/{campaign_id}/grants/preview")
def preview_grants(
    campaign_id: str,
    body: BulkGrantRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> list[dict]:
    _require_dm(session, campaign_id, email)
    previews = []
    for item in body.grants:
        _get_character_in_campaign_or_404(
            session, campaign_id, item.player_character_id
        )
        entity = session.get(Entity, item.entity_id)
        if entity is None or not entity_belongs_to_campaign(
            session, campaign_id, entity
        ):
            raise HTTPException(status_code=404, detail="entity not found")
        detail_model = ENTITY_DETAIL_MODELS.get(entity.entity_type)
        detail = session.get(detail_model, entity.id) if detail_model else None
        grant = KnowledgeGrant(campaign_id=campaign_id, **item.model_dump())
        previews.append(
            {
                "player_character_id": item.player_character_id,
                "projection": jsonable_encoder(
                    project_entity(
                        entity,
                        detail,
                        grant,
                        item.player_character_id,
                        context="relationship",
                    )
                ),
            }
        )
    return previews


def _get_character_in_campaign_or_404(
    session: Session, campaign_id: str, player_character_id: str
) -> PlayerCharacter:
    _require_pg_uuid(
        session, player_character_id, "player character not found in this campaign"
    )
    character = session.get(PlayerCharacter, player_character_id)
    if character is None or character.campaign_id != campaign_id:
        raise HTTPException(
            status_code=404,
            detail="player character not found in this campaign",
        )
    return character


def _current_reveal_session(session: Session, campaign_id: str) -> GameSession | None:
    return session.exec(
        select(GameSession).where(
            GameSession.campaign_id == campaign_id,
            GameSession.status.in_(("active", "paused")),
        )
    ).first()


def _reveal_identity(entity: Entity, grant: KnowledgeGrant) -> dict[str, Any]:
    return {
        "entity_id": entity.id,
        "name": entity.name,
        "entity_type": entity.entity_type,
        "grant_scope": grant.grant_scope,
    }


def _reveal_body(session: Session, grant: KnowledgeGrant) -> dict[str, Any]:
    """Snapshot only the persisted grant's grantee projection, JSON-safe."""
    entity = session.get(Entity, grant.entity_id)
    body = _reveal_identity(entity, grant)
    if grant.grant_scope != "name_only":
        detail_model = ENTITY_DETAIL_MODELS.get(entity.entity_type)
        detail = session.get(detail_model, entity.id) if detail_model else None
        body["entity"] = project_entity(
            entity, detail, grant, grant.player_character_id, context="lookup"
        )
    return jsonable_encoder(body)


def _append_reveal(
    session: Session,
    game_session: GameSession,
    member: CampaignMember,
    pc_id: str,
    body: dict[str, Any],
) -> None:
    try:
        append_event(
            session,
            game_session=game_session,
            kind="reveal",
            audience=Audience("pcs", {pc_id}),
            author_member_id=member.id,
            body=body,
        )
    except SessionEndedError as exc:
        session.rollback()
        raise HTTPException(status_code=409, detail=str(exc)) from exc
    except Exception:
        session.rollback()
        raise


@router.post(
    "/campaigns/{campaign_id}/grants/bulk",
    response_model=list[GrantView],
)
def create_bulk_grants(
    campaign_id: str,
    body: BulkGrantRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> list[KnowledgeGrant]:
    """Validate the entire batch, then commit grants and per-PC reveals once."""
    member = _require_dm(session, campaign_id, email)
    if body.granted_in_session is not None:
        _validate_reveal_id(body.granted_in_session, "session not found")
        explicit = session.get(GameSession, body.granted_in_session)
        if explicit is None or explicit.campaign_id != campaign_id:
            raise HTTPException(status_code=404, detail="session not found")
    validated: list[tuple[BulkGrantItem, str, str]] = []
    for item in body.grants:
        _validate_reveal_id(
            item.player_character_id, "player character not found in this campaign"
        )
        _validate_reveal_id(item.entity_id, "entity not found")
        character = _get_character_in_campaign_or_404(
            session, campaign_id, item.player_character_id
        )
        entity = session.get(Entity, item.entity_id)
        if entity is None or not entity_belongs_to_campaign(
            session, campaign_id, entity
        ):
            raise HTTPException(status_code=404, detail="entity not found")
        existing = session.exec(
            select(KnowledgeGrant.id).where(
                KnowledgeGrant.entity_id == entity.id,
                KnowledgeGrant.player_character_id == character.id,
            )
        ).first()
        if existing is not None:
            raise HTTPException(
                status_code=409,
                detail="grant already exists for this entity and character",
            )
        validated.append((item, entity.id, character.id))

    current = _current_reveal_session(session, campaign_id)
    grants = [
        KnowledgeGrant(
            campaign_id=campaign_id,
            entity_id=entity_id,
            player_character_id=pc_id,
            grant_scope=item.grant_scope,
            revealed_details=item.revealed_details,
            granted_in_session=(
                body.granted_in_session
                if body.granted_in_session is not None or current is None
                else current.id
            ),
        )
        for item, entity_id, pc_id in validated
    ]
    session.add_all(grants)
    session.flush()
    if current is not None:
        reveals: dict[str, list[dict[str, Any]]] = {}
        for grant in grants:
            reveals.setdefault(grant.player_character_id, []).append(
                _reveal_body(session, grant)
            )
        for pc_id, bodies in reveals.items():
            _append_reveal(session, current, member, pc_id, {"reveals": bodies})
    session.commit()
    for grant in grants:
        session.refresh(grant)
    return grants


@router.get("/campaigns/{campaign_id}/grants", response_model=list[GrantView])
def list_grants(
    campaign_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> list[KnowledgeGrant]:
    _require_dm(session, campaign_id, email)
    return session.exec(
        select(KnowledgeGrant)
        .where(KnowledgeGrant.campaign_id == campaign_id)
        .order_by(KnowledgeGrant.created_at)
    ).all()


def _retract_grant_history(session: Session, grant: KnowledgeGrant) -> None:
    previous = session.exec(
        select(SessionEvent)
        .where(
            SessionEvent.campaign_id == grant.campaign_id,
            SessionEvent.kind == "reveal",
            SessionEvent.retracted_at.is_(None),
        )
        .order_by(SessionEvent.id)
        .with_for_update()
        .execution_options(populate_existing=True)
    ).all()
    changed = []
    for event in previous:
        if (
            "reveals" in event.body
            and grant.player_character_id in event.audience_pc_ids
        ):
            if any(
                item["entity_id"] == grant.entity_id
                for item in reveal_items(event.body)
            ):
                event.body = {
                    **event.body,
                    "retracted_entity_ids": [
                        *event.body.get("retracted_entity_ids", []),
                        grant.entity_id,
                    ],
                }
                if not reveal_items(event.body):
                    event.retracted_at = datetime.now(timezone.utc)
                changed.append(event)
            continue
        if (
            event.body.get("entity_id") == grant.entity_id
            and grant.player_character_id in event.audience_pc_ids
        ):
            event.retracted_at = datetime.now(timezone.utc)
            changed.append(event)
    session.add_all(changed)
    sync_events_embeddings(session, changed)


@router.patch(
    "/campaigns/{campaign_id}/grants/{grant_id}",
    response_model=GrantView,
)
def update_grant(
    campaign_id: str,
    grant_id: str,
    body: GrantUpdateRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> KnowledgeGrant:
    member = _require_dm(session, campaign_id, email)
    _require_pg_uuid(session, grant_id, "grant not found")
    grant = session.get(KnowledgeGrant, grant_id)
    if grant is None or grant.campaign_id != campaign_id:
        raise HTTPException(status_code=404, detail="grant not found")

    previous_scope = grant.grant_scope
    previous_details = grant.revealed_details
    if body.grant_scope is not None:
        grant.grant_scope = body.grant_scope
    if body.revealed_details is not None:
        grant.revealed_details = body.revealed_details

    session.add(grant)
    if grant.grant_scope != previous_scope or (
        grant.grant_scope == "partial" and grant.revealed_details != previous_details
    ):
        _retract_grant_history(session, grant)
        current = _current_reveal_session(session, campaign_id)
        if current is not None:
            session.flush()
            _append_reveal(
                session,
                current,
                member,
                grant.player_character_id,
                _reveal_body(session, grant),
            )
    session.commit()
    session.refresh(grant)
    return grant


@router.delete("/campaigns/{campaign_id}/grants/{grant_id}", status_code=204)
def delete_grant(
    campaign_id: str,
    grant_id: str,
    silent: bool = Query(default=False),
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> None:
    """Revoke a grant (the grant editor's "none" scope). Idempotent-ish: a
    missing grant is a 404, matching update_grant's not-found semantics. Removing
    a grant on a non-global entity or a campaign-adventure entity returns it to
    invisible for that character; on an unlinked global entity it drops the
    character back to the default full view."""
    member = _require_dm(session, campaign_id, email)
    _require_pg_uuid(session, grant_id, "grant not found")
    grant = session.get(KnowledgeGrant, grant_id)
    if grant is None or grant.campaign_id != campaign_id:
        raise HTTPException(status_code=404, detail="grant not found")
    _retract_grant_history(session, grant)
    current = _current_reveal_session(session, campaign_id)
    if current is not None:
        body = {"retracted": True, "silent": silent}
        if not silent:
            body.update(_reveal_identity(session.get(Entity, grant.entity_id), grant))
        _append_reveal(session, current, member, grant.player_character_id, body)
    session.delete(grant)
    session.commit()


# --- Entities (grant-filtered read paths) --------------------------------

# All read paths below build on visible_entities_query()/project_entity()
# from visibility.py rather than reimplementing the grant predicate.


def _aggregate_dm_rows(
    rows: list[tuple[Entity, KnowledgeGrant | None]],
    *,
    detail=None,
    context: str = "lookup",
) -> tuple[dict[str, dict[str, Any]], list[str]]:
    """Collapses the DM view's one-row-per-grant rows to one item per entity.

    visible_entities_query() for the DM viewer joins on campaign only (not a
    single player_character_id), so an entity with N grants comes back as N
    row tuples sharing the same Entity. This folds those into a single
    projected dict per entity with a "grants" list, preserving first-seen
    order.
    """
    aggregated: dict[str, dict[str, Any]] = {}
    order: list[str] = []
    for entity, grant in rows:
        projected = project_entity(entity, detail, grant, "dm", context=context)
        grant_dict = projected.pop("grant")
        if grant_dict is not None:
            grant_dict = {"id": grant.id, **grant_dict}
        existing = aggregated.get(entity.id)
        if existing is None:
            projected["grants"] = [grant_dict] if grant_dict else []
            aggregated[entity.id] = projected
            order.append(entity.id)
        elif grant_dict:
            existing["grants"].append(grant_dict)
    return aggregated, order


def _parse_offset(cursor: str | None) -> int:
    """Decode the opaque entity-list cursor (a stringified offset). A missing or
    malformed cursor starts from the top rather than erroring, so a stale cursor
    degrades to page one instead of a 422."""
    if cursor is None:
        return 0
    try:
        return max(0, int(cursor))
    except ValueError:
        return 0


def _authorize_reveal_filter(
    session: Session,
    campaign_id: str,
    member: CampaignMember,
    not_granted_to: str | None,
) -> None:
    if not_granted_to is None:
        return
    if member.role != "dm":
        raise HTTPException(status_code=403, detail="campaign DM role required")
    _validate_reveal_id(not_granted_to, "player character not found in this campaign")
    _get_character_in_campaign_or_404(session, campaign_id, not_granted_to)


@router.get("/campaigns/{campaign_id}/entities")
def list_entities(
    campaign_id: str,
    entity_type: EntityType | None = Query(default=None, alias="type"),
    q: str | None = Query(default=None),
    limit: int = Query(default=100, ge=1, le=500),
    cursor: str | None = Query(default=None),
    not_granted_to: str | None = Query(default=None),
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict[str, Any]:
    """Grant-filtered, paginated entity list, spine-level only (no typed detail).

    Returns ``{items, total, next_cursor}``. Item dict shape is scope-dependent
    (full spine, partial identity + revealed_details, or a full spine + grants
    annotation for the DM), so items are plain dicts rather than a fixed
    response_model, matching the heterogeneous-payload pattern used by
    knowledge/router.py.

    DM-only ``not_granted_to`` means "hide entities that PC already knows",
    including global entities and grants of any scope, behind the play flag.

    The projection (DM grant-aggregation, player grant-filtering, name_only
    suppression) has to run in Python before the page is known, so the full
    visible set is materialised and then sliced by ``cursor``/``limit``. At v1
    corpus scale (hundreds of entities) this stays cheap; keyset pagination
    would have to reconcile the DM view's one-row-per-grant fan-out and is not
    worth it yet.
    """
    member = _get_member_or_404(session, campaign_id, email)
    _authorize_reveal_filter(session, campaign_id, member, not_granted_to)
    viewer = _viewer_for_member(session, campaign_id, member)

    query = visible_entities_query(
        campaign_id, viewer, not_granted_to=not_granted_to
    ).order_by(Entity.name)
    if entity_type is not None:
        query = query.where(Entity.entity_type == entity_type)
    if q:
        query = query.where(func.lower(Entity.name).contains(q.lower()))

    rows = session.exec(query).all()

    if viewer == "dm":
        aggregated, order = _aggregate_dm_rows(rows, context="lookup")
        items = [aggregated[entity_id] for entity_id in order]
    else:
        items = []
        for entity, grant in rows:
            projected = project_entity(entity, None, grant, viewer, context="lookup")
            if projected is not None:
                items.append(projected)

    total = len(items)
    offset = _parse_offset(cursor)
    page = items[offset : offset + limit]
    next_offset = offset + limit
    next_cursor = str(next_offset) if next_offset < total else None
    return {"items": page, "total": total, "next_cursor": next_cursor}


@router.get("/campaigns/{campaign_id}/entities/{entity_id}")
def get_entity(
    campaign_id: str,
    entity_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict[str, Any]:
    """Single entity, scope-projected, with typed detail hydrated.

    Existence must not leak past the grant predicate: both a non-visible
    entity and a name_only grant return a plain 404 (project_entity()
    returns None for name_only in lookup context, so both cases collapse to
    the same check below).
    """
    member = _get_member_or_404(session, campaign_id, email)
    _require_pg_uuid(session, entity_id, "entity not found")
    viewer = _viewer_for_member(session, campaign_id, member)

    rows = session.exec(
        visible_entities_query(campaign_id, viewer).where(Entity.id == entity_id)
    ).all()
    if not rows:
        raise HTTPException(status_code=404, detail="entity not found")

    entity = rows[0][0]
    detail_model = ENTITY_DETAIL_MODELS.get(entity.entity_type)
    detail = session.get(detail_model, entity_id) if detail_model else None

    if viewer == "dm":
        aggregated, order = _aggregate_dm_rows(rows, detail=detail, context="lookup")
        return aggregated[order[0]]

    grant = rows[0][1]
    projected = project_entity(entity, detail, grant, viewer, context="lookup")
    if projected is None:
        raise HTTPException(status_code=404, detail="entity not found")
    return projected


# --- Library / corpus (book + chunk reads, corpus-global) ------------

# Books and chunks are NOT campaign-scoped: the corpus is global in v1 (matching
# search._resolve_chunk_hit). Only a chunk's on-page entity chips take a
# campaign + viewpoint, since those are grant-projected; everything else here is
# plain corpus data. All aggregation lives in library.py so these handlers stay
# thin.


# The hub served the next four reads behind its private gateway alone. No
# workload may depend on an edge gate here, so each one needs a verified
# identity. They take no campaign id: any verified human may read the library.
_VERIFIED_READER = [Depends(get_authenticated_identity)]


@router.get("/books", dependencies=_VERIFIED_READER)
def list_books(session: Session = Depends(get_session)) -> list[dict[str, Any]]:
    """Per-book coverage rows for the Library (counts, extraction progress,
    entity yield, timestamps). See library.list_books."""
    return library.list_books(session)


@router.get("/books/{book_id}/sections", dependencies=_VERIFIED_READER)
def list_book_sections(
    book_id: str, session: Session = Depends(get_session)
) -> list[dict[str, Any]]:
    """Ordered section tree for one book (reading order, chunk counts)."""
    return library.list_sections(session, book_id)


@router.get("/books/{book_id}/read", dependencies=_VERIFIED_READER)
def read_book(
    book_id: str,
    cursor: str | None = Query(default=None),
    limit: int = Query(
        default=library.DEFAULT_READ_PAGE, ge=1, le=library.MAX_READ_PAGE
    ),
    session: Session = Depends(get_session),
) -> dict[str, Any]:
    """Seq-ordered page of FULL chunks for the continuous reader. Corpus-
    global like the chunk body itself; image chunks carry the bucket-relative
    object key the frontend server signs into an imgproxy URL."""
    return library.read_page(session, book_id, cursor=cursor, limit=limit)


@router.get("/chunks/{chunk_id}")
def get_chunk(
    chunk_id: str,
    campaign: str = Query(),
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict[str, Any]:
    """One chunk with full content, image URL, seq neighbours, and on-page
    entity chips projected for the (campaign, viewpoint). The campaign/viewpoint
    only shape the entity chips; the chunk body is corpus-global."""
    member = _get_member_or_404(session, campaign, email)
    _require_pg_uuid(session, chunk_id, "chunk not found")
    viewer = _viewer_for_member(session, campaign, member)
    chunk = library.get_chunk(session, campaign, viewer, chunk_id)
    if chunk is None:
        raise HTTPException(status_code=404, detail="chunk not found")
    return chunk


def _stream_s3_image(
    session: Session,
    bucket: str,
    key: str,
    *,
    detail: str,
    headers: dict[str, str] | None = None,
) -> StreamingResponse:
    """Stream one S3 image object: 404 with ``detail`` when it does not exist.

    Shared by the chunk reader and the handout image route. Storage that does
    not answer gives 503. The content type comes from the key's extension;
    unknown suffixes fall back to octet-stream. This is called from sync ``def``
    handlers, so FastAPI runs the blocking boto3 read in its threadpool, off
    the event loop.
    """
    # FastAPI closes the session after the last byte. End the read here, so a
    # slow download does not keep one of the 15 database connections.
    session.rollback()
    try:
        obj = images.open_object(images.storage(), bucket, key)
    except images.StorageUnavailable as exc:
        logger.warning("image storage failed for %s", key, exc_info=True)
        raise HTTPException(503, "image storage unavailable", headers) from exc
    if obj is None:
        raise HTTPException(404, detail, headers)

    return StreamingResponse(
        images.iter_body(obj["Body"]),
        media_type=images.content_type(key),
        headers=headers,
    )


@router.get("/chunks/{chunk_id}/image", dependencies=_VERIFIED_READER)
def get_chunk_image(
    chunk_id: str, session: Session = Depends(get_session)
) -> StreamingResponse:
    """Stream the source illustration behind an image chunk's ``image_ref``.

    404s for a missing chunk or a text chunk (no image_ref).
    """
    _require_pg_uuid(session, chunk_id, "chunk image not found")
    chunk = session.get(KnowledgeChunk, chunk_id)
    if chunk is None or not chunk.image_ref:
        raise HTTPException(status_code=404, detail="chunk image not found")
    key = images.corpus_key(chunk.image_ref)
    if key is None:
        raise HTTPException(status_code=404, detail="chunk image not found")
    return _stream_s3_image(
        session, handout_bucket(), key, detail="chunk image not found"
    )


# --- Knowledge search ------------------------------------------------


@router.get(
    "/campaigns/{campaign_id}/knowledge/search",
)
def search_knowledge_route(
    campaign_id: str,
    q: str = Query(min_length=1, max_length=200),
    k: int = Query(default=10, ge=1, le=50),
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
    embed_client: EmbeddingClient = Depends(get_embedding_client),
) -> list[dict[str, Any]]:
    """Visible entities, notes, journal events and corpus chunks for a member."""
    member = _get_member_or_404(session, campaign_id, email)
    viewer = _viewer_for_member(session, campaign_id, member)
    return search_knowledge(session, embed_client, campaign_id, viewer, member, q, k)


# --- Game sessions ---------------------------------------------------


@router.post(
    "/campaigns/{campaign_id}/facts/{fact_id}/dispute",
)
def dispute_character_fact(
    campaign_id: str,
    fact_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
):
    member = _get_member_or_404(session, campaign_id, email)
    viewer = _viewer_for_member(session, campaign_id, member)
    try:
        UUID(fact_id)
    except ValueError:
        raise HTTPException(status_code=404, detail="Fact not found") from None
    # An unreadable, foreign, party, retracted or missing fact has the same
    # response. Neither a claimed viewer nor a frontend permission is authority.
    if member.role != "player" or viewer is None:
        raise HTTPException(status_code=404, detail="Fact not found")
    fact = session.exec(
        select(CharacterFact)
        .where(
            CharacterFact.id == fact_id,
            CharacterFact.campaign_id == campaign_id,
            CharacterFact.player_character_id == viewer,
            CharacterFact.viewer_key == viewer,
            CharacterFact.status.in_(("active", "disputed")),
        )
        .with_for_update()
        .execution_options(populate_existing=True)
    ).one_or_none()
    if fact is None:
        raise HTTPException(status_code=404, detail="Fact not found")
    fact.status = "disputed"
    sync_fact_embeddings(session, fact)
    session.commit()
    return project_fact(fact, viewer, member)


class GameSessionUpdateRequest(BaseModel):
    status: SessionStatus


class GameSessionView(BaseModel):
    id: str
    campaign_id: str
    status: SessionStatus
    started_at: datetime
    ended_at: datetime | None


@router.get(
    "/campaigns/{campaign_id}/sessions",
    response_model=list[GameSessionView],
)
def list_game_sessions(
    campaign_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> list[GameSession]:
    _get_member_or_404(session, campaign_id, email)
    return session.exec(
        select(GameSession)
        .where(GameSession.campaign_id == campaign_id)
        .order_by(GameSession.started_at.desc(), GameSession.id.desc())
    ).all()


@router.post(
    "/campaigns/{campaign_id}/sessions",
    response_model=GameSessionView,
)
def create_game_session(
    campaign_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> GameSession:
    _require_dm(session, campaign_id, email)

    # Serialize the absence check with other starts in this campaign. A
    # no-key-update lock still permits foreign-key references to the campaign.
    campaign = session.exec(
        select(Campaign)
        .where(Campaign.id == campaign_id)
        .with_for_update(key_share=True)
        .execution_options(populate_existing=True)
    ).one_or_none()
    if campaign is None:
        raise HTTPException(status_code=404, detail="campaign not found")

    active = session.exec(
        select(GameSession).where(
            GameSession.campaign_id == campaign_id,
            or_(GameSession.status != "ended", GameSession.status.is_(None)),
        )
    ).first()
    if active is not None:
        raise HTTPException(
            status_code=409,
            detail="an active or paused session already exists for this campaign",
        )

    game_session = GameSession(campaign_id=campaign_id)
    session.add(game_session)
    session.commit()
    session.refresh(game_session)
    return game_session


@router.patch(
    "/campaigns/{campaign_id}/sessions/{session_id}",
    response_model=GameSessionView,
)
def update_game_session(
    campaign_id: str,
    session_id: str,
    body: GameSessionUpdateRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> GameSession:
    _require_dm(session, campaign_id, email)
    _require_pg_uuid(session, session_id, "game session not found")
    # The event writer takes this same lock. Refresh a cached ORM row after
    # waiting, so a stale pause or resume cannot overwrite a committed end.
    game_session = session.exec(
        select(GameSession)
        .where(GameSession.id == session_id, GameSession.campaign_id == campaign_id)
        .with_for_update()
        .execution_options(populate_existing=True)
    ).one_or_none()
    if game_session is None:
        raise HTTPException(status_code=404, detail="game session not found")
    if game_session.status == "ended" and body.status != "ended":
        raise HTTPException(status_code=409, detail="ended sessions cannot be reopened")

    ending = body.status == "ended" and game_session.status != "ended"
    game_session.status = body.status
    if ending and game_session.ended_at is None:
        game_session.ended_at = datetime.now(timezone.utc)
    if ending:
        from grimoire import fact_extraction

        # Off by default: the queue table exists only after its create job runs.
        if os.getenv("GRIMOIRE_FACT_EXTRACTION_ENABLED", "") == "true":
            fact_extraction.enqueue_session_facts(session, campaign_id, session_id)

    session.add(game_session)
    session.commit()
    session.refresh(game_session)
    return game_session


# --- Audience-scoped session event log --------------------------------


class SessionEventRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    kind: EventKind
    audience: AudienceKind
    audience_pc_ids: list[str] = Field(default_factory=list)
    body: dict[str, Any]
    request_id: UUID | None = None

    @field_validator("audience_pc_ids")
    @classmethod
    def valid_pc_uuids(cls, values: list[str]) -> list[str]:
        for value in values:
            UUID(value)
        return values


# The composer stops at 8,000 characters. PostgreSQL JSON cannot store a NUL.
MessageText = Annotated[str, StringConstraints(max_length=8000, pattern=r"^[^\x00]*$")]


class DmEventBody(BaseModel):
    """All that a DM may post, except a handout (see ``validate_handout_body``).

    The server writes reveals, rolls and turns itself. One of their fields in a
    wrong form would break the feed and the search of the whole table.
    """

    model_config = ConfigDict(extra="forbid")

    text: MessageText = ""
    reply_to: MessageText | None = None
    resolved: StrictBool | None = None
    speaker_key: MessageText | None = None
    entity_ids: list[UUID] = Field(default_factory=list, max_length=50)


class PlayerEventBody(BaseModel):
    """All that a player may store. The table reads other fields as DM data."""

    model_config = ConfigDict(extra="forbid")

    text: MessageText


class SessionEventView(BaseModel):
    id: str
    campaign_id: str
    session_id: str
    seq: int
    kind: EventKind
    audience: AudienceKind
    audience_pc_ids: list[str]
    author_member_id: str | None
    author_label: str | None = None
    recipient_labels: list[str] = Field(default_factory=list)
    body: dict[str, Any] | None
    created_at: datetime
    retracted_at: datetime | None

    @field_validator("created_at", "retracted_at")
    @classmethod
    def timestamps_as_utc(cls, value: datetime | None) -> datetime | None:
        if value is None:
            return None
        return value.replace(tzinfo=timezone.utc) if value.tzinfo is None else value


def _session_in_campaign(
    session: Session, campaign_id: str, session_id: str
) -> GameSession:
    _require_pg_uuid(session, session_id, "game session not found")
    row = session.get(GameSession, session_id)
    if row is None or row.campaign_id != campaign_id:
        raise HTTPException(status_code=404, detail="game session not found")
    return row


def _campaign_actor_labels(
    session: Session, campaign_id: str
) -> tuple[dict[str, str], dict[str, str]]:
    """Safe display labels for a campaign's members and PCs (2 small queries).

    DMs are labeled with ``campaign.dm_name or "DM"``; seated players use their
    in-game ``character_name``; seatless players use ``"Player"`` (never email
    or account display name).
    """
    campaign = session.get(Campaign, campaign_id)
    dm_label = (campaign.dm_name if campaign and campaign.dm_name else None) or "DM"
    pc_labels: dict[str, str] = {
        pc_id: character_name
        for pc_id, character_name in session.exec(
            select(PlayerCharacter.id, PlayerCharacter.character_name).where(
                PlayerCharacter.campaign_id == campaign_id
            )
        ).all()
    }
    author_labels: dict[str, str] = {}
    for member_id, role, pc_id in session.exec(
        select(
            CampaignMember.id,
            CampaignMember.role,
            CampaignMember.player_character_id,
        ).where(CampaignMember.campaign_id == campaign_id)
    ).all():
        if role == "dm":
            author_labels[member_id] = dm_label
        elif pc_id is not None and pc_id in pc_labels:
            author_labels[member_id] = pc_labels[pc_id]
        else:
            author_labels[member_id] = "Player"
    return author_labels, pc_labels


def _visible_handout_entities(
    session: Session, campaign_id: str, viewer: Viewer, rows
) -> dict[str, str]:
    """Entities referenced by ``rows``' handouts that ``viewer`` can already see,
    as ``{canonical id: persisted id}``. Fails closed: no viewer or no grant
    means not visible."""
    candidates = handout_entity_ids(rows)
    if not candidates:
        return {}
    # SQLite fixtures keep the persisted spelling, which may be uppercase.
    ids = sorted(candidates | {value.upper() for value in candidates})
    return {
        str(UUID(entity["id"])): entity["id"]
        for entity in _note_entities(session, campaign_id, viewer, ids)
    }


class TranscriptConsentRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    processor: str = Field(min_length=1, max_length=120)


class TranscriptStateRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    state: TranscriptState


class UtteranceAudience(BaseModel):
    model_config = ConfigDict(extra="forbid")

    kind: AudienceKind = "table"
    pc_ids: list[str] = Field(default_factory=list)

    @field_validator("pc_ids")
    @classmethod
    def valid_pc_uuids(cls, values: list[str]) -> list[str]:
        for value in values:
            UUID(value)
        return values


class UtteranceRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    speaker_member_id: str | None = None
    speaker_label: str | None = Field(default=None, max_length=80)
    started_at: AwareDatetime
    ended_at: AwareDatetime
    text: str = Field(min_length=1, max_length=4000)
    confidence: float = Field(ge=0, le=1)
    source: Literal["browser", "table", "discord"]
    audience: UtteranceAudience = Field(default_factory=UtteranceAudience)
    request_id: UUID | None = None

    @model_validator(mode="after")
    def ordered_timestamps(self) -> UtteranceRequest:
        if self.ended_at < self.started_at:
            raise ValueError("ended_at must be at or after started_at")
        return self


def _consent_view(row: TranscriptConsent, *, dm: bool = False) -> dict:
    def iso(value: datetime | None) -> str | None:
        if value is None:
            return None
        return (
            value.replace(tzinfo=timezone.utc).isoformat()
            if value.tzinfo is None
            else value.isoformat()
        )

    return {
        **({"member_id": row.member_id} if dm else {}),
        "processor": row.processor,
        "granted_at": iso(row.granted_at),
        "revoked_at": iso(row.revoked_at),
    }


def _lock_consent_member(session: Session, member: CampaignMember) -> None:
    # Serialize initial grants too: an absent consent row cannot be locked.
    # NO KEY UPDATE permits event-author FK checks while ingest holds consent
    # FOR SHARE, avoiding a member/consent lock cycle with revocation.
    locked = session.exec(
        select(CampaignMember)
        .where(CampaignMember.id == member.id)
        .with_for_update(key_share=True)
        .execution_options(populate_existing=True)
    ).one_or_none()
    if locked is None:
        raise HTTPException(404, detail="campaign not found")


def _active_consent(
    session: Session, member: CampaignMember
) -> TranscriptConsent | None:
    return session.exec(
        select(TranscriptConsent)
        .where(
            TranscriptConsent.campaign_id == member.campaign_id,
            TranscriptConsent.member_id == member.id,
            TranscriptConsent.revoked_at.is_(None),
        )
        .with_for_update()
        .execution_options(populate_existing=True)
    ).one_or_none()


@router.put(
    "/campaigns/{campaign_id}/transcript/consent",
    dependencies=[Depends(require_transcript_enabled)],
)
def grant_transcript_consent(
    campaign_id: str,
    body: TranscriptConsentRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict:
    member = _get_member_or_404(session, campaign_id, email)
    _lock_consent_member(session, member)
    row = _active_consent(session, member)
    if row is not None and row.processor == body.processor:
        result = _consent_view(row)
        session.commit()
        return result
    now = datetime.now(timezone.utc)
    if row is not None:
        row.revoked_at = now
        # Release the partial unique key before inserting the replacement.
        session.flush()
    row = TranscriptConsent(
        campaign_id=campaign_id,
        member_id=member.id,
        processor=body.processor,
        granted_at=now,
    )
    session.add(row)
    session.flush()
    result = _consent_view(row)
    session.commit()
    return result


@router.delete(
    "/campaigns/{campaign_id}/transcript/consent",
    status_code=204,
    dependencies=[Depends(require_transcript_enabled)],
)
def revoke_transcript_consent(
    campaign_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> Response:
    member = _get_member_or_404(session, campaign_id, email)
    _lock_consent_member(session, member)
    row = _active_consent(session, member)
    if row is not None:
        # UPDATE waits for ingest's FOR SHARE lock in the later ingest slice.
        row.revoked_at = datetime.now(timezone.utc)
    session.commit()
    return Response(status_code=204)


@router.get(
    "/campaigns/{campaign_id}/transcript/consent",
    dependencies=[Depends(require_transcript_enabled)],
)
def get_transcript_consent(
    campaign_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict:
    member = _get_member_or_404(session, campaign_id, email)
    query = select(TranscriptConsent).where(
        TranscriptConsent.campaign_id == campaign_id
    )
    if member.role != "dm":
        query = query.where(TranscriptConsent.member_id == member.id)
    rows = session.exec(
        query.order_by(TranscriptConsent.granted_at, TranscriptConsent.id)
    ).all()
    return {"consents": [_consent_view(row, dm=member.role == "dm") for row in rows]}


@router.get(
    "/campaigns/{campaign_id}/transcript/settings",
    dependencies=[Depends(require_transcript_enabled)],
)
def get_transcript_settings(
    campaign_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict:
    _get_member_or_404(session, campaign_id, email)
    campaign = session.get(Campaign, campaign_id)
    return {"retention_days": campaign.transcript_retention_days}


class TranscriptSettingsRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    retention_days: int = Field(strict=True, ge=1, le=365)


@router.patch(
    "/campaigns/{campaign_id}/transcript/settings",
    dependencies=[Depends(require_transcript_enabled)],
)
def set_transcript_settings(
    campaign_id: str,
    body: TranscriptSettingsRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict:
    _require_dm(session, campaign_id, email)
    campaign = session.get(Campaign, campaign_id)
    campaign.transcript_retention_days = body.retention_days
    session.commit()
    return {"retention_days": campaign.transcript_retention_days}


@router.get(
    "/campaigns/{campaign_id}/sessions/{session_id}/transcript",
    dependencies=[Depends(require_transcript_enabled)],
)
def get_transcript_state(
    campaign_id: str,
    session_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict:
    _get_member_or_404(session, campaign_id, email)
    return {
        "state": _session_in_campaign(session, campaign_id, session_id).transcript_state
    }


@router.put(
    "/campaigns/{campaign_id}/sessions/{session_id}/transcript",
    dependencies=[Depends(require_transcript_enabled)],
)
def set_transcript_state(
    campaign_id: str,
    session_id: str,
    body: TranscriptStateRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict:
    member = _get_member_or_404(session, campaign_id, email)
    _require_pg_uuid(session, session_id, "game session not found")
    row = session.exec(
        select(GameSession)
        .where(GameSession.id == session_id, GameSession.campaign_id == campaign_id)
        .with_for_update()
        .execution_options(populate_existing=True)
    ).one_or_none()
    if row is None:
        raise HTTPException(404, detail="game session not found")
    if row.status == "ended":
        raise HTTPException(409, detail="session has ended")
    previous = row.transcript_state
    if member.role != "dm":
        if body.state != "paused":
            raise HTTPException(403, detail="players may only pause transcripts")
        if previous == "off":
            raise HTTPException(409, detail="transcript is off")
    if previous != body.state:
        row.transcript_state = body.state
        session.flush()
        append_event(
            session,
            game_session=row,
            kind="system",
            audience=Audience("table", author_member_id=member.id),
            author_member_id=member.id,
            body={"transcript_state": body.state, "previous": previous},
        )
    session.commit()
    return {"state": body.state}


def _event_view(
    row: SessionEvent,
    member: CampaignMember,
    handout_entities: Collection[str] = frozenset(),
    *,
    author_labels: dict[str, str] | None = None,
    pc_labels: dict[str, str] | None = None,
) -> SessionEventView:
    """Project retractions and avoid exposing other members' administrative ids.

    A handout's ``entity_id`` reaches a non-DM only when it is in
    ``handout_entities`` (see ``_visible_handout_entities``); the default drops it.
    The ``entity_ids`` that the DM links to an event reach the DM only. The journal
    names the ones that the viewer may see.
    """
    dm = member.role == "dm"
    body = row.body if dm or row.retracted_at is None else None
    if not dm and body and ("reveals" in body or row.kind == "reveal"):
        items = [
            {
                key: value
                for key, value in item.items()
                if key not in ("text", "entity", "projection")
            }
            if item.get("grant_scope") == "name_only"
            else item
            for item in reveal_items(body)
        ]
        body = (
            {"reveals": items} if "reveals" in body else (items[0] if items else body)
        )
    if not dm and body and isinstance(body.get("speaker_key"), str):
        body = {
            **body,
            "speaker_key": speaker_ref(row.campaign_id, body["speaker_key"]),
        }
    if not dm and body and row.kind == "handout":
        body = project_handout_body(body, handout_entities)
    if not dm and body:
        body = {key: value for key, value in body.items() if key != "entity_ids"}
    visible_pcs = (
        row.audience_pc_ids
        if dm
        else [pc for pc in row.audience_pc_ids if pc == member.player_character_id]
    )
    if not dm and row.retracted_at is not None:
        author_label = None
        recipient_labels: list[str] = []
    else:
        author_label = (
            author_labels.get(row.author_member_id)
            if author_labels and row.author_member_id is not None
            else None
        )
        recipient_labels = (
            [pc_labels[pc] for pc in visible_pcs if pc in pc_labels]
            if pc_labels and row.audience == "pcs"
            else []
        )
    return SessionEventView(
        id=row.id,
        campaign_id=row.campaign_id,
        session_id=row.session_id,
        seq=row.seq,
        kind=row.kind,
        audience=row.audience,
        audience_pc_ids=visible_pcs,
        author_member_id=(
            row.author_member_id if dm or row.author_member_id == member.id else None
        ),
        author_label=author_label,
        recipient_labels=recipient_labels,
        body=body,
        created_at=row.created_at,
        retracted_at=row.retracted_at,
    )


@router.post(
    "/campaigns/{campaign_id}/sessions/{session_id}/utterances",
    response_model=SessionEventView,
    dependencies=[Depends(require_transcript_enabled)],
)
def ingest_utterance(
    campaign_id: str,
    session_id: str,
    body: UtteranceRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> SessionEventView:
    member = _get_member_or_404(session, campaign_id, email)
    _require_pg_uuid(session, session_id, "game session not found")
    # State transitions and all event writers take this lock first. Refresh it
    # before checking state so an identity-map cache cannot bypass a pause.
    game_session = session.exec(
        select(GameSession)
        .where(GameSession.id == session_id, GameSession.campaign_id == campaign_id)
        .with_for_update()
        .execution_options(populate_existing=True)
    ).one_or_none()
    if game_session is None:
        raise HTTPException(404, detail="game session not found")
    if game_session.status == "ended":
        raise HTTPException(409, detail="session has ended")
    if game_session.transcript_state != "on":
        raise HTTPException(
            409, detail=f"transcript is {game_session.transcript_state}"
        )

    speaker = body.speaker_member_id
    if body.source == "browser":
        if speaker is not None and speaker != member.id:
            raise HTTPException(403, detail="browser speaker must be the caller")
        speaker = member.id
    else:
        _require_dm(session, campaign_id, email)
        if speaker is None:
            if body.source != "table" or not body.speaker_label:
                raise HTTPException(422, detail="table speaker requires a label")
        else:
            # The wire contract is str, while PostgreSQL stores UUIDs. Reject a
            # malformed attribution before it can become a database cast error.
            try:
                UUID(speaker)
            except ValueError as exc:
                raise HTTPException(
                    403, detail="speaker must belong to this campaign"
                ) from exc
            speaker = session.exec(
                select(CampaignMember.id).where(
                    CampaignMember.id == speaker,
                    CampaignMember.campaign_id == campaign_id,
                )
            ).one_or_none()
            if speaker is None:
                raise HTTPException(403, detail="speaker must belong to this campaign")
    if body.audience.kind == "pcs":
        _require_dm(session, campaign_id, email)

    speakers = (
        {speaker}
        if speaker is not None
        else set(
            session.exec(
                select(CampaignMember.id).where(
                    CampaignMember.campaign_id == campaign_id
                )
            ).all()
        )
    )
    # FOR SHARE conflicts with revocation's UPDATE. These locks stay held until
    # the event commits, so consent cannot be revoked between this check and
    # append_event. Never lock consent before the authoritative session row.
    consents = session.exec(
        select(TranscriptConsent)
        .where(
            TranscriptConsent.campaign_id == campaign_id,
            TranscriptConsent.member_id.in_(speakers),
            TranscriptConsent.revoked_at.is_(None),
        )
        .order_by(TranscriptConsent.id)
        .with_for_update(read=True)
        .execution_options(populate_existing=True)
    ).all()
    if {row.member_id for row in consents} != speakers:
        raise HTTPException(403, detail="active transcript consent required")

    try:
        row = append_event(
            session,
            game_session=game_session,
            kind="utterance",
            audience=Audience(
                body.audience.kind,
                frozenset(body.audience.pc_ids),
                author_member_id=speaker,
            ),
            author_member_id=speaker,
            body={
                "text": body.text,
                "started_at": body.started_at.isoformat(),
                "ended_at": body.ended_at.isoformat(),
                "source": body.source,
                "confidence": body.confidence,
                **(
                    {"speaker_label": body.speaker_label}
                    if body.speaker_label is not None
                    else {}
                ),
            },
            request_id=body.request_id,
        )
    except (SessionEndedError, EventRequestConflictError) as exc:
        raise HTTPException(409, detail=str(exc)) from exc
    except (InvalidEventAudienceError, ValueError) as exc:
        raise HTTPException(422, detail=str(exc)) from exc
    session.commit()
    session.refresh(row)
    author_labels, pc_labels = _campaign_actor_labels(session, campaign_id)
    return _event_view(row, member, author_labels=author_labels, pc_labels=pc_labels)


class RollRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    formula: str
    label: str | None = None
    visibility: Literal["table", "dm", "self"] | None = None
    request_id: UUID | None = None

    @field_validator("label")
    @classmethod
    def validate_label(cls, value: str | None) -> str | None:
        if value is None:
            return None
        value = value.strip()
        if len(value) > 200:
            raise ValueError("label must be at most 200 characters")
        return value


def _require_roll_scope(
    campaign_id: str,
    session_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> None:
    """Authorize membership and session scope before roll body validation.

    Runs as a route dependency so nonmembers receive 404 before FastAPI
    validates the RollRequest body schema.
    """
    _get_member_or_404(session, campaign_id, email)
    _session_in_campaign(session, campaign_id, session_id)


def _require_journal_campaign_scope(
    campaign_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> None:
    _validate_reveal_id(campaign_id, "campaign not found")
    _get_member_or_404(session, campaign_id, email)


def _require_journal_session_scope(
    campaign_id: str,
    session_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> None:
    _require_journal_campaign_scope(campaign_id, email, session)
    _validate_reveal_id(session_id, "game session not found")
    _session_in_campaign(session, campaign_id, session_id)


def _journal_context(session, campaign_id, viewer, member, events, view):
    rows = visible_rows(viewer, member, events, view)
    candidates = narration_entity_ids(rows) | handout_entity_ids(rows)
    entities = {}
    if candidates:
        for entity, grant in session.exec(
            visible_entities_query(campaign_id, viewer).where(
                Entity.id.in_(candidates | {value.upper() for value in candidates})
            )
        ).all():
            projection = project_entity(
                entity, None, grant, viewer, context="relationship"
            )
            if projection is not None:
                entities[str(UUID(entity.id))] = {
                    key: projection[key] for key in ("id", "name", "entity_type")
                }
    # Only pairs referenced by reveal rows are needed for silent revocation.
    reveal_ids = set()
    for row in rows:
        if row.kind != "reveal":
            continue
        bodies = row.body.get("reveals", [row.body])
        if isinstance(bodies, list):
            for body in bodies:
                if isinstance(body, dict) and isinstance(body.get("entity_id"), str):
                    try:
                        reveal_ids.add(str(UUID(body["entity_id"])))
                    except ValueError:
                        continue
    grants = set()
    if reveal_ids:
        query = select(
            KnowledgeGrant.player_character_id, KnowledgeGrant.entity_id
        ).where(
            KnowledgeGrant.campaign_id == campaign_id,
            KnowledgeGrant.entity_id.in_(
                reveal_ids | {value.upper() for value in reveal_ids}
            ),
        )
        if viewer != "dm":
            query = query.where(KnowledgeGrant.player_character_id == viewer)
        grants = set(session.exec(query).all())
    return grants, entities


# Bound on audience-visible events folded into one session journal. A single
# long-running session must not make a journal read materialize unbounded
# rows, so reads stop at the earliest budgeted events per session and say so
# via Journal.truncated instead of silently folding a truncated stream.
JOURNAL_EVENTS_PER_SESSION = 500


def _journal_events(session, campaign_id, session_ids, viewer, member, view):
    """Load at most JOURNAL_EVENTS_PER_SESSION projected events per session.

    The budget counts only rows the journal can project: retracted rows and,
    for the party view, non-table rows are excluded before ranking so they
    never consume it.

    Returns (events, truncated_by_session): events holds the earliest
    budgeted rows per session in (session_id, seq, id) order, and the map
    flags the sessions whose visible stream exceeded the budget. The probe
    row per session is read but never folded, so overflow is explicit.
    """
    if not session_ids:
        return [], {}
    projected = [
        SessionEvent.campaign_id == campaign_id,
        SessionEvent.session_id.in_(session_ids),
        SessionEvent.retracted_at.is_(None),
        audience_predicate(SessionEvent, viewer, member),
    ]
    if view == "party":
        projected.append(SessionEvent.audience == "table")
    ranked = (
        select(
            SessionEvent.id,
            func.row_number()
            .over(
                partition_by=SessionEvent.session_id,
                order_by=[SessionEvent.seq, SessionEvent.id],
            )
            .label("rn"),
        )
        .where(*projected)
        .subquery("journal_ranked")
    )
    # Belt and braces: the per-session rn filter already caps rows at
    # len(session_ids) * (budget + 1), so this outer LIMIT never engages.
    # It keeps an explicit LIMIT in the journal event SQL even if the
    # window predicate is ever altered.
    outer_limit = len(session_ids) * (JOURNAL_EVENTS_PER_SESSION + 1) + 1
    rows = session.exec(
        select(SessionEvent)
        .where(
            SessionEvent.id.in_(
                select(ranked.c.id).where(ranked.c.rn <= JOURNAL_EVENTS_PER_SESSION + 1)
            )
        )
        .order_by(SessionEvent.session_id, SessionEvent.seq, SessionEvent.id)
        .limit(outer_limit)
    ).all()
    events: list[SessionEvent] = []
    counts: dict[str, int] = {}
    for row in rows:
        counts[row.session_id] = counts.get(row.session_id, 0) + 1
        if counts[row.session_id] <= JOURNAL_EVENTS_PER_SESSION:
            events.append(row)
    truncated = {
        session_id: counts.get(session_id, 0) > JOURNAL_EVENTS_PER_SESSION
        for session_id in session_ids
    }
    return events, truncated


@router.get(
    "/campaigns/{campaign_id}/sessions/{session_id}/journal",
    response_model=Journal,
    dependencies=[
        Depends(_require_journal_session_scope),
    ],
)
def get_session_journal(
    campaign_id: str,
    session_id: str,
    view: Literal["mine", "party"] = "mine",
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> Journal:
    member = _get_member_or_404(session, campaign_id, email)
    viewer = _viewer_for_member(session, campaign_id, member)
    events, truncated = _journal_events(
        session, campaign_id, [session_id], viewer, member, view
    )
    grants, entities = _journal_context(
        session, campaign_id, viewer, member, events, view
    )
    author_labels, pc_labels = _campaign_actor_labels(session, campaign_id)
    result = journal(
        viewer,
        member,
        events,
        current_grants=grants,
        visible_entities=entities,
        view=view,
        author_labels=author_labels,
        pc_labels=pc_labels,
    )
    result.truncated = truncated.get(session_id, False)
    return result


class SessionJournalView(BaseModel):
    session_id: str
    started_at: datetime
    journal: Journal


class CampaignJournalView(BaseModel):
    sessions: list[SessionJournalView]
    next_cursor: str | None


def _journal_cursor(row: GameSession) -> str:
    timestamp = row.started_at
    if timestamp.tzinfo is None:
        timestamp = timestamp.replace(tzinfo=timezone.utc)
    value = json.dumps([timestamp.isoformat(), row.id]).encode()
    return base64.urlsafe_b64encode(value).decode()


def _read_journal_cursor(cursor: str) -> tuple[datetime, str]:
    try:
        timestamp, session_id = json.loads(
            base64.b64decode(cursor, altchars=b"-_", validate=True)
        )
        if not isinstance(timestamp, str) or not isinstance(session_id, str):
            raise TypeError("invalid journal cursor")
        timestamp = datetime.fromisoformat(timestamp)
        if timestamp.tzinfo is None or session_id.casefold() != str(UUID(session_id)):
            raise ValueError("invalid journal cursor")
        return timestamp, session_id
    except (ValueError, TypeError, binascii.Error, UnicodeError) as exc:
        raise HTTPException(422, detail="invalid journal cursor") from exc


@router.get(
    "/campaigns/{campaign_id}/journal",
    response_model=CampaignJournalView,
    dependencies=[
        Depends(_require_journal_campaign_scope),
    ],
)
def get_campaign_journal(
    campaign_id: str,
    view: Literal["mine", "party"] = "mine",
    limit: int = Query(default=10, ge=1, le=50),
    cursor: str | None = Query(default=None, max_length=256),
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> CampaignJournalView:
    member = _get_member_or_404(session, campaign_id, email)
    viewer = _viewer_for_member(session, campaign_id, member)
    query = select(GameSession).where(GameSession.campaign_id == campaign_id)
    if cursor is not None:
        timestamp, session_id = _read_journal_cursor(cursor)
        query = query.where(
            or_(
                GameSession.started_at < timestamp,
                (GameSession.started_at == timestamp) & (GameSession.id < session_id),
            )
        )
    sessions = session.exec(
        query.order_by(GameSession.started_at.desc(), GameSession.id.desc()).limit(
            limit + 1
        )
    ).all()
    page = sessions[:limit]
    events, truncated = (
        _journal_events(
            session, campaign_id, [row.id for row in page], viewer, member, view
        )
        if page
        else ([], {})
    )
    grants, entities = _journal_context(
        session, campaign_id, viewer, member, events, view
    )
    author_labels, pc_labels = _campaign_actor_labels(session, campaign_id)
    by_session = {row.id: [] for row in page}
    for event in events:
        by_session[event.session_id].append(event)
    views = []
    for row in page:
        entry = journal(
            viewer,
            member,
            by_session[row.id],
            current_grants=grants,
            visible_entities=entities,
            view=view,
            author_labels=author_labels,
            pc_labels=pc_labels,
        )
        entry.truncated = truncated.get(row.id, False)
        views.append(
            SessionJournalView(
                session_id=row.id,
                started_at=row.started_at.replace(tzinfo=timezone.utc)
                if row.started_at.tzinfo is None
                else row.started_at,
                journal=entry,
            )
        )
    return CampaignJournalView(
        sessions=views,
        next_cursor=_journal_cursor(page[-1]) if len(sessions) > limit else None,
    )


@router.post(
    "/campaigns/{campaign_id}/sessions/{session_id}/rolls",
    response_model=SessionEventView,
    dependencies=[Depends(_require_roll_scope)],
)
def create_roll(
    campaign_id: str,
    session_id: str,
    body: RollRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
    rng: DiceRng = Depends(get_dice_rng),
) -> SessionEventView:
    member = _get_member_or_404(session, campaign_id, email)
    game_session = _session_in_campaign(session, campaign_id, session_id)
    visibility = body.visibility or ("dm" if member.role == "dm" else "table")
    if (
        member.role != "dm"
        and member.player_character_id is None
        and visibility != "table"
    ):
        raise HTTPException(
            status_code=422, detail="players without a character may roll only table"
        )
    if visibility == "table":
        audience = Audience("table")
    elif visibility == "dm" or member.role == "dm":
        audience = Audience("dm", author_member_id=member.id)
    else:
        audience = Audience(
            "pcs", frozenset({member.player_character_id}), author_member_id=member.id
        )
    try:
        result = roll(body.formula, rng)
    except DiceFormulaError as exc:
        raise HTTPException(status_code=400, detail=f"invalid formula: {exc}") from exc
    try:
        row = append_event(
            session,
            game_session=game_session,
            kind="roll",
            audience=audience,
            author_member_id=member.id,
            body={**result, "label": body.label, "visibility": visibility},
            request_id=body.request_id,
            request_keys=("formula", "label", "visibility"),
        )
    except (SessionEndedError, EventRequestConflictError) as exc:
        raise HTTPException(status_code=409, detail=str(exc)) from exc
    session.commit()
    session.refresh(row)
    author_labels, pc_labels = _campaign_actor_labels(session, campaign_id)
    return _event_view(row, member, author_labels=author_labels, pc_labels=pc_labels)


@router.post(
    "/campaigns/{campaign_id}/sessions/{session_id}/events",
    response_model=SessionEventView,
)
def create_session_event(
    campaign_id: str,
    session_id: str,
    body: SessionEventRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> SessionEventView:
    member = _get_member_or_404(session, campaign_id, email)
    game_session = _session_in_campaign(session, campaign_id, session_id)
    if body.kind == "utterance":
        raise HTTPException(status_code=403, detail="utterances require ingest")
    if body.kind == "roll":
        raise HTTPException(
            status_code=403, detail="rolls require the server-side roller"
        )
    if member.role != "dm" and (
        body.kind != "action" or body.audience not in ("dm", "table")
    ):
        raise HTTPException(status_code=403, detail="player action required")
    if body.kind != "handout":
        shape = DmEventBody if member.role == "dm" else PlayerEventBody
        try:
            shape.model_validate(body.body)
        except ValidationError as exc:
            raise HTTPException(
                status_code=422, detail="a message is text of at most 8000 characters"
            ) from exc
    if body.kind == "narration" and "speaker_key" in body.body:
        body.body = {
            **body.body,
            "speaker_key": validate_speaker_key(
                session, campaign_id, body.body["speaker_key"]
            ),
        }
    event_body = body.body
    try:
        if body.kind == "handout":
            event_body = validate_handout_body(session, campaign_id, body.body)
        audience = Audience(
            body.audience,
            frozenset(body.audience_pc_ids),
            author_member_id=member.id,
        )
        row = append_event(
            session,
            game_session=game_session,
            kind=body.kind,
            audience=audience,
            author_member_id=member.id,
            body=event_body,
            request_id=body.request_id,
        )
    except (SessionEndedError, EventRequestConflictError) as exc:
        raise HTTPException(status_code=409, detail=str(exc)) from exc
    except (InvalidEventAudienceError, ValueError) as exc:
        raise HTTPException(status_code=422, detail=str(exc)) from exc
    session.commit()
    session.refresh(row)
    author_labels, pc_labels = _campaign_actor_labels(session, campaign_id)
    return _event_view(row, member, author_labels=author_labels, pc_labels=pc_labels)


@router.get(
    "/campaigns/{campaign_id}/sessions/{session_id}/events",
    response_model=list[SessionEventView],
)
def list_session_events(
    campaign_id: str,
    session_id: str,
    after: int = Query(default=0, ge=0),
    limit: int = Query(default=100, ge=1, le=500),
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> list[SessionEventView]:
    member = _get_member_or_404(session, campaign_id, email)
    _session_in_campaign(session, campaign_id, session_id)
    viewer = _viewer_for_member(session, campaign_id, member)
    rows = session.exec(
        select(SessionEvent)
        .where(
            SessionEvent.campaign_id == campaign_id,
            SessionEvent.session_id == session_id,
            SessionEvent.seq > after,
            audience_predicate(SessionEvent, viewer, member),
        )
        .order_by(SessionEvent.seq)
        .limit(limit)
    ).all()
    visible = (
        {}
        if viewer == "dm"
        else _visible_handout_entities(session, campaign_id, viewer, rows)
    )
    author_labels, pc_labels = _campaign_actor_labels(session, campaign_id)
    return [
        _event_view(
            row,
            member,
            visible,
            author_labels=author_labels,
            pc_labels=pc_labels,
        )
        for row in rows
    ]


def _require_handout_dm(
    campaign_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> CampaignMember:
    """404 non-members and 403 players before the image bytes are inspected.

    FastAPI reads the whole form before this check, so the route limits it.
    """
    return _require_dm(session, campaign_id, email)


class HandoutUploadView(BaseModel):
    key: str
    content_type: str
    size: int


@router.post(
    "/campaigns/{campaign_id}/handouts/uploads",
    response_model=HandoutUploadView,
    status_code=201,
    dependencies=[Depends(_require_handout_dm)],
    # The image and its multipart frame, in place of the limit for JSON bodies.
    max_body_size=MAX_UPLOAD_BYTES + 64 * 1024,
)
def upload_handout_image(
    campaign_id: str,
    file: UploadFile = File(...),
    session: Session = Depends(get_session),
) -> HandoutUploadView:
    """Store a DM-uploaded handout image under the campaign's handout prefix.

    The content type is sniffed from magic bytes; the client's declared type and
    filename are ignored. Reads at most MAX_UPLOAD_BYTES + 1 bytes so an oversize
    upload is detected without buffering the rest. The returned ``key`` is what a
    handout body's ``image`` references; it is never fetched by key directly.
    """
    data = file.file.read(MAX_UPLOAD_BYTES + 1)
    if len(data) > MAX_UPLOAD_BYTES:
        raise HTTPException(status_code=413, detail="handout image too large")
    sniffed = sniff_image(data)
    if sniffed is None:
        raise HTTPException(status_code=415, detail="unsupported image type")
    content_type, ext = sniffed
    key = new_upload_key(campaign_id, ext)

    # The store can take seconds: give the database connection back first.
    session.rollback()
    try:
        images.storage().put_object(
            Bucket=handout_bucket(), Key=key, Body=data, ContentType=content_type
        )
    except Exception as exc:  # noqa: BLE001 - storage failure is not a client error
        logger.warning("handout upload failed for %s: %s", key, exc)
        raise HTTPException(status_code=502, detail="handout storage failed") from exc
    return HandoutUploadView(key=key, content_type=content_type, size=len(data))


@router.get(
    "/campaigns/{campaign_id}/sessions/{session_id}/events/{event_id}/image",
)
def get_handout_image(
    campaign_id: str,
    session_id: str,
    event_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> StreamingResponse:
    """Stream a handout's image to the members its audience reaches.

    Missing, wrong-kind, non-recipient and (for players) retracted handouts all
    answer the same 404, so the route never confirms an event or image exists.
    Chunk images re-check the book's copyright at serve time and fail closed.
    """
    member = _get_member_or_404(session, campaign_id, email)
    not_found = HTTPException(status_code=404, detail="handout image not found")
    try:
        UUID(event_id)
    except ValueError:
        raise not_found from None
    _session_in_campaign(session, campaign_id, session_id)
    viewer = _viewer_for_member(session, campaign_id, member)
    row = session.exec(
        select(SessionEvent).where(
            SessionEvent.id == event_id,
            SessionEvent.session_id == session_id,
            SessionEvent.campaign_id == campaign_id,
            SessionEvent.kind == "handout",
            audience_predicate(SessionEvent, viewer, member),
        )
    ).first()
    if row is None or (member.role != "dm" and row.retracted_at is not None):
        raise not_found
    image = (row.body or {}).get("image")
    if not isinstance(image, dict):
        raise not_found
    if image.get("source") == "chunk":
        chunk = image_chunk(session, str(image.get("chunk_id")))
        key = images.corpus_key(chunk.image_ref) if chunk else None
        if key is None:
            raise not_found
        bucket = handout_bucket()
    elif image.get("source") == "upload" and valid_upload_key(
        campaign_id, image.get("key")
    ):
        bucket, key = handout_bucket(), image["key"]
    else:
        raise not_found
    return _stream_s3_image(
        session,
        bucket,
        key,
        detail="handout image not found",
        headers={
            "Cache-Control": "private, no-store",
            "X-Content-Type-Options": "nosniff",
        },
    )


# --- Initiative order --------------------------------------------------


def _initiative_row(
    session: Session, session_id: str, *, lock: bool = False
) -> SessionInitiative | None:
    query = select(SessionInitiative).where(SessionInitiative.session_id == session_id)
    if lock:
        query = query.with_for_update().execution_options(populate_existing=True)
    return session.exec(query).one_or_none()


def _initiative_caller_view(
    row: SessionInitiative | None, member: CampaignMember
) -> dict[str, Any]:
    if row is None:
        return initiative_logic.empty_view()
    if member.role == "dm":
        return initiative_logic.dm_view(row)
    return initiative_logic.player_view(
        row,
        str(member.player_character_id)
        if member.player_character_id is not None
        else None,
    )


def _append_turn_event(
    session: Session,
    game_session: GameSession,
    member: CampaignMember,
    body: dict[str, Any],
) -> None:
    """Persist the player projection only; the DM view never enters an event."""
    try:
        append_event(
            session,
            game_session=game_session,
            kind="turn",
            audience=Audience("table", frozenset(), author_member_id=member.id),
            author_member_id=member.id,
            body=body,
        )
    except SessionEndedError as exc:
        session.rollback()
        raise HTTPException(status_code=409, detail=str(exc)) from exc


@router.get(
    "/campaigns/{campaign_id}/sessions/{session_id}/initiative",
)
def get_initiative(
    campaign_id: str,
    session_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict[str, Any]:
    member = _get_member_or_404(session, campaign_id, email)
    _session_in_campaign(session, campaign_id, session_id)
    return _initiative_caller_view(_initiative_row(session, session_id), member)


@router.put(
    "/campaigns/{campaign_id}/sessions/{session_id}/initiative",
)
def put_initiative(
    campaign_id: str,
    session_id: str,
    body: initiative_logic.InitiativeSetRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict[str, Any]:
    member = _require_dm(session, campaign_id, email)
    game_session = _session_in_campaign(session, campaign_id, session_id)
    pc_ids = {
        entry.player_character_id
        for entry in body.entries
        if entry.player_character_id is not None
    }
    if pc_ids:
        known = {
            UUID(pc)
            for pc in session.exec(
                select(PlayerCharacter.id).where(
                    PlayerCharacter.campaign_id == campaign_id
                )
            ).all()
        }
        if not pc_ids <= known:
            raise HTTPException(
                status_code=422,
                detail="initiative characters must belong to this campaign",
            )
    row = _initiative_row(session, session_id, lock=True)
    if row is None:
        row = SessionInitiative(session_id=session_id, campaign_id=campaign_id)
        session.add(row)
    row.entries = initiative_logic.stored_entries(body.entries)
    row.hidden_display = body.hidden_display
    row.active_index = body.active_index
    row.round = body.round
    row.updated_at = datetime.now(timezone.utc)
    try:
        session.flush()
    except IntegrityError as exc:
        session.rollback()
        raise HTTPException(
            status_code=409, detail="initiative was changed concurrently"
        ) from exc
    _append_turn_event(
        session,
        game_session,
        member,
        {**initiative_logic.player_view(row), "action": "set"},
    )
    session.commit()
    session.refresh(row)
    return initiative_logic.dm_view(row)


@router.post(
    "/campaigns/{campaign_id}/sessions/{session_id}/initiative/advance",
)
def advance_initiative(
    campaign_id: str,
    session_id: str,
    body: initiative_logic.InitiativeAdvanceRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict[str, Any]:
    member = _require_dm(session, campaign_id, email)
    game_session = _session_in_campaign(session, campaign_id, session_id)
    row = _initiative_row(session, session_id, lock=True)
    if row is None or not row.entries:
        raise HTTPException(status_code=409, detail="initiative order is empty")
    if body.is_stale(row) or not initiative_logic.advance(row, body.direction):
        return initiative_logic.dm_view(row)
    row.updated_at = datetime.now(timezone.utc)
    session.flush()
    _append_turn_event(
        session,
        game_session,
        member,
        {**initiative_logic.player_view(row), "action": body.direction},
    )
    session.commit()
    session.refresh(row)
    return initiative_logic.dm_view(row)


@router.delete(
    "/campaigns/{campaign_id}/sessions/{session_id}/initiative",
)
def end_initiative(
    campaign_id: str,
    session_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> dict[str, Any]:
    member = _require_dm(session, campaign_id, email)
    game_session = _session_in_campaign(session, campaign_id, session_id)
    row = _initiative_row(session, session_id, lock=True)
    if row is None:
        raise HTTPException(status_code=404, detail="initiative not found")
    session.delete(row)
    session.flush()
    _append_turn_event(
        session,
        game_session,
        member,
        {**initiative_logic.empty_view(), "action": "end"},
    )
    session.commit()
    return initiative_logic.empty_view()


# --- Registered-user lobby and accepted invitations --------------------


class LobbyUserView(BaseModel):
    id: str
    email: str
    display_name: str | None


class LobbyCampaignView(CampaignView):
    role: MemberRole
    is_owner: bool
    player_character_id: str | None
    character_name: str | None


class InvitationView(BaseModel):
    invitee_email: str
    id: str
    campaign_id: str
    campaign_name: str
    status: str


class LobbyView(BaseModel):
    can_administer_accounts: bool
    # Feedback awaiting triage. Zero for everyone but an operator.
    new_feedback_count: int = 0
    invitation_enrollment_enabled: bool = False
    can_create_game: bool = True
    user: LobbyUserView
    campaigns: list[LobbyCampaignView]
    invitations: list[InvitationView]


def _registered_user(session: Session, email: str) -> AppUser:
    user = _request_user(session, email)
    if user is None or user.issuer is None:
        raise HTTPException(403, detail="sign in to register with Grimoire first")
    return user


def _invitation_view(
    session: Session, invitation: CampaignInvitation
) -> InvitationView:
    campaign = _get_campaign_or_404(session, invitation.campaign_id)
    return InvitationView(
        invitee_email=session.get(AppUser, invitation.invitee_id).email,
        id=invitation.id,
        campaign_id=campaign.id,
        campaign_name=campaign.name,
        status=invitation.status,
    )


@router.get("/lobby", response_model=LobbyView)
def get_lobby(
    principal: Principal = Depends(get_authenticated_identity),
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> LobbyView:
    user = _registered_user(session, email)
    memberships = session.exec(
        select(CampaignMember).where(
            CampaignMember.app_user_id == user.id,
        )
    ).all()
    campaigns = []
    for member in memberships:
        campaign = _get_campaign_or_404(session, member.campaign_id)
        campaigns.append(
            LobbyCampaignView(
                id=campaign.id,
                name=campaign.name,
                dm_name=campaign.dm_name,
                created_at=campaign.created_at,
                notes_dm_readable_default=campaign.notes_dm_readable_default,
                role=member.role,
                is_owner=campaign.owner_app_user_id == user.id,
                player_character_id=member.player_character_id,
                character_name=_member_character_name(session, member),
            )
        )
    invitations = session.exec(
        select(CampaignInvitation)
        .where(
            CampaignInvitation.invitee_id == user.id,
            CampaignInvitation.status == "pending",
        )
        .order_by(CampaignInvitation.created_at)
    ).all()
    from grimoire.feedback import new_feedback_count

    operator = is_operator(principal)
    return LobbyView(
        can_create_game=can_create_game(session, principal),
        invitation_enrollment_enabled=enrollment_enabled(),
        can_administer_accounts=operator,
        new_feedback_count=new_feedback_count(session) if operator else 0,
        user=LobbyUserView(
            id=user.id, email=user.email, display_name=user.display_name
        ),
        campaigns=campaigns,
        invitations=[_invitation_view(session, row) for row in invitations],
    )


class InviteRequest(BaseModel):
    model_config = ConfigDict(extra="forbid", str_strip_whitespace=True)
    email: str = Field(min_length=3, max_length=320)


@router.post("/campaigns/{campaign_id}/invitations", response_model=InvitationView)
def invite_registered_player(
    campaign_id: str,
    body: InviteRequest,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> InvitationView:
    owner = _require_owner(session, campaign_id, email)
    # Serialize invitations and membership changes for this campaign.
    session.exec(
        select(Campaign).where(Campaign.id == campaign_id).with_for_update()
    ).one()
    recipient = find_registered_user(session, body.email)
    if recipient is None:
        raise HTTPException(
            404, detail="no registered player with that email or username"
        )
    existing = session.exec(
        select(CampaignMember).where(
            CampaignMember.campaign_id == campaign_id,
            CampaignMember.app_user_id == recipient.id,
        )
    ).first()
    if existing is not None:
        raise HTTPException(409, detail="player is already a campaign member")
    invitation = session.exec(
        select(CampaignInvitation)
        .where(
            CampaignInvitation.campaign_id == campaign_id,
            CampaignInvitation.invitee_id == recipient.id,
        )
        .with_for_update()
    ).first()
    if invitation is None:
        invitation = CampaignInvitation(
            campaign_id=campaign_id, invitee_id=recipient.id, invited_by_id=owner.id
        )
    elif invitation.status != "pending":
        # A fresh ID prevents an old accept request from consuming a new invite.
        session.delete(invitation)
        session.flush()
        invitation = CampaignInvitation(
            campaign_id=campaign_id, invitee_id=recipient.id, invited_by_id=owner.id
        )
    session.add(invitation)
    session.commit()
    session.refresh(invitation)
    return _invitation_view(session, invitation)


@router.get("/campaigns/{campaign_id}/invitations", response_model=list[InvitationView])
def list_sent_invitations(
    campaign_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> list[InvitationView]:
    _require_owner(session, campaign_id, email)
    rows = session.exec(
        select(CampaignInvitation).where(
            CampaignInvitation.campaign_id == campaign_id,
            CampaignInvitation.status == "pending",
        )
    ).all()
    return [_invitation_view(session, row) for row in rows]


@router.delete("/campaigns/{campaign_id}/invitations/{invitation_id}", status_code=204)
def cancel_invitation(
    campaign_id: str,
    invitation_id: str,
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> None:
    _require_owner(session, campaign_id, email)
    _require_pg_uuid(session, invitation_id, "invitation not found")
    row = session.exec(
        select(CampaignInvitation)
        .where(
            CampaignInvitation.id == invitation_id,
            CampaignInvitation.campaign_id == campaign_id,
        )
        .with_for_update()
    ).first()
    if row is None:
        raise HTTPException(404, detail="invitation not found")
    if row.status != "pending":
        raise HTTPException(409, detail="invitation is no longer pending")
    row.status = "revoked"
    session.add(row)
    session.commit()


@router.post("/invitations/{invitation_id}/{decision}", response_model=InvitationView)
def decide_invitation(
    invitation_id: str,
    decision: Literal["accept", "decline"],
    email: str = Depends(get_authenticated_email),
    session: Session = Depends(get_session),
) -> InvitationView:
    user = _registered_user(session, email)
    _require_pg_uuid(session, invitation_id, "invitation not found")
    row = session.exec(
        select(CampaignInvitation)
        .where(
            CampaignInvitation.id == invitation_id,
            CampaignInvitation.invitee_id == user.id,
        )
        .with_for_update()
    ).first()
    if row is None:
        raise HTTPException(404, detail="invitation not found")
    if row.status != "pending":
        raise HTTPException(409, detail="invitation is no longer pending")
    if decision == "accept":
        existing = session.exec(
            select(CampaignMember).where(
                CampaignMember.campaign_id == row.campaign_id,
                CampaignMember.app_user_id == user.id,
            )
        ).first()
        if existing is not None:
            raise HTTPException(409, detail="already a campaign member")
        session.add(
            CampaignMember(
                campaign_id=row.campaign_id, app_user_id=user.id, role="player"
            )
        )
        row.status = "accepted"
    else:
        row.status = "declined"
    session.add(row)
    session.commit()
    return _invitation_view(session, row)


# Specific public-capability endpoints stay behind their own default-off gate.
router.include_router(join_links_router)
