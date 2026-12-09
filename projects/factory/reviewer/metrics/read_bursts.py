"""Print observed counter increments around a burst, in UTC scrape intervals.

Usage: python3 read_bursts.py PROMETHEUS_URL 2026-01-01T12:00:00Z
The supplied timestamp ends a two-hour lookback. Compare mint and changed
intervals: overlapping intervals cannot establish event order. A preceding
mint establishes timing only. Inspect gaps, resets and new series before
interpreting an absence of increments.
"""

import argparse
import json
from collections import Counter
from datetime import datetime, timezone
from urllib.parse import urlencode
from urllib.request import urlopen


def interval_counts(series, label):
    counts = Counter()
    for item in series:
        samples = item["values"]
        operation = item["metric"].get("operation", label)
        first_end, first_value = samples[0]
        initial_count = int(float(first_value))
        if initial_count:
            counts[None, first_end, operation] += initial_count
        for (start, before), (end, after) in zip(samples, samples[1:]):
            delta = int(float(after)) - int(float(before))
            if delta < 0:
                raise ValueError(f"counter reset for {label} at {end}")
            if delta:
                counts[start, end, operation] += delta
    return counts


def utc(timestamp):
    return datetime.fromtimestamp(timestamp, timezone.utc).isoformat()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("prometheus_url")
    parser.add_argument("end", help="RFC3339 end time")
    args = parser.parse_args()
    counts = Counter()
    for label, selector in [
        ("mint", 'factory_broker_github_mints_total{kind="reviewer",outcome="ok"}'),
        ("changed", 'factory_reviewer_github_requests_total{kind="changed"}'),
    ]:
        query = urlencode({"query": selector + "[2h]", "time": args.end})
        url = args.prometheus_url.rstrip("/") + "/api/v1/query?" + query
        with urlopen(url, timeout=30) as response:
            result = json.load(response)
        series = result["data"]["result"]
        if not series or any(not item["values"] for item in series):
            parser.exit(1, f"insufficient samples for {label}\n")
        if any(len(item["values"]) == 1 for item in series):
            print(f"incomplete comparison: single scrape for {label}")
        counts.update(interval_counts(series, label))
    print("start_utc end_utc operation_or_mint count coverage")
    for (start, end, operation), count in sorted(
        counts.items(), key=lambda row: row[0][1]
    ):
        if start is None:
            print(
                "unknown", utc(end), operation, count, "incomplete_before_first_scrape"
            )
        else:
            print(utc(start), utc(end), operation, count, "observed_interval")


if __name__ == "__main__":
    main()
