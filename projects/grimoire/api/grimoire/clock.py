from __future__ import annotations

from datetime import datetime, timezone


def aware(value: datetime) -> datetime:
    return value.replace(tzinfo=timezone.utc) if value.tzinfo is None else value


def aware_iso(value: datetime | None) -> str | None:
    return aware(value).isoformat() if value is not None else None


def utc_now() -> datetime:
    return datetime.now(timezone.utc)
