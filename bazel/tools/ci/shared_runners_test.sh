#!/usr/bin/env bash
# Execute the workflow's actual guard and test blocks with argument-sensitive tools.
set -euo pipefail
tools="${BASH_SOURCE[0]%/*}"
tools="$(cd "$tools" && pwd)"
yaml="$tools/../../../buildbuddy.yaml"
tmp="$(mktemp -d "${TEST_TMPDIR:-/tmp}/shared-runners.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/work/bazel/tools/ci" "$tmp/work/bazel/sync" "$tmp/bin"
cp "$tools/ratchets.sh" "$tools/local-affected-test.sh" "$tmp/work/bazel/tools/ci/"
cat >"$tmp/work/bazel/sync/sync-all.sh" <<'EOF'
#!/usr/bin/env bash
set -eu
echo bazel-sync-all >>"$LOG"
exit "${SYNC_STATUS:-0}"
EOF
chmod +x "$tmp/work/bazel/sync/sync-all.sh"
mkdir -p "$tmp/work/bazel/tools/git"
printf '[[ "$*" == "--all frozen-base HEAD" ]]\n' >"$tmp/work/bazel/tools/git/check-commit-msg-ascii.sh"
awk '
    /base_ref="origin\/\$\{GIT_REPO_DEFAULT_BRANCH/ { capture=1 }
    /commit_format_drift\(\)/ { capture=0 }
    capture { sub(/^          /, ""); print }
' "$yaml" >"$tmp/guards"
awk '
    /# ---- 2\. tests / { capture=1; next }
    /# ---- 3\. deploy / { capture=0 }
    capture { sub(/^          /, ""); print }
' "$yaml" >"$tmp/tests"
[[ -s "$tmp/guards" && -s "$tmp/tests" ]]
cat >"$tmp/bin/git" <<'EOF'
#!/usr/bin/env bash
set -eu
printf 'git %s\n' "$*" >>"$LOG"
case "$*" in
    'diff --quiet frozen-base HEAD -- projects/factory/toolchain projects/factory/browser-comparison') exit "${BROWSER_INPUTS_CHANGED:-0}" ;;
    'archive HEAD projects/factory/toolchain projects/factory/browser-comparison bazel/tools package.json projects/jomcgi-site/web/package.json') echo browser-archive ;;
    'diff --quiet frozen-base HEAD -- projects/factory/chart/files/push-discovery.json') exit "${RECEIPT_CHANGED:-0}" ;;
    'diff --quiet frozen-base HEAD -- MODULE.bazel bazel/tools/http') exit "${HTTP_INPUTS_CHANGED:-0}" ;;
    'fetch origin main --quiet' | 'fetch --quiet origin refs/heads/release') ;;
    'rev-parse FETCH_HEAD') echo release-base ;;
    'merge-base origin/main HEAD')
        [[ "${MISSING_BASE:-0}" == 0 ]] || exit 8
        echo frozen-base ;;
    'ls-files --others --exclude-standard') ;;
    *) echo "unexpected git: $*" >&2; exit 99 ;;
esac
EOF
cat >"$tmp/bin/docker" <<'EOF'
#!/usr/bin/env bash
set -eu
[[ "$#" == 7 && "${*:1:6}" == 'run --rm -i alpine:3.22 sh -ec' ]]
[[ "$7" == *'bootstrap.sh --require-browser'* && "$7" == *'toolchain/browser_test.sh'* ]]
[[ "$(cat)" == browser-archive ]]
echo browser-test >>"$LOG"
exit "${BROWSER_STATUS:-0}"
EOF
cat >"$tmp/bin/python3" <<'EOF'
#!/usr/bin/env bash
set -eu
printf 'guard %s\n' "$*" >>"$LOG"
case "$1" in
    bazel/tools/ci/regression_probe.py) [[ $# == 2 && "$2" == frozen-base ]] && exit "${PROBE_STATUS:-0}" ;;
    bazel/tools/ci/pr_content_scan.py) [[ "$*" == "$1 frozen-base HEAD" || "$*" == "$1 release-base HEAD" ]] ;;
    ./bazel/tools/ci/check_state_machines.py) [[ $# == 1 ]] ;;
    ./bazel/tools/ci/chart_version_guard.py|./bazel/tools/ci/source_ratchet.py)
        [[ "$*" == "$1 frozen-base HEAD" ]] ;;
    *) exit 99 ;;
esac
[[ "${FAIL_GUARD:-}" != "${1##*/}" ]] || exit 7
EOF
cat >"$tmp/work/bazel/tools/ci/affected-targets.sh" <<'EOF'
#!/usr/bin/env bash
set -eu
printf 'selector %s\n' "$*" >>"$LOG"
[[ "$*" == 'frozen-base HEAD -- --config=ci' ]]
[[ "${SELECTOR_STATUS:-0}" == 0 ]] || exit "$SELECTOR_STATUS"
[[ -z "${PATTERNS:-}" ]] || printf '%s\n' "$PATTERNS"
EOF
cat >"$tmp/bin/bazel" <<'EOF'
#!/usr/bin/env bash
set -eu
if [[ "$1" == query ]]; then
    chart_tests='//projects/factory/chart:package_test //projects/home-cluster/platform/otel-collector/chart:collector_optin_test'
    [[ $# == 3 && "$2" == --config=ci && "$3" == "filter('^//projects/factory/.*[.]go$', deps(set($chart_tests)))" ]]
    echo chart-input-query >>"$LOG"
    printf '%s\n' "${CHART_GO_INPUT:-}"
    exit "${QUERY_STATUS:-0}"
fi
if [[ "$1" == run && "${3:-}" == //projects/home-cluster/platform/network-policy:consumer_dns_inventory ]]; then
    [[ $# == 5 && "$2" == --config=ci && "$4" == -- && "$5" == "$PWD/projects" ]]
    echo consumer-dns-inventory >>"$LOG"
    exit "${DNS_INVENTORY_STATUS:-0}"
fi
case "$*" in
    'test --config=ci --test_env=FACTORY_DISCOVERY_PROMOTION=1 --test_arg=-k --test_arg=guarded_promotion_matches_rendered_gateway //projects/home-cluster/platform/substrate/resources:resources_test')
        echo promotion >>"$LOG"; exit "${PROMOTION_STATUS:-0}" ;;
    'build --config=ci @goose//:amd64 @goose//:arm64 @goose//:tar_amd64 @goose//:tar_arm64')
        echo goose-build >>"$LOG"; exit "${GOOSE_BUILD_STATUS:-0}" ;;
    'test --config=ci //bazel/tools/http/test:archive_mode_test')
        echo archive-mode-test >>"$LOG"; exit 0 ;;
    'test --config=ci //projects/factory/chart:release_package_test //projects/home-cluster/platform/otel-collector/chart:release_collector_optin_test')
        echo release-chart-tests >>"$LOG"; exit "${RELEASE_CHART_STATUS:-0}" ;;
esac
if [[ "${2:-}" == '//...' ]]; then
    [[ "$*" == 'test //... --config=ci' ]]
    printf 'full //...\n' >>"$LOG"
else
    [[ $# == 3 && "$1" == test && "$2" == --config=ci && "$3" == --target_pattern_file=* ]]
    [[ "$(cat "${3#*=}")" == "$PATTERNS" ]]
    printf 'subset %s\n' "$PATTERNS" >>"$LOG"
fi
echo 'Executed 1 out of 1 test: 1 test passes.'
exit "${BAZEL_STATUS:-0}"
EOF
chmod +x "$tmp/bin/"* "$tmp/work/bazel/tools/ci/"*.sh
export PATH="$tmp/bin:$PATH" BUILD_WORKSPACE_DIRECTORY="$tmp/work" LOG="$tmp/log"
cd "$tmp/work"
run() {
	local expected="$1" actual=0
	: >"$LOG"
	bash -euc 'source "$1"; source "$2"; echo reached >>"$LOG"' bash "$tmp/guards" "$tmp/tests" >"$tmp/out" 2>&1 || actual=$?
	[[ "$actual" == "$expected" ]] || {
		cat "$tmp/out"
		echo "expected $expected got $actual"
		exit 1
	}
}
export GIT_BASE_BRANCH=main GIT_REPO_DEFAULT_BRANCH=main GIT_PR_NUMBER=7455 GIT_BRANCH=factory/test PATTERNS=//p:unit_test WRITE_BACK_ONLY=false
run 0
expected=$'git fetch origin main --quiet\ngit merge-base origin/main HEAD\nguard bazel/tools/ci/pr_content_scan.py frozen-base HEAD\nguard ./bazel/tools/ci/check_state_machines.py\nguard ./bazel/tools/ci/chart_version_guard.py frozen-base HEAD\nguard ./bazel/tools/ci/source_ratchet.py frozen-base HEAD\ngit diff --quiet frozen-base HEAD -- projects/factory/toolchain projects/factory/browser-comparison\nbazel-sync-all\nconsumer-dns-inventory\ngit diff --quiet frozen-base HEAD -- projects/factory/chart/files/push-discovery.json\nchart-input-query\ngit diff --quiet frozen-base HEAD -- MODULE.bazel bazel/tools/http\nguard bazel/tools/ci/regression_probe.py frozen-base\ngit ls-files --others --exclude-standard\nselector frozen-base HEAD -- --config=ci\nsubset //p:unit_test\nreached'
[[ "$(cat "$LOG")" == "$expected" ]]
echo 'PASS workflow PR frozen base, ordered guards and selective target-pattern file'
PROBE_STATUS=1 run 0
grep -qxF 'subset //p:unit_test' "$LOG"
RECEIPT_CHANGED=1 run 0
grep -qxF promotion "$LOG"
RECEIPT_CHANGED=1 PROMOTION_STATUS=3 run 3
[[ "$(tail -n 1 "$LOG")" == promotion ]]
CHART_GO_INPUT=//projects/factory/broker:main.go run 1
grep -qF 'Factory Go sources select a chart render test:' "$tmp/out"
[[ "$(tail -n 1 "$LOG")" == chart-input-query ]]
QUERY_STATUS=3 run 3
[[ "$(tail -n 1 "$LOG")" == chart-input-query ]]
BROWSER_INPUTS_CHANGED=1 run 0
grep -qxF browser-test "$LOG"
BROWSER_INPUTS_CHANGED=1 BROWSER_STATUS=3 run 3
[[ "$(tail -n 1 "$LOG")" == browser-test ]]
HTTP_INPUTS_CHANGED=1 run 0
[[ "$(cat "$LOG")" == *$'goose-build\narchive-mode-test\nguard bazel/tools/ci/regression_probe.py frozen-base\ngit ls-files --others --exclude-standard\nselector '* ]]
HTTP_INPUTS_CHANGED=1 GOOSE_BUILD_STATUS=3 run 3
[[ "$(tail -n 1 "$LOG")" == goose-build ]]
echo 'PASS HTTP input changes build goose before checking archive mode'
GIT_BASE_BRANCH=release run 0
grep -qxF 'git fetch --quiet origin refs/heads/release' "$LOG"
grep -qxF 'guard bazel/tools/ci/pr_content_scan.py release-base HEAD' "$LOG"
for guard in check_state_machines.py chart_version_guard.py source_ratchet.py; do
	FAIL_GUARD="$guard" run 7
	[[ "$(tail -n 1 "$LOG")" == guard*"$guard"* ]]
	! grep -qE 'selector|subset|reached' "$LOG"
done
echo 'PASS workflow each guard failure stops all subsequent work'
DNS_INVENTORY_STATUS=7 run 7
[[ "$(tail -n 1 "$LOG")" == consumer-dns-inventory ]]
MISSING_BASE=1 run 8
! grep -qE 'guard |selector|reached' "$LOG"
echo 'PASS workflow missing merge base stops guards and tests'
PATTERNS='' run 0
! grep -qE '^subset|^full' "$LOG"
grep -qF 'no Bazel targets affected' "$tmp/out"
BAZEL_STATUS=4 run 0
grep -qF 'affected targets contain no tests' "$tmp/out"
BAZEL_STATUS=3 run 3
! grep -qF reached "$LOG"
SELECTOR_STATUS=9 run 9
! grep -qE '^subset|^full|reached' "$LOG"
echo 'PASS workflow empty selection, exit 4, real Bazel failure and selector failure'
for route in queue main push fork-pr; do
	export GIT_PR_NUMBER=0 GIT_BRANCH=main
	case "$route" in
	queue) GIT_BRANCH=gh-readonly-queue/main/pr-7455 ;;
	push) GIT_BRANCH=feature ;;
	fork-pr) GIT_PR_NUMBER=7455 ;;
	esac
	run 0
	if [[ "$route" == fork-pr ]]; then
		grep -qxF 'subset //p:unit_test' "$LOG"
		! grep -qxF release-chart-tests "$LOG"
	else
		grep -qxF 'full //...' "$LOG"
		grep -qxF release-chart-tests "$LOG"
		if grep -qE 'selector|regression_probe\.py' "$LOG"; then
			echo "unexpected PR test selection on $route" >&2
			exit 1
		fi
		BAZEL_STATUS=4 run 4
		RELEASE_CHART_STATUS=3 run 3
		[[ "$(tail -n 1 "$LOG")" == release-chart-tests ]]
	fi
done
echo 'PASS queue/main/push full suite remains strict; fork main PR is selective'
# ratchets.sh itself rejects an absent/empty interface before starting a guard.
for args in absent empty; do
	: >"$LOG"
	status=0
	if [[ "$args" == absent ]]; then
		./bazel/tools/ci/ratchets.sh >"$tmp/out" 2>&1 || status=$?
	else
		./bazel/tools/ci/ratchets.sh '' HEAD >"$tmp/out" 2>&1 || status=$?
	fi
	[[ "$status" == 2 && ! -s "$LOG" ]]
done
echo 'PASS shared guard runner missing-base interface fails closed'
