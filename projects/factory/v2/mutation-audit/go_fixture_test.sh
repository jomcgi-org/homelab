#!/usr/bin/env bash
set -euo pipefail

runner=$1 mutator=$2 go=$3
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/go-audit.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/tree" "$work/opt/fixture"
# Use the registered SDK, including its runfiles, without a module download.
(cd "$(dirname "$go")/.." && pwd) >"$work/opt/fixture/goroot"
cat >"$work/opt/fixture/gate" <<'EOF'
#!/bin/sh
set -eu
GOROOT=$(cat "$ORACLE_ROOT/opt/fixture/goroot")
export GOROOT GOCACHE="$ORACLE_ROOT/cache" CGO_ENABLED=0 GOENV=off
"$GOROOT/bin/go" build -o "$TMPDIR/less" less.go judge.go
"$TMPDIR/less"
EOF
chmod +x "$work/opt/fixture/gate"
cat >"$work/tree/experiment.yaml" <<'EOF'
schema: experiment_contract_v1
editable_paths: [less.go]
correctness_gate:
  timeout_s: 120
  checks:
    - { name: unit, cmd: /opt/fixture/gate unit }
EOF
cat >"$work/tree/less.go" <<'EOF'
package main
func less(x, y int) bool {
	return x < y
}
EOF
cat >"$work/tree/judge.go" <<'EOF'
package main
func main() {
	if !less(1, 2) { panic("one is less than two") }
}
EOF
audit=("$runner" --mutator="$mutator" --root="$work/tree" --oracle-root="$work" experiment.yaml)

# The weak test passes if < changes to <=. Only the equal case distinguishes them.
for run in 1 2; do
	status=0
	"${audit[@]}" >"$work/$run" || status=$?
	[[ $status == 1 ]]
	grep -F 'surviving less.go:3:11:comparison:' "$work/$run"
	grep -F '"<" -> "<="' "$work/$run"
done
cmp "$work/1" "$work/2"
sed -i '/^func main()/a\	if less(3, 3) { panic("equal inputs") }' "$work/tree/judge.go"
"${audit[@]}" >"$work/strong"
grep -F 'less.go killed=1 surviving=0 accepted=0 not_compiled=0 not_run=0' "$work/strong"

# Go rejects subtraction of strings before the test can run.
echo 'func join(a, b string) string { return a + b }' >>"$work/tree/less.go"
"${audit[@]}" >"$work/build"
grep -F 'less.go killed=1 surviving=0 accepted=0 not_compiled=1 not_run=0' "$work/build"
