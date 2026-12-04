"""Check the dispatch shard results emitted by pr-checks."""

import collections
import json
import re
import subprocess
import sys
from pathlib import Path

base, events_path, output_path = sys.argv[1:]
package = "projects/factory/connector/dispatch"
label = f"//{package}:dispatch_test"


def at_base(path):
    return subprocess.check_output(
        ["git", "show", f"{base}:{package}/{path}"], text=True
    )


build = at_base("BUILD").split('name = "dispatch_test"', 1)[1].split("\n)", 1)[0]
expected = collections.Counter()
for source in re.findall(r'"([^"]+_test\.go)"', build):
    expected.update(
        re.findall(r"^func (Test\w+)\(\w+ \*testing\.T\)", at_base(source), re.M)
    )

observed = collections.Counter(
    re.findall(r"^=== RUN   (Test\w+)\s*$", Path(output_path).read_text(), re.M)
)
print(
    f"Top-level dispatch tests: before {expected.total()}, across shards {observed.total()}"
)
if not expected or observed != expected:
    sys.exit(f"Missing: {expected - observed}; unexpected: {observed - expected}")

results = {}
with open(events_path) as stream:
    for line in stream:
        event = json.loads(line)
        key = event["id"].get("testResult", {})
        if key.get("label") != label:
            continue
        shard = key.get("shard", 0)
        result = event["testResult"]
        start = int(result["testAttemptStartMillisEpoch"])
        duration = int(result["testAttemptDurationMillis"])
        print(f"Shard {shard}: {result['status']} in {duration / 1000:.3f}s")
        if shard in results or result["status"] != "PASSED" or duration >= 300_000:
            sys.exit("Dispatch shard missed its first-pass timing requirement")
        results[shard] = (start, start + duration)

if len(results) != 6:
    sys.exit(f"Expected six dispatch shard results, found {len(results)}")
elapsed = max(end for _, end in results.values()) - min(
    start for start, _ in results.values()
)
print(f"Dispatch test wall time: {elapsed / 1000:.3f}s")
if elapsed >= 180_000:
    sys.exit("Dispatch test wall time reached three minutes")
