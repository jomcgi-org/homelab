"""Aggregate a normalized local T3 Codex JSONL export from standard input."""

import json
import sys
from collections import Counter


MODELS = ("gpt-6.3-astra", "gpt-6.2-astra", "gpt-6.2-sol", "gpt-6.1-terra")


def label(value, allowed):
    return value if value in allowed else "unknown"


def aggregate(lines):
    coverage = dict(records=0, malformed=0, unknown_usage=0)
    groups = {}
    for line in lines:
        coverage["records"] += 1
        try:
            row = json.loads(line)
        except (ValueError, RecursionError):
            row = None
        if not isinstance(row, dict):
            coverage["malformed"] += 1
            coverage["unknown_usage"] += 1
            continue
        reset = row.get("reset_at")
        key = (
            reset if type(reset) is int and 0 < reset <= 253402300799 else None,
            label(row.get("session_kind"), ("goal", "ordinary")),
            label(row.get("model"), MODELS),
            label(row.get("speed"), ("standard", "fast")),
        )
        counts = groups.setdefault(key, Counter())
        counts["records"] += 1
        fields = ("input_tokens", "cached_input_tokens", "output_tokens")
        values = [row.get(field) for field in fields]
        if (
            all(type(v) is int and 0 <= v < 2**63 for v in values)
            and values[1] <= values[0]
        ):
            counts.update(dict(zip(fields, values)))
        else:
            counts["unknown_usage"] += 1
            coverage["unknown_usage"] += 1
    dimensions = ("reset_at", "session_kind", "model", "speed")
    return {
        "aggregates": [
            dict(zip(dimensions, key)) | dict(counts) for key, counts in groups.items()
        ],
        "coverage": coverage,
    }


if __name__ == "__main__":
    print(json.dumps(aggregate(sys.stdin.buffer)))
