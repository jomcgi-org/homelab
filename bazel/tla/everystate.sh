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
if [[ -n ${TEST_UNDECLARED_OUTPUTS_DIR:-} ]]; then
	printf '%s\n' "$2" >"$TEST_UNDECLARED_OUTPUTS_DIR/spec.txt"
fi
cd "$work"
echo "Checking $spec ($cfg), expecting $expect $invariant" >&2
simulation=()
if [[ -n ${TLA_SIMULATE_SEEDS+x} ]]; then
	[[ $TLA_SIMULATE_SEEDS =~ ^[1-9][0-9]*$ ]] || exit 2
	simulation=(-simulate "num=$TLA_SIMULATE_SEEDS" -seed 1)
fi
rc=0
timeout "$seconds" "$checker" "${simulation[@]}" -workers 4 -json -config "$cfg" "$spec" >"$output" || rc=$?
python3 - "$output" "$rc" "$expect" "$invariant" <<'PY'
import json
import os
import sys

path, rc, expect, invariant = sys.argv[1:]
with open(path) as stream:
    result = json.load(stream)
status = result.get("status")
bound = os.environ.get("TLA_SIMULATE_SEEDS")
if bound is None:
    complete = result.get("queue") == 0
else:
    complete = (result.get("mode") == "simulate" and result.get("traces") == int(bound)
                and result.get("queue") == -1 and result.get("distinct") == -1
                and result.get("generated", -1) >= 0)
if expect == "pass" and rc == "0" and status == "ok" and complete:
    sys.exit(0)
if (expect == "fail" and rc == "12" and status == "invariant"
        and invariant in ("-", result.get("name")) and result.get("trace")):
    sys.exit(0)
sys.exit(f"Unexpected everystate verdict: exit {rc}, {status}, {result.get('name')}")
PY
