"""Summarize a Cachegrind run in the cost model of the evaluator gates."""

import argparse
import json
import re
from collections import Counter, defaultdict
from pathlib import Path

HEADER = re.compile(r"(fl|fn)=(?:\((\d+)\)\s*)?(.*)")
EVENTS = ("Ir", "I1mr", "D1mr", "D1mw", "ILmr", "DLmr", "DLmw")


def cycles(costs):
    ir, l1, ll = costs
    return ir + 10 * l1 + 100 * ll


def summarize(rows, count, strip_prefix=""):
    if count <= 0:
        raise ValueError("count must be positive")
    names = {}
    functions = defaultdict(lambda: [0, 0, 0])
    lines = defaultdict(Counter)
    file = fn = "???"
    columns = []
    for row in rows:
        row = row.strip()
        if header := HEADER.fullmatch(row):
            kind, key, value = header.groups()
            if key:
                if value:
                    names[kind, key] = value
                else:
                    value = names[kind, key]
            if kind == "fl":
                file = (
                    value.removeprefix(strip_prefix.rstrip("/") + "/")
                    if strip_prefix
                    else value
                )
            else:
                fn = value
        elif row.startswith("events:"):
            fields = row.split()
            columns = [fields.index(event) for event in EVENTS]
        elif row and row[0].isdigit():
            fields = row.split()
            ir, i1, dr, dw, il, lr, lw = (int(fields[i]) for i in columns)
            l1, ll = i1 + dr + dw, il + lr + lw
            costs = functions[fn, file]
            costs[0] += ir
            costs[1] += l1
            costs[2] += ll
            if line := int(fields[0]):
                lines[file, line][fn] += cycles((ir, l1, ll))

    totals = [sum(values) for values in zip(*functions.values(), strict=True)]
    if not totals or not totals[0]:
        raise ValueError("Cachegrind counted nothing")
    total = cycles(totals)

    def counters(costs):
        ir, l1, ll = costs
        return dict(
            est_cycles=round(cycles(costs) / count, 1),
            ir=round(ir / count, 1),
            l1_misses=round(l1 / count, 1),
            ll_misses=round(ll / count, 1),
        )

    def pct(cost):
        return round(100 * cost / total, 1)

    hot = sorted(functions, key=lambda k: (-round(cycles(functions[k]) / count, 1), *k))
    # Inlining can put several functions on one line. Name the largest contributor.
    line_cost = {k: sum(v.values()) for k, v in lines.items()}
    sources = sorted(lines, key=lambda k: (-round(line_cost[k] / count, 1), *k))
    return {
        "schema": "cachegrind_profile_v1",
        **{"total_" + k: v for k, v in counters(totals).items()},
        "functions": [
            dict(
                name=name,
                file=file,
                **counters(functions[name, file]),
                pct=pct(cycles(functions[name, file])),
            )
            for name, file in hot[:30]
        ],
        "lines": [
            dict(
                file=file,
                line=line,
                fn=min(lines[file, line], key=lambda fn: (-lines[file, line][fn], fn)),
                est_cycles=round(line_cost[file, line] / count, 1),
                pct=pct(line_cost[file, line]),
            )
            for file, line in sources[:30]
        ],
    }


def profile_line(profile):
    # json.dumps escapes non-ASCII text. Include the prefix and final LF.
    while True:
        line = "PROFILE_JSON " + json.dumps(profile, separators=(",", ":"))
        if len(line) + 1 <= 12 * 1024:
            return line
        (profile["lines"] or profile["functions"]).pop()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cg-out", type=Path, required=True)
    parser.add_argument("--count", type=int, required=True)
    parser.add_argument("--strip-prefix", default="")
    args = parser.parse_args()
    with args.cg_out.open(encoding="utf-8", errors="replace") as source:
        print(profile_line(summarize(source, args.count, args.strip_prefix)))
