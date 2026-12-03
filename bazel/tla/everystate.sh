#!/usr/bin/env bash
set -euo pipefail

checker=$(realpath "$1")
spec=$(basename "$2")
cfg=$(basename "$3")
expect=$4
invariant=$5
seconds=$6
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp "$2" "$3" "${@:7}" "$work/"
output=$(realpath "${TEST_UNDECLARED_OUTPUTS_DIR:-$work}")/${cfg%.cfg}.json
cd "$work"
echo "Checking $spec ($cfg), expecting $expect $invariant" >&2
rc=0
timeout "$seconds" "$checker" -workers 4 -json -config "$cfg" "$spec" >"$output" || rc=$?
python3 - "$output" "$rc" "$expect" "$invariant" <<'PY'
import json
import sys

path, rc, expect, invariant = sys.argv[1:]
with open(path) as stream:
    result = json.load(stream)
status = result.get("status")
if expect == "pass" and rc == "0" and status == "ok" and result.get("queue") == 0:
    sys.exit(0)
if (expect == "fail" and rc == "12" and status == "invariant"
        and invariant in ("-", result.get("name")) and result.get("trace")):
    sys.exit(0)
sys.exit(f"Unexpected everystate verdict: exit {rc}, {status}, {result.get('name')}")
PY
