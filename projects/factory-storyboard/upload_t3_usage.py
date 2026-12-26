#!/usr/bin/env python3
"""Upload the token usage of this workstation's T3 sessions, masked.

T3 keeps its usage summary in usage-summary-cache-v1.json. This command takes
the day, the model, the token counts and the number of sessions from it, adds
them by day and model, and sends that to the pod storyboard-usage-ingest-0
through a port-forward. Paths, host names, providers, costs and session names
stay on this computer. README.md "T3 usage" has the steps.

    python3 projects/factory-storyboard/upload_t3_usage.py --dry-run
    python3 projects/factory-storyboard/upload_t3_usage.py
"""

import argparse
from collections import defaultdict
from contextlib import contextmanager
from datetime import date, datetime, timedelta, timezone
import http.client
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import threading

import t3_usage_source

CACHE = "~/.t3/userdata/usage-summary-cache-v1.json"
KUBECONFIG = "~/.kube/factory-sessions.yaml"
# The version of UsageSummary in T3 (packages/contracts/src/usage.ts) whose
# token fields token_counts() reads.
CONTRACT_VERSION = 6
# t3Usage.since of the chart. An upload replaces the last one, so it must hold
# each day that the story counts.
SINCE = "2026-12-15"
POD = "pod/storyboard-usage-ingest-0"
PORT = 8788
START_SECONDS = 30
ANSWER_SECONDS = 60
# Refuse an old summary unless --allow-stale is passed, so a stale cache cannot
# silently erase newer days already published.
MAX_STALE_DAYS = 2


def today():
    return datetime.now(timezone.utc).date()


class UploadError(Exception):
    """The upload cannot go on. The text names no path and no other value."""


def token_counts(totals):
    """Return the three counts of the storyboard from the five of T3.

    T3 splits the input into three parts that do not overlap: read without the
    cache, read from the cache and written to the cache. The storyboard's input
    is their sum, and its cached input is the second part. The reasoning tokens
    are a part of the output, so they are not added again.
    """
    cached = totals["cachedInputTokens"]
    return {
        "input_tokens": (
            totals["uncachedInputTokens"] + cached + totals["cacheCreationTokens"]
        ),
        "cached_input_tokens": cached,
        "output_tokens": totals["outputTokens"],
    }


def newest_summary(cache, since):
    """Return the summary of T3 that holds each day from since to its last day.

    The cache has one entry for each view that a person opened. An entry can
    cover fewer days or, with a filter, fewer models. The entry with the latest
    last day wins, and the newest read of these.
    """
    if cache["contractVersion"] != CONTRACT_VERSION:
        raise UploadError(
            f"T3 has another usage contract than version {CONTRACT_VERSION}: "
            "check token_counts() against it"
        )
    whole = [
        summary
        for summary in (entry["summary"] for entry in cache["entries"])
        if not summary.get("modelFilter")
        and date.fromisoformat(summary["sinceDay"])
        <= date.fromisoformat(since)
        <= date.fromisoformat(summary["untilDay"])
    ]
    if not whole:
        raise UploadError(
            f"T3 has no saved summary of all models that holds {since}: open Usage "
            "in T3, choose a longer period and try again"
        )
    return max(
        whole,
        key=lambda summary: (
            date.fromisoformat(summary["untilDay"]),
            datetime.fromisoformat(summary["readAt"]),
        ),
    )


def payload(cache, since=SINCE, allow_empty=False, allow_stale=False, current_day=None):
    """Return the document to upload. It takes named fields only.

    An upload replaces the last one, so an empty or stale summary is an error.
    """
    try:
        summary = newest_summary(cache, since)
        until = date.fromisoformat(summary["untilDay"])
        read_at = datetime.fromisoformat(summary["readAt"]).astimezone(timezone.utc)
        now_day = current_day or today()
        if not allow_stale and (
            until < now_day - timedelta(days=MAX_STALE_DAYS)
            or until < read_at.date() - timedelta(days=1)
        ):
            raise UploadError(
                f"T3's saved summary ends on {until.isoformat()} (stale for "
                f"{now_day.isoformat()}): open Usage in T3 to refresh, or pass "
                "--allow-stale"
            )
        sums = defaultdict(lambda: dict.fromkeys(t3_usage_source.COUNTS, 0))
        for bucket in summary["buckets"]:
            counts = token_counts(bucket["totals"])
            counts["sessions"] = bucket["sessions"]
            total = sums[
                bucket["day"], t3_usage_source.public_t3_model(bucket["model"])
            ]
            for name, count in counts.items():
                total[name] += count
        document = {
            "version": t3_usage_source.VERSION,
            "updatedAt": read_at.strftime("%Y-%m-%dT%H:%M:%SZ"),
            "buckets": [
                {"day": day, "model": model, **counts}
                for (day, model), counts in sums.items()
            ],
        }
    except (KeyError, TypeError, ValueError, AttributeError) as error:
        # The text of the error can hold a value of the cache.
        name = type(error).__name__
        raise UploadError(f"the T3 cache has another form ({name})") from None
    try:
        document = t3_usage_source.validate_payload(document)
    except t3_usage_source.InvalidUsage as error:
        raise UploadError(f"the T3 usage is not valid: {error}") from None
    # The story counts no day before since, so these days stay here.
    document["buckets"] = [b for b in document["buckets"] if b["day"] >= since]
    if not document["buckets"] and not allow_empty:
        raise UploadError(
            f"T3 has no usage from {since} on, and an upload would remove the "
            "last one: use --allow-empty to do that"
        )
    return document


@contextmanager
def port_forward():
    """Yield the local port of a port-forward to the ingest pod."""
    config = os.environ.get("KUBECONFIG") or os.path.expanduser(KUBECONFIG)
    process = subprocess.Popen(
        ["kubectl", "-n", "factory", "port-forward"]
        + ["--address", "127.0.0.1", POD, f":{PORT}"],
        env={**os.environ, "KUBECONFIG": config},
        stdout=subprocess.PIPE,
        text=True,
    )
    # A kubectl that gives no line ends here, and then the read ends too.
    limit = threading.Timer(START_SECONDS, process.kill)
    limit.start()
    try:
        line = process.stdout.readline()
        limit.cancel()
        match = re.match(r"Forwarding from 127\.0\.0\.1:([0-9]+) ", line)
        if not match:
            raise UploadError(f"kubectl did not forward a port to {POD}")
        yield int(match[1])
    finally:
        limit.cancel()
        process.terminate()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()
        process.stdout.close()


def put(port, document):
    """Send the document, and check that the pod wrote all of it."""
    connection = http.client.HTTPConnection("127.0.0.1", port, timeout=ANSWER_SECONDS)
    try:
        connection.request(
            "PUT",
            "/v1/t3-usage",
            t3_usage_source.encode(document),
            {"Content-Type": "application/json"},
        )
        response = connection.getresponse()
        status, body = response.status, response.read(4096)
    except (OSError, http.client.HTTPException) as error:
        name = type(error).__name__
        raise UploadError(f"the ingest pod gave no answer ({name})") from None
    finally:
        connection.close()
    if status != 200:
        raise UploadError(f"the ingest pod refused the usage with HTTP {status}")
    wanted = {"buckets": len(document["buckets"]), "updatedAt": document["updatedAt"]}
    if json.loads(body) != wanted:
        raise UploadError("the ingest pod wrote another number of buckets")


def main(arguments=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--input", default=CACHE, help=f"default: {CACHE}")
    parser.add_argument(
        "--since",
        default=SINCE,
        type=lambda text: date.fromisoformat(text).isoformat(),
        help=f"first day the story counts, default: {SINCE}",
    )
    parser.add_argument(
        "--allow-empty",
        action="store_true",
        help="upload also when T3 has no usage, which removes the last upload",
    )
    parser.add_argument(
        "--allow-stale",
        action="store_true",
        help="upload also when the saved summary ends more than 2 days ago",
    )
    parser.add_argument(
        "--dry-run", action="store_true", help="print the upload and send nothing"
    )
    chosen = parser.parse_args(arguments)
    try:
        cache = json.loads(Path(chosen.input).expanduser().read_text())
    except (OSError, ValueError) as error:
        sys.exit(f"error: cannot read the T3 cache ({type(error).__name__})")
    try:
        document = payload(cache, chosen.since, chosen.allow_empty, chosen.allow_stale)
        # The time tells whether T3 must read its sessions again first.
        print(
            f"{len(document['buckets'])} buckets, "
            f"read by T3 at {document['updatedAt']}",
            file=sys.stderr,
        )
        if chosen.dry_run:
            print(json.dumps(document, indent=2))
            return
        with port_forward() as port:
            put(port, document)
        print("uploaded", file=sys.stderr)
    except UploadError as error:
        sys.exit(f"error: {error}")


if __name__ == "__main__":
    main()
