"""The contract and the reader of the masked T3 usage in the private bucket.

One document holds the tokens of the workstation's T3 sessions by day and
model. The ingest server and the publisher use the same check, so no other
text and no unknown field can enter the bucket or the story. The upload
command and usage_stats.py import this module, so it needs the standard library
only.
"""

from datetime import date, datetime, timedelta
import json
import re

# The only model names of T3 that can become public. A model name is free text
# in T3, so a pattern would also admit the name of a project or of a session.
PUBLIC_T3_MODELS = frozenset(
    {
        "antigravity-unknown",
        "claude-fable-5-2",
        "claude-haiku-5-5",
        "claude-mythos-5-1",
        "claude-mythos-5-2",
        "claude-opus-5-5",
        "claude-opus-5-6",
        "claude-sonnet-5-5",
        "claude-sonnet-5-6",
        "gemini-4-carbon",
        "gemini-4-helium",
        "gemini-4-hydrogen",
        "gemini-4-neon",
        "gemini-4-neon-control",
        "gemini-4-neon-high",
        "gpt-6-luna",
        "gpt-6.1-terra",
        "gpt-6.2-astra",
        "gpt-6.2-sol",
        "gpt-6.3-astra",
    }
)
# The name for all other models.
UNKNOWN_MODEL = "Not recorded"

STATE_KEY = "t3-usage.json"
VERSION = 1
MAX_BYTES = 2 * 1024 * 1024
MAX_BUCKETS = 10_000
MAX_COUNT = 2**63 - 1
FIRST_DAY = date(2026, 1, 1)
COUNTS = ("input_tokens", "cached_input_tokens", "output_tokens", "sessions")

_DAY = re.compile(r"[0-9]{4}-[0-9]{2}-[0-9]{2}")
_TIME = re.compile(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z")


class InvalidUsage(ValueError):
    """The document breaks the contract. The text holds fixed words only."""


class TooLarge(InvalidUsage):
    """The document has more bytes than the publisher reads."""


class StateError(RuntimeError):
    """The private state cannot be read, so the cycle fails."""


def _require(condition, reason):
    if not condition:
        raise InvalidUsage(reason)


def _fields(value, names, place):
    _require(type(value) is dict, f"{place} is not an object")
    _require(value.keys() == names, f"{place} does not have exactly its fields")


def _day(value):
    _require(type(value) is str and _DAY.fullmatch(value), "a day is not YYYY-MM-DD")
    try:
        return date.fromisoformat(value)
    except ValueError:
        raise InvalidUsage("a day is not in the calendar") from None


def public_t3_model(model):
    """The model if its name can become public, else UNKNOWN_MODEL."""
    return model if model in PUBLIC_T3_MODELS else UNKNOWN_MODEL


# invariant: HOME-2750-1
def validate_payload(document):
    """Return the document in its one form, or raise InvalidUsage."""
    _fields(document, {"version", "updatedAt", "buckets"}, "the document")
    version = document["version"]
    _require(type(version) is int and version == VERSION, "unknown version")
    updated = document["updatedAt"]
    _require(
        type(updated) is str and _TIME.fullmatch(updated),
        "updatedAt is not a UTC time in seconds",
    )
    try:
        # A day of the workstation's zone can start before the day in UTC.
        last = datetime.fromisoformat(updated).date() + timedelta(days=1)
    except (ValueError, OverflowError):
        raise InvalidUsage("updatedAt is not in the calendar") from None
    buckets = document["buckets"]
    _require(type(buckets) is list, "buckets is not a list")
    _require(len(buckets) <= MAX_BUCKETS, f"more than {MAX_BUCKETS} buckets")
    known = {}
    for bucket in buckets:
        _fields(bucket, {"day", "model", *COUNTS}, "a bucket")
        day, model = bucket["day"], bucket["model"]
        _require(
            FIRST_DAY <= _day(day) <= last,
            f"a day is before {FIRST_DAY} or after updatedAt",
        )
        _require(
            type(model) is str and public_t3_model(model) == model,
            "a model is not in the public list",
        )
        for name in COUNTS:
            _require(
                type(bucket[name]) is int and 0 <= bucket[name] <= MAX_COUNT,
                f"{name} is not a count",
            )
        _require(
            bucket["cached_input_tokens"] <= bucket["input_tokens"],
            "cached_input_tokens is above input_tokens",
        )
        _require((day, model) not in known, "a day has a model twice")
        known[day, model] = {
            "day": day,
            "model": model,
            **{name: bucket[name] for name in COUNTS},
        }
    return {
        "version": VERSION,
        "updatedAt": updated,
        "buckets": [known[key] for key in sorted(known)],
    }


def _check_size(body):
    if len(body) > MAX_BYTES:
        raise TooLarge(f"more than {MAX_BYTES} bytes")


def parse(body):
    """Check the bytes of a document, from an upload or from the bucket."""
    _check_size(body)
    try:
        document = json.loads(body)
    except (ValueError, RecursionError):
        raise InvalidUsage("the body is not JSON") from None
    return validate_payload(document)


def encode(document):
    """Return the bytes of a document that validate_payload returned.

    The limit is the one of parse, so the publisher can read what this gives.
    """
    body = json.dumps(document, separators=(",", ":")).encode()
    _check_size(body)
    return body


def since_day(environ):
    """Read the first day that counts. A wrong setting fails by name."""
    try:
        return _day(environ.get("T3_USAGE_SINCE")).isoformat()
    except InvalidUsage:
        raise RuntimeError("T3_USAGE_SINCE is not a date") from None


def read_state(store, bucket, since):
    """Return the buckets from the day since on. No upload yet gives none."""
    try:
        stream = store.get_object(Bucket=bucket, Key=STATE_KEY)["Body"]
        try:
            body = stream.read(MAX_BYTES + 1)
        finally:
            stream.close()
    except store.exceptions.NoSuchKey:
        return []
    except Exception as error:
        raise StateError("the store of the T3 usage did not answer") from error
    try:
        document = parse(body)
    except InvalidUsage as error:
        raise StateError(f"the T3 usage {STATE_KEY} is not valid: {error}") from None
    return [entry for entry in document["buckets"] if entry["day"] >= since]
