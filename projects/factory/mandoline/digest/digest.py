#!/usr/bin/env python3
"""Summarize the Mandoline wrapper's telemetry JSONL (HOME-1460).

Usage: digest.py [--json] [FILE ...]   (reads stdin when no FILE is given)

Reads the lines /usr/local/bin/mandoline appends to
/tmp/mandoline-telemetry.jsonl and prints:

- calls, error classes, and p50/p95 latency and output size for each
  (version, role, subcommand), for before/after comparisons;
- empty-result hot spots by (subcommand, target_ext), a signal of analysis
  or language gaps;
- subcommands and flags that Mandoline rejected, which agents invented.

It skips lines it cannot parse and counts them. The output holds only the
enum and count fields of the input.
"""

from __future__ import annotations

import argparse
import json
import sys
from collections import Counter, defaultdict
from typing import Any, Iterable, TextIO


def _percentile(values: list[int], q: float) -> int:
    if not values:
        return 0
    ordered = sorted(values)
    return ordered[min(len(ordered) - 1, int(q * len(ordered)))]


def read(streams: Iterable[TextIO]) -> tuple[list[dict[str, Any]], int]:
    records, skipped = [], 0
    for stream in streams:
        for line in stream:
            if not line.strip():
                continue
            try:
                record = json.loads(line)
            except json.JSONDecodeError:
                skipped += 1
                continue
            if isinstance(record, dict) and "subcommand" in record:
                records.append(record)
            else:
                skipped += 1
    return records, skipped


def summarize(records: list[dict[str, Any]], skipped: int = 0) -> dict[str, Any]:
    groups: dict[tuple[str, str, str], list[dict[str, Any]]] = defaultdict(list)
    for r in records:
        key = (
            str(r.get("mandoline_version", "?")),
            str(r.get("actor_role", "unknown")),
            str(r.get("subcommand", "unknown")),
        )
        groups[key].append(r)
    usage = []
    for (version, role, sub), rows in groups.items():
        durations = [int(r.get("duration_ms", 0)) for r in rows]
        sizes = [int(r.get("stdout_bytes", 0)) for r in rows]
        usage.append(
            {
                "version": version,
                "role": role,
                "subcommand": sub,
                "calls": len(rows),
                "error_classes": dict(
                    Counter(str(r.get("error_class", "?")) for r in rows)
                ),
                "duration_ms_p50": _percentile(durations, 0.5),
                "duration_ms_p95": _percentile(durations, 0.95),
                "stdout_bytes_p50": _percentile(sizes, 0.5),
                "stdout_bytes_p95": _percentile(sizes, 0.95),
            }
        )
    usage.sort(key=lambda u: (-u["calls"], u["version"], u["role"], u["subcommand"]))

    totals: Counter[tuple[str, str]] = Counter()
    empties: Counter[tuple[str, str]] = Counter()
    for r in records:
        if r.get("error_class") in ("blocked", "unknown_cmd", "unknown_flag"):
            continue
        key = (str(r.get("subcommand")), str(r.get("target_ext", "none")))
        totals[key] += 1
        if r.get("empty_result"):
            empties[key] += 1
    empty_hot_spots = sorted(
        (
            {
                "subcommand": sub,
                "target_ext": ext,
                "empty": empties[(sub, ext)],
                "calls": totals[(sub, ext)],
                "empty_rate": round(empties[(sub, ext)] / totals[(sub, ext)], 3),
            }
            for (sub, ext) in empties
        ),
        key=lambda e: (-e["empty"], -e["empty_rate"], e["subcommand"], e["target_ext"]),
    )

    unknown_commands = Counter(
        str(r.get("raw_cmd_token") or "?")
        for r in records
        if r.get("error_class") == "unknown_cmd"
    )
    # A rejected call's flags include the one Mandoline did not know.
    unknown_flag_calls = Counter(
        name
        for r in records
        if r.get("error_class") == "unknown_flag"
        for name in r.get("flag_names") or []
    )
    return {
        "records": len(records),
        "skipped_lines": skipped,
        "error_classes": dict(Counter(str(r.get("error_class", "?")) for r in records)),
        "usage": usage,
        "empty_hot_spots": empty_hot_spots,
        "unknown_commands": dict(unknown_commands.most_common()),
        "flags_on_unknown_flag_calls": dict(unknown_flag_calls.most_common()),
    }


def render(summary: dict[str, Any]) -> str:
    out = [
        f"# Mandoline telemetry: {summary['records']} calls"
        f" ({summary['skipped_lines']} lines skipped)",
        "",
        "Error classes: "
        + ", ".join(f"{k} {v}" for k, v in sorted(summary["error_classes"].items())),
        "",
        "## Usage",
        "",
        "| version | role | subcommand | calls | p50 ms | p95 ms | p50 bytes | p95 bytes | classes |",
        "|---|---|---|---|---|---|---|---|---|",
    ]
    for u in summary["usage"]:
        classes = ", ".join(f"{k} {v}" for k, v in sorted(u["error_classes"].items()))
        out.append(
            f"| {u['version']} | {u['role']} | {u['subcommand']} | {u['calls']}"
            f" | {u['duration_ms_p50']} | {u['duration_ms_p95']}"
            f" | {u['stdout_bytes_p50']} | {u['stdout_bytes_p95']} | {classes} |"
        )
    out += ["", "## Empty results", ""]
    out += [
        f"- {e['subcommand']} on {e['target_ext']}: {e['empty']} of {e['calls']}"
        f" ({e['empty_rate']:.0%})"
        for e in summary["empty_hot_spots"]
    ] or ["- none"]
    out += ["", "## Rejected subcommands", ""]
    out += [f"- {k}: {v}" for k, v in summary["unknown_commands"].items()] or ["- none"]
    out += ["", "## Flags on rejected-flag calls", ""]
    out += [
        f"- {k}: {v}" for k, v in summary["flags_on_unknown_flag_calls"].items()
    ] or ["- none"]
    return "\n".join(out) + "\n"


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n", 1)[0])
    parser.add_argument("files", nargs="*")
    parser.add_argument("--json", action="store_true", help="print JSON")
    args = parser.parse_args(argv)
    streams = [open(f, encoding="utf-8") for f in args.files] or [sys.stdin]
    try:
        summary = summarize(*read(streams))
    finally:
        for s in streams:
            if s is not sys.stdin:
                s.close()
    sys.stdout.write(
        json.dumps(summary, indent=2) + "\n" if args.json else render(summary)
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
