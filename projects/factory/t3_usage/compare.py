"""Compare local usage exports for a completed provider window."""

import argparse
import json
import math
import time
from pathlib import Path

from reader import MODELS, label

FIELDS = ("input_tokens", "cached_input_tokens", "output_tokens")
# The provider moves the reset of one window by a second or two. The resets of
# two windows are hours apart.
RESET_JITTER_SECONDS = 60


def read(path):
    return json.loads(Path(path).read_text()) if path else None


def summarize(rows, rates, source, unassigned):
    result = []
    tokens = weighted = 0
    for row in rows:
        model = label(row.get("model"), MODELS) if source == "t3" else row.get("model")
        speed = label(row.get("speed"), ("fast", "standard"))
        kinds = ("goal", "ordinary") if source == "t3" else ("coding", "review")
        kind = label(row.get("session_kind"), kinds)
        counts = [row.get(field) for field in FIELDS]
        known = (
            not row.get("unknown_usage")
            and all(type(n) is int and n >= 0 for n in counts)
            and counts[1] <= counts[0]
        )
        total = counts[0] + counts[2] if known else None
        weights = (
            rates.get(model, {}).get(speed)
            if model and model != "unknown" and speed != "unknown"
            else None
        )
        estimate = None
        if (
            known
            and isinstance(weights, list)
            and len(weights) == 3
            and all(
                type(w) in (float, int) and math.isfinite(w) and w >= 0 for w in weights
            )
        ):
            estimate = sum(
                w * n
                for w, n in zip(weights, (counts[0] - counts[1], counts[1], counts[2]))
            )
        result.append(
            dict(
                reset_at=row["reset_at"],
                session_kind=kind,
                model=model or "unknown",
                speed=speed,
                records=row["records"],
                unknown_usage=row.get("unknown_usage", 0),
                tokens=total,
                weighted_usage=estimate,
                **{field: row.get(field) for field in FIELDS},
            )
        )
        tokens = tokens + total if tokens is not None and total is not None else None
        weighted = (
            weighted + estimate
            if weighted is not None and estimate is not None
            else None
        )
    return dict(
        groups=result,
        unassigned_records=unassigned,
        tokens=tokens if rows and not unassigned else None,
        weighted_usage=weighted if rows and not unassigned else None,
    )


def compare(quota, rates, factory, t3):
    start = quota.get("start_at")
    reset = quota["reset_at"]
    if (
        type(start) is not int
        or type(reset) is not int
        or not 0 <= start < reset <= time.time()
    ):
        raise ValueError("expected a completed reset window")
    if factory is not None and (factory.get("start_at"), factory.get("reset_at")) != (
        start,
        reset,
    ):
        raise ValueError("factory window differs from quota window")
    if rates is not None and not rates.get("version"):
        raise ValueError("rate table requires a version")
    report = dict(
        start_at=start,
        reset_at=reset,
        provider_used_percent=quota.get("used_percent"),
        rate_version=rates["version"] if rates else None,
    )
    for source, data in (("factory", factory), ("t3", t3)):
        report[source] = None
        if data is None:
            continue
        rows = data["aggregates"]
        extra = data["coverage"]["malformed"] if source == "t3" else 0
        extra += sum(r["records"] for r in rows if r.get("reset_at") is None)
        report[source] = summarize(
            [
                r
                for r in rows
                if r.get("reset_at") is not None
                and abs(r["reset_at"] - reset) <= RESET_JITTER_SECONDS
            ],
            rates["models"] if rates else {},
            source,
            extra,
        )
    return report


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("quota", "rates", "factory", "t3"):
        parser.add_argument("--" + name, required=name == "quota")
    print(
        json.dumps(
            compare(**{k: read(v) for k, v in vars(parser.parse_args()).items()}),
            indent=2,
        )
    )
