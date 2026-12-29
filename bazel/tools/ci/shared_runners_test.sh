#!/usr/bin/env bash
# Runs ratchets.sh with stub guards: order, arguments and fail-closed exits.
set -euo pipefail
tools="$(cd "${BASH_SOURCE[0]%/*}" && pwd)"
tmp="$(mktemp -d "${TEST_TMPDIR:-/tmp}/shared-runners.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/work/bazel/tools/ci" "$tmp/work/bazel/tools/git" "$tmp/bin"
cp "$tools/ratchets.sh" "$tmp/work/bazel/tools/ci/"
cat >"$tmp/bin/python3" <<'EOF'
#!/usr/bin/env bash
[[ "$0" == */bin/python3 ]] || set -- "$0" "$@"
echo "$*" >>"$LOG"
[[ "${FAIL_GUARD:-}" != "${1##*/}" ]] || exit 7
EOF
cp "$tmp/bin/python3" "$tmp/work/bazel/tools/git/check-commit-msg-ascii.sh"
cp "$tmp/bin/python3" "$tmp/work/bazel/tools/ci/factory-node-controls.sh"
chmod +x "$tmp/bin/python3" "$tmp/work/bazel/tools/ci/ratchets.sh"
export PATH="$tmp/bin:$PATH" LOG="$tmp/log"
cd "$tmp/work"

# Arguments: wanted exit, wanted guard calls, arguments of ratchets.sh.
run() {
	local expected="$1" calls="$2" actual=0
	shift 2
	: >"$LOG"
	./bazel/tools/ci/ratchets.sh "$@" >"$tmp/out" 2>&1 || actual=$?
	if [[ "$actual" != "$expected" || "$(<"$LOG")" != "$calls" ]]; then
		cat "$tmp/out"
		echo "expected exit $expected, got $actual"
		diff <(echo "$calls") "$LOG" || true
		exit 1
	fi
}
guards=(
	"bazel/tools/git/check-commit-msg-ascii.sh --all frozen-base HEAD"
	"./bazel/tools/ci/check_state_machines.py"
	"./bazel/tools/ci/chart_version_guard.py frozen-base HEAD"
	"./bazel/tools/ci/source_ratchet.py frozen-base HEAD"
)
first() { printf '%s\n' "${guards[@]:0:$1}"; }

run 0 "$(first 4)" frozen-base HEAD
mkdir -p projects/home-cluster/nodes projects/home-cluster/platform/grafana
guards+=("bazel/tools/ci/factory-node-controls.sh" "bazel/tools/ci/dashboard_metrics.py")
run 0 "$(first 6)" frozen-base HEAD
echo 'PASS guards run in order with the base of the caller'

for i in "${!guards[@]}"; do
	guard="${guards[i]%% *}"
	FAIL_GUARD="${guard##*/}" run 7 "$(first $((i + 1)))" frozen-base HEAD
done
echo 'PASS each guard failure stops the later guards'

run 2 ""
run 2 "" '' HEAD
run 2 "" frozen-base ''
echo 'PASS a missing base or head stops all guards'
