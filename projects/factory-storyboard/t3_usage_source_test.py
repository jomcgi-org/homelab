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
        "x" * 65,
    ],
)
def test_only_a_model_id_passes(model):
    assert refused(document({**GOOD, "model": model})) == "a model is not a model ID"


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
    buckets = [{**GOOD, "model": f"model-{n}"} for n in range(source.MAX_BUCKETS + 1)]
    source.validate_payload(document(*buckets[1:]))
    refused(document(*buckets))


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


@pytest.mark.parametrize("value", [None, "", "15 December", "2026-12-32"])
def test_a_wrong_start_fails_by_name(value):
    with pytest.raises(RuntimeError, match="T3_USAGE_SINCE"):
        source.since_day({} if value is None else {"T3_USAGE_SINCE": value})


def test_the_start_is_a_day():
    assert source.since_day({"T3_USAGE_SINCE": "2026-12-15"}) == "2026-12-15"
