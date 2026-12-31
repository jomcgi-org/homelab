#!/usr/bin/env bash
# Runs each gate from the packed layer, as an evaluator actor does.
set -euo pipefail

work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/oracle.XXXXXX")
trap 'rm -rf "$work"' EXIT
tar -xzf "$1" -C "$work"
mkdir "$work/bin" "$work/tree" "$work/valgrind"
tar --warning=no-unknown-keyword -xzf "$2" -C "$work/valgrind" usr/bin/valgrind usr/libexec/valgrind
export VALGRIND_LIB="$work/valgrind/usr/libexec/valgrind"
ln -s ../valgrind/usr/bin/valgrind "$work/bin/valgrind"
export PATH="$work/bin:$PATH" TMPDIR="$work"
# An actor has none of them.
unset TEST_SRCDIR TEST_WORKSPACE RUNFILES_DIR XML_OUTPUT_FILE TEST_TIMEOUT TEST_TOTAL_SHARDS
scan=projects/home-cluster/platform/substrate/egress-scan
tar -chf - --exclude='*.tar.gz' go.mod "$scan" projects/factory/v2/evaluation/cg_summary.py | tar -xf - -C "$work/tree"
chmod -R u+w "$work/tree"
cd "$work/tree"
gate=$work/opt/egress-scan-oracle/gate
du -sh "$work/opt/egress-scan-oracle"/* | sort -h | tail -n 8

for name in unit microbench; do
	echo "== $name"
	SECONDS=0
	"$gate" "$name" >"$work/$name.log" 2>&1 || {
		tail -n 200 "$work/$name.log"
		exit 1
	}
	echo "$SECONDS s"
done
cat "$work/microbench.log"
python3 - "$work/microbench.log" <<'PYTHON'
import json, sys

with open(sys.argv[1]) as log:
    rows = log.readlines()
profile, = [json.loads(row.split(" ", 1)[1]) for row in rows if row.startswith("PROFILE_JSON ")]
assert profile["schema"] == "cachegrind_profile_v1" and profile["functions"]
metric, = [float(row.split("=")[1]) for row in rows if "METRIC scan_est_cycles=" in row]
assert profile["total_est_cycles"] == metric
assert profile["lines"]
PYTHON
for metric in scan_ir scan_est_cycles scan_ns scan_allocs scan_alloc_bytes; do
	[[ $(grep -c "^METRIC $metric=[0-9][0-9]*\.[0-9]*\$" "$work/microbench.log") == 1 ]]
done

# Cachegrind and the counts of allocations repeat. min_delta_pct is 2.
value() { # <metric> <log>
	sed -n "s/^METRIC $1=//p" "$2"
}
"$gate" microbench >"$work/again.log"
cat "$work/again.log"
for metric in scan_allocs scan_alloc_bytes; do
	[[ $(value $metric "$work/again.log") == "$(value $metric "$work/microbench.log")" ]]
done
awk -v a="$(value scan_est_cycles "$work/microbench.log")" -v b="$(value scan_est_cycles "$work/again.log")" \
	'BEGIN { exit !(a / b < 1.001 && b / a < 1.001) }' || {
	echo "scan_est_cycles moved by 0.1% or more on one tree"
	exit 1
}

fails() { # <gate> <exit code> <text in its output>
	local code=0
	"$gate" "$1" >"$work/fail.log" 2>&1 || code=$?
	if [[ $code != "$2" ]] || ! grep -Fq "$3" "$work/fail.log"; then
		echo "gate $1 exited $code, want $2 with: $3"
		tail -n 50 "$work/fail.log"
		exit 1
	fi
}
# A patch that lets the input switch the scanner off does not pass.
detector=$scan/detect/betterleaks/betterleaks.go
cp $detector "$work/betterleaks.go"
sed -i '/WithAllowSignatures()/d' $detector
fails unit 1 TestAllowMarkersDoNotHideASecret
cp "$work/betterleaks.go" $detector
# Nor does a patch that scans only the decoded strings, which is about 3 times as fast.
cp $scan/scan.go "$work/scan.go"
sed -i '/Bytes: body, Source: "body"/d' $scan/scan.go
fails unit 1 "FAIL: TestOracleRules"
cp "$work/scan.go" $scan/scan.go
# The oracle refuses a tree with other versions or other tests.
sed -i 's|/betterleaks/v2 v2.*|/betterleaks/v2 v2.99.0|' go.mod
fails unit 70 "does not belong to this tree"
echo >>$scan/scan_test.go
fails microbench 70 "does not belong to this tree"
