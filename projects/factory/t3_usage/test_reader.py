import json

from reader import aggregate


def test_reset_and_coverage():
    row = dict(
        reset_at=1800000000,
        model="gpt-6.2-sol",
        speed="fast",
        input_tokens=10,
        cached_input_tokens=7,
        output_tokens=3,
    )
    rows = [
        row | dict(reset_at=reset, session_kind=kind)
        for reset in (1800000000, 1800018000)
        for kind in ("goal", "ordinary")
    ]
    rows.append(rows[0])
    rows.append(row | dict(model="private", speed="private", cached_input_tokens=11))
    report = aggregate([json.dumps(r) for r in rows] + [b"private\xff"])
    assert report["coverage"] == dict(records=7, malformed=1, unknown_usage=2)
    first, ordinary, next_goal, next_ordinary, unknown = report["aggregates"]
    assert first["input_tokens"] == 20 and first["cached_input_tokens"] == 14
    assert first["output_tokens"] == 6
    assert ordinary["session_kind"] == next_ordinary["session_kind"] == "ordinary"
    assert next_goal["reset_at"] == next_ordinary["reset_at"] != first["reset_at"]
    assert unknown["model"] == unknown["speed"] == "unknown"
    assert unknown["unknown_usage"] == 1 and "input_tokens" not in unknown
    assert "private" not in json.dumps(report)
