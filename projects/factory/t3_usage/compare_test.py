import json

import pytest

from compare import compare
from reader import aggregate


def test_completed_window():
    row = dict(
        reset_at=100,
        model="gpt-6.2-sol",
        speed="fast",
        input_tokens=10,
        cached_input_tokens=3,
        output_tokens=2,
    )
    t3 = aggregate(json.dumps(row | dict(session_kind=k)) for k in ("goal", "ordinary"))
    factory = dict(
        start_at=10,
        reset_at=100,
        aggregates=[
            row | dict(session_kind=k, records=1) for k in ("coding", "review")
        ],
    )
    quota = dict(start_at=10, reset_at=100, used_percent=37)
    rates = dict(version="synthetic", models={"gpt-6.2-sol": {"fast": [2, 1, 4]}})
    report = compare(quota, rates, factory, t3)
    for name, kinds in (
        ("factory", ["coding", "review"]),
        ("t3", ["goal", "ordinary"]),
    ):
        source = report[name]
        assert [g["session_kind"] for g in source["groups"]] == kinds
        assert all(
            g["weighted_usage"] == 25 and g["records"] == 1 for g in source["groups"]
        )
        assert source["tokens"] == 24 and source["weighted_usage"] == 50
    assert report["provider_used_percent"] == 37
    for field in ("model", "speed"):
        group = factory["aggregates"][0]
        original = group.pop(field)
        assert compare(quota, rates, factory, None)["factory"]["weighted_usage"] is None
        group[field] = original
    rates["models"].clear()
    report = compare(quota, rates, factory, None)
    assert report["t3"] is None
    assert report["factory"]["weighted_usage"] is None
    assert report["factory"]["tokens"] == 24
    assert compare(quota, None, factory, t3)["t3"]["weighted_usage"] is None
    factory["aggregates"].append(row | dict(reset_at=161, records=1))
    assert compare(quota, rates, factory, t3)["factory"]["tokens"] == 24


@pytest.mark.parametrize("bound", ["start_at", "reset_at"])
def test_mismatched_factory_window(bound):
    quota = dict(start_at=1000, reset_at=10000)
    factory = dict(**quota, aggregates=[])
    factory[bound] += 3600
    with pytest.raises(ValueError, match="factory window"):
        compare(quota, None, factory, None)


def t3_report(reset, turns):
    """The comparison of one turn for each reset in `turns`."""
    row = dict(session_kind="goal", model="gpt-6.3-astra", speed="fast")
    row |= dict(input_tokens=10, cached_input_tokens=3, output_tokens=2)
    t3 = aggregate(json.dumps(row | dict(reset_at=turn)) for turn in turns)
    rates = dict(version="synthetic", models={"gpt-6.3-astra": {"fast": [2, 1, 4]}})
    return compare(dict(start_at=10, reset_at=reset), rates, None, t3)["t3"]


def test_the_reset_moves_within_a_window():
    turns = [40, 100, 160, 39, 161]
    report = t3_report(100, turns)
    assert [g["reset_at"] for g in report["groups"]] == turns[:3]
    assert (report["tokens"], report["weighted_usage"]) == (3 * 12, 3 * 25)


def test_a_turn_without_a_reset_is_in_no_window():
    report = t3_report(50, [50, None])
    assert [g["reset_at"] for g in report["groups"]] == [50]
    assert report["unassigned_records"] == 1 and report["tokens"] is None
