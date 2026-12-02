import json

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
        aggregates=[row | dict(session_kind=k, records=1) for k in ("coding", "review")]
    )
    quota = dict(reset_at=100, used_percent=37)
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
    factory["aggregates"].append(row | dict(reset_at=101, records=1))
    assert compare(quota, rates, factory, t3)["factory"]["tokens"] == 24
