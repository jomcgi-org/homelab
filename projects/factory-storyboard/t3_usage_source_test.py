from datetime import date, timedelta
from io import BytesIO
import json
import types

import pytest

import t3_usage_source as source

GOOD = {
    "day": "2026-12-16",
    "model": "claude-opus-5-6",
    "input_tokens": 12345,
    "cached_input_tokens": 10000,
    "output_tokens": 678,
    "sessions": 3,
}


def document(*buckets, **changes):
    return {
        "version": 1,
        "updatedAt": "2026-12-26T11:00:00Z",
        "buckets": list(buckets),
        **changes,
    }


def refused(value):
    with pytest.raises(source.InvalidUsage) as error:
        source.validate_payload(value)
    return str(error.value)


def test_a_document_comes_back_in_one_order():
    second = {**GOOD, "model": "gpt-6.3-astra"}
    third = {**GOOD, "day": "2026-12-17", "model": source.UNKNOWN_MODEL}
    checked = source.validate_payload(document(third, second, GOOD))
    assert checked == document(GOOD, second, third)
    assert source.parse(source.encode(checked)) == checked
    assert source.validate_payload(document()) == document()


@pytest.mark.parametrize(
    "value",
    [
        None,
        [],
        "text",
        {},
        document(sourcePath="/private/path"),
        {k: v for k, v in document().items() if k != "updatedAt"},
        document(version=2),
        document(version=True),
        document(version=1.0),
        document(version="1"),
        document(updatedAt=None),
        document(updatedAt="2026-12-26"),
        document(updatedAt="2026-12-26T11:00:00"),
        document(updatedAt="2026-12-26T11:00:00+00:00"),
        document(updatedAt="2026-12-26T11:00:00Z\n"),
        document(updatedAt="2026-13-26T11:00:00Z"),
        document(updatedAt="9999-12-31T11:00:00Z"),
        document(buckets=None),
        document(buckets={}),
        document(None),
        document([GOOD]),
        document({k: v for k, v in GOOD.items() if k != "sessions"}),
        document({**GOOD, "title": "private title"}),
        document(GOOD, GOOD),
    ],
)
def test_a_document_of_another_form_is_refused(value):
    refused(value)


@pytest.mark.parametrize(
    "day",
    [
        None,
        20261216,
        "20261216",
        "2026-12-1",
        "2026-12-16\n",
        "2026-12-16T00:00:00Z",
        "2026-02-30",
        "2025-12-31",
        # updatedAt is on 26 December. Its next day can start in another zone.
        "2026-12-28",
        "٢٠٢٦-12-16",
    ],
)
def test_only_a_day_of_the_period_passes(day):
    refused(document({**GOOD, "day": day}))


def test_the_first_and_the_last_day_pass():
    for day in ("2026-01-01", "2026-12-27"):
        source.validate_payload(document({**GOOD, "day": day}))


@pytest.mark.parametrize(
    "model",
    [
        None,
        7,
        "",
        "not recorded",
        "a private title",
        "/home/person/project",
        "~/project",
        "person@example.com",
        "https://example.com/v1",
        "claude-opus-5-6\n",
        "192.0.2.7",
        # Each of these has the form of a model ID.
        "team/project",
        "session-1234",
        "Claude-opus-5-6",
        "claude-opus-5-6-project",
        ["claude-opus-5-6"],
    ],
)
def test_only_a_model_of_the_public_list_passes(model):
    reason = refused(document({**GOOD, "model": model}))
    assert reason == "a model is not in the public list"


def test_each_model_of_the_public_list_passes():
    for model in (*source.PUBLIC_T3_MODELS, source.UNKNOWN_MODEL):
        source.validate_payload(document({**GOOD, "model": model}))
        assert source.public_t3_model(model) == model
    assert source.public_t3_model("session-1234") == "Not recorded"


@pytest.mark.parametrize("name", source.COUNTS)
@pytest.mark.parametrize("count", [None, True, 1.0, "1", -1, 2**63])
def test_only_a_count_passes(name, count):
    refused(document({**GOOD, name: count}))


def test_the_limits_of_the_counts():
    most = 2**63 - 1
    source.validate_payload(document({**GOOD, **dict.fromkeys(source.COUNTS, most)}))
    source.validate_payload(document({**GOOD, **dict.fromkeys(source.COUNTS, 0)}))
    refused(document({**GOOD, "cached_input_tokens": GOOD["input_tokens"] + 1}))


def test_the_number_of_buckets_has_a_limit():
    # Each bucket has the longest model name and the largest counts.
    counts = dict.fromkeys(source.COUNTS, 2**63 - 1)
    first = date(2026, 1, 1)
    models = sorted(source.PUBLIC_T3_MODELS, key=len)[-10:]
    buckets = [
        {**GOOD, **counts, "day": str(first + timedelta(days=n)), "model": model}
        for n in range(source.MAX_BUCKETS // 10 + 1)
        for model in models
    ]
    later = {"updatedAt": "2029-12-26T11:00:00Z"}
    most = document(*buckets[: source.MAX_BUCKETS], **later)
    # The full document passes the limit of the bytes too.
    assert source.parse(source.encode(most)) == source.validate_payload(most)
    refused(document(*buckets[: source.MAX_BUCKETS + 1], **later))


def test_the_writer_has_the_size_limit_of_the_reader(monkeypatch):
    body = source.encode(document(GOOD))
    assert b" " not in body
    monkeypatch.setattr(source, "MAX_BYTES", len(body))
    assert source.parse(source.encode(document(GOOD))) == document(GOOD)
    monkeypatch.setattr(source, "MAX_BYTES", len(body) - 1)
    for call in (lambda: source.encode(document(GOOD)), lambda: source.parse(body)):
        with pytest.raises(source.TooLarge):
            call()


@pytest.mark.parametrize(
    "body",
    [
        b"",
        b"\xff",
        b"{",
        b"[" * 100_000,
        b'{"version": NaN}',
        json.dumps(document(GOOD)).encode() + b" " * source.MAX_BYTES,
    ],
)
def test_a_body_that_is_no_document_is_refused(body):
    with pytest.raises(source.InvalidUsage):
        source.parse(body)


def test_a_refusal_repeats_no_part_of_the_document():
    private = "private-words here"
    for value in (
        {private: 1},
        document(**{private: 1}),
        document(updatedAt=private),
        document({**GOOD, private: 1}),
        document({**GOOD, "day": private}),
        document({**GOOD, "model": private}),
        document({**GOOD, "sessions": private}),
    ):
        assert private not in refused(value)


class Bucket:
    exceptions = types.SimpleNamespace(NoSuchKey=KeyError)

    def __init__(self, body=None, fault=None):
        self.body, self.fault = body, fault

    def get_object(self, Bucket, Key):
        assert (Bucket, Key) == ("private", "t3-usage.json")
        if self.fault:
            raise self.fault
        if self.body is None:
            raise KeyError(Key)
        return {"Body": BytesIO(self.body)}


def test_the_reader_gives_each_day_from_the_start_on():
    days = ["2026-12-14", "2026-12-15", "2026-12-16"]
    body = source.encode(document(*({**GOOD, "day": day} for day in days)))
    read = source.read_state(Bucket(body), "private", "2026-12-15")
    assert [bucket["day"] for bucket in read] == days[1:]
    assert read[0] == {**GOOD, "day": "2026-12-15"}


def test_no_upload_yet_gives_no_bucket():
    assert source.read_state(Bucket(), "private", "2026-12-15") == []


def test_a_fault_of_the_store_or_a_damaged_document_fails():
    with pytest.raises(source.StateError, match="did not answer"):
        source.read_state(Bucket(fault=OSError("down")), "private", "2026-12-15")
    for body in (b"", b"{}", source.encode(document({**GOOD, "title": "x"}))):
        with pytest.raises(source.StateError, match="t3-usage.json is not valid"):
            source.read_state(Bucket(body), "private", "2026-12-15")


def test_the_reader_bounds_bytes_read_from_the_store():
    seen = []

    class BoundedStream:
        def __init__(self):
            self.closed = False

        def read(self, limit=-1):
            seen.append(limit)
            return b"x" * limit

        def close(self):
            self.closed = True

    stream = BoundedStream()

    class OversizedBucket:
        exceptions = types.SimpleNamespace(NoSuchKey=KeyError)

        def get_object(self, Bucket, Key):
            return {"Body": stream}

    with pytest.raises(source.StateError, match="more than"):
        source.read_state(OversizedBucket(), "private", "2026-12-15")
    assert seen == [source.MAX_BYTES + 1]
    assert stream.closed


@pytest.mark.parametrize("value", [None, "", "15 December", "2026-12-32"])
def test_a_wrong_start_fails_by_name(value):
    with pytest.raises(RuntimeError, match="T3_USAGE_SINCE"):
        source.since_day({} if value is None else {"T3_USAGE_SINCE": value})


def test_the_start_is_a_day():
    assert source.since_day({"T3_USAGE_SINCE": "2026-12-15"}) == "2026-12-15"
