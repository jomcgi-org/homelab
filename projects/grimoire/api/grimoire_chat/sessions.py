"""Server-side session lifecycle for grimoire chat.

Ported from the hub's ``grimoire_chat/sessions.py``. A session belongs to one
campaign and one Grimoire account, and only that account can load it. The
hub's anonymous forensics (salted IP and user-agent hashes, the Turnstile
outcome) and the fork seeding helpers are gone. The session row is the single
authority for every budget. The client holds only the opaque session id; it
never sends conversation history, and the server ignores any client-supplied
history entirely. This module owns create, load, TTL expiry, message append,
and counter increment. All budget *decisions* live in ``limits.py``; this
module performs the IO and the state transitions.
"""

from __future__ import annotations

import json
import logging
import secrets
from collections.abc import Awaitable, Callable
from datetime import datetime, timedelta, timezone

from sqlmodel import Session, select

from grimoire.clock import utc_now
from grimoire_chat import limits
from grimoire_chat.models import ChatMessage, ChatSession

logger = logging.getLogger(__name__)


def _as_utc(dt: datetime | None) -> datetime | None:
    """Normalise a possibly naive timestamp (SQLite round-trips lose tzinfo)."""
    if dt is None:
        return None
    if dt.tzinfo is None:
        return dt.replace(tzinfo=timezone.utc)
    return dt


def create_session(db: Session, *, campaign_id: str, app_user_id: str) -> ChatSession:
    """Open a server-side session row for an authorized campaign member.

    The router has already verified the caller's identity and membership. The
    opaque id is generated server-side from a CSPRNG, so the client cannot
    forge or guess one.
    """
    session = ChatSession(
        id=secrets.token_urlsafe(32),
        campaign_id=campaign_id,
        app_user_id=app_user_id,
        status="active",
    )
    db.add(session)
    db.commit()
    db.refresh(session)
    return session


def _is_expired(session: ChatSession, now: datetime) -> bool:
    last_seen = _as_utc(session.last_seen_at) or now
    return now - last_seen > timedelta(seconds=limits.SESSION_TTL_SECONDS)


def load_active_session(
    db: Session, session_id: str | None, app_user_id: str
) -> ChatSession | None:
    """Load a session by id iff it exists, belongs to ``app_user_id``, is
    active, and is within TTL.

    A session past its TTL is flipped to ``expired`` and returned as None so a
    stale id cannot be reused. Returns None for a missing, foreign or
    non-active row, never leaking which case it was.
    """
    if not session_id:
        return None
    session = db.exec(
        select(ChatSession).where(
            ChatSession.id == session_id,
            ChatSession.app_user_id == app_user_id,
        )
    ).one_or_none()
    if session is None or session.status != "active":
        return None
    if _is_expired(session, utc_now()):
        session.status = "expired"
        db.add(session)
        db.commit()
        return None
    return session


def append_message(
    db: Session,
    session: ChatSession,
    *,
    history_scope: str,
    role: str,
    content: str,
    tokens: int = 0,
    touched: list | None = None,
    note: dict | None = None,
) -> ChatMessage:
    """Persist a single transcript message under the session.

    ``touched`` is the assistant turn's grounding (a [{id, title}, ...] list of
    the corpus passages/entities it touched); it defaults to empty for user
    turns. Stored so the transcript can render the same grounding chips as the
    live turn.

    ``note`` holds facts about an answer: the id of its ``question``, and
    ``finished``, which is False when the endpoint cut the answer. They are kept
    next to the grants in the first entry of ``touched``.
    """
    message = ChatMessage(
        session_id=session.id,
        role=role,
        content=content,
        tokens=tokens,
        touched=[{"history_scope": history_scope, **(note or {})}, *(touched or [])],
    )
    db.add(message)
    db.commit()
    db.refresh(message)
    return message


def record_turn(
    db: Session,
    session: ChatSession,
    *,
    tokens: int,
    turns: int = 1,
) -> None:
    """Bump the per-session counters after a completed turn.

    One turn increments turn_count by one and adds the turn's token spend to
    total_tokens. A reply without text costs tokens and is not a turn, so its
    caller passes ``turns=0``. last_seen_at is refreshed so the TTL tracks
    activity.
    """
    session.turn_count += turns
    session.total_tokens += tokens
    session.last_seen_at = utc_now()
    db.add(session)
    db.commit()


def _still_visible(stamp: str, current: tuple) -> bool:
    # Unstamped rows and the old opaque fingerprints cannot prove coverage.
    if not stamp.startswith("["):
        return False
    try:
        version, viewer, previous = json.loads(stamp)
    except (ValueError, TypeError):
        return False
    current_version, current_viewer, grants = current
    if (
        version != current_version
        or viewer != current_viewer
        or not isinstance(previous, dict)
    ):
        return False
    ranks = {"hidden": 0, "name_only": 1, "partial": 2, "full": 3}
    for entity, (before, old_fields) in previous.items():
        after, fields = grants.get(entity, ("hidden", []))
        if ranks[after] < ranks[before]:
            return False
        # Custom reveal fields can be absent even from the full entity.
        if not set(old_fields).issubset(fields):
            return False
    return True


def get_transcript(
    db: Session, session: ChatSession, history_scope: str
) -> tuple[list[ChatMessage], bool]:
    """Return visible messages oldest first and whether any messages were stored.

    The server-authoritative history (the browser never sends history). Used to
    build the model context and to decide compaction.
    """
    rows = db.exec(
        select(ChatMessage)
        .where(ChatMessage.session_id == session.id)
        .order_by(ChatMessage.id)
    ).all()
    current = json.loads(history_scope)
    visible = [
        row
        for row in rows
        if row.touched
        and _still_visible(row.touched[0].get("history_scope", ""), current)
    ]
    return visible, bool(rows)


async def compact_if_needed(
    db: Session,
    session: ChatSession,
    transcript: list[ChatMessage],
    *,
    history_scope: str,
    summarize: Callable[[str | None, list[ChatMessage]], Awaitable[str]],
) -> tuple[str | None, list[ChatMessage]]:
    """Fold older turns into the rolling summary when the context is large.

    Returns ``(summary, tail)``: the summary text to prepend (or None) and the
    transcript messages to send verbatim. When the estimated live context (the
    current summary plus the full transcript) crosses the compaction trigger,
    everything older than the recent tail is summarised via ``summarize`` (which
    calls inference under the in-flight slot the caller already holds), the new summary
    is persisted to ``session.rolling_summary``, and only the recent tail is
    returned. Below the trigger, and when ``summarize`` returns no text, the
    existing summary and full transcript pass through unchanged.

    ``transcript`` is the history BEFORE the current user message; the new
    message is appended to the model context by the caller, not here.

    The decision deliberately re-folds the older messages each time it triggers
    (no high-water column): a session is hard-capped at limits.MAX_TURNS
    turns, so the older set is small and bounded, and re-folding keeps the schema
    unchanged. Frequency is naturally capped because after a compaction the live
    context is summary + tail, which stays below the trigger.
    """
    prefix = "grant-snapshot-v2:" + history_scope + "\n"
    stored = session.rolling_summary or ""
    stamp, separator, content = stored.partition("\n")
    summary = (
        content
        if separator
        and stamp.startswith("grant-snapshot-v2:")
        and _still_visible(
            stamp.removeprefix("grant-snapshot-v2:"), json.loads(history_scope)
        )
        else None
    )
    keep = limits.COMPACTION_KEEP_MESSAGES

    estimated = limits.estimate_tokens(summary or "") + sum(
        limits.estimate_tokens(m.content) for m in transcript
    )
    if not limits.should_compact(estimated) or len(transcript) <= keep:
        return summary, transcript

    older = transcript[:-keep] if keep else list(transcript)
    recent = transcript[-keep:] if keep else []

    new_summary = await summarize(summary, older)
    if not new_summary:
        # The older turns stay in the context. The next turn tries again.
        return summary, transcript
    session.rolling_summary = prefix + new_summary
    session.last_seen_at = utc_now()
    db.add(session)
    db.commit()
    logger.info(
        "grimoire_chat.compaction folded=%d kept=%d est_tokens=%d",
        len(older),
        len(recent),
        estimated,
    )
    return new_summary, recent
