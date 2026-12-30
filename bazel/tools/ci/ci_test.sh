#!/usr/bin/env bash
# Hermetic checks for bazel/tools/ci/ci (no git repo, no bb CLI required).
set -euo pipefail

CI_REL="bazel/tools/ci/ci"
CI=""
for candidate in \
	"${RUNFILES_DIR:-}/_main/${CI_REL}" \
	"${TEST_SRCDIR:-}/_main/${CI_REL}" \
	"${BASH_SOURCE[0]%/*}/ci"; do
	if [[ -f "$candidate" ]]; then
		CI="$(cd "${candidate%/*}" && pwd)/${candidate##*/}"
		break
	fi
done
if [[ -z "$CI" ]]; then
	echo "ERROR: cannot locate ci script" >&2
	exit 1
fi

BUILD_BUDDY=""
for candidate in \
	"${RUNFILES_DIR:-}/_main/buildbuddy.yaml" \
	"${TEST_SRCDIR:-}/_main/buildbuddy.yaml" \
	"${BASH_SOURCE[0]%/*}/../../..//buildbuddy.yaml"; do
	if [[ -f "$candidate" ]]; then
		BUILD_BUDDY="$(cd "${candidate%/*}" && pwd)/${candidate##*/}"
		break
	fi
done
if [[ -z "$BUILD_BUDDY" ]]; then
	echo "ERROR: cannot locate buildbuddy.yaml" >&2
	exit 1
fi

LOCAL_AFFECTED_TEST=""
for candidate in \
	"${RUNFILES_DIR:-}/_main/bazel/tools/ci/local-affected-test.sh" \
	"${TEST_SRCDIR:-}/_main/bazel/tools/ci/local-affected-test.sh" \
	"${BASH_SOURCE[0]%/*}/local-affected-test.sh"; do
	if [[ -f "$candidate" ]]; then
		LOCAL_AFFECTED_TEST="$(cd "${candidate%/*}" && pwd)/${candidate##*/}"
		break
	fi
done
if [[ -z "$LOCAL_AFFECTED_TEST" ]]; then
	echo "ERROR: cannot locate local-affected-test.sh" >&2
	exit 1
fi

AFFECTED_TARGETS="${LOCAL_AFFECTED_TEST%/*}/affected-targets.sh"
if [[ ! -f "$AFFECTED_TARGETS" ]]; then
	echo "ERROR: cannot locate affected-targets.sh" >&2
	exit 1
fi

PASS=0
FAIL=0
pass() {
	echo "PASS [$1]"
	PASS=$((PASS + 1))
}
fail() {
	echo "FAIL [$1]: $2"
	FAIL=$((FAIL + 1))
}

resource_requests="$(awk '
	$0 ~ /^  - name: "pr-checks"$/ { in_pr_checks = 1; next }
	in_pr_checks && $0 ~ /^  - name: / { exit }
	in_pr_checks && $0 ~ /^    resource_requests:$/ { in_resources = 1; next }
	in_resources && $0 ~ /^      [a-z]+:/ { parse_resource = 1 }
	in_resources && $0 ~ /^[[:space:]]*(#|$)/ { next }
	in_resources && !parse_resource { exit }
	in_resources {
		key = $1
		sub(/:$/, "", key)
		value = $2
		sub(/^"/, "", value)
		sub(/"$/, "", value)
		print key "=" value
		parse_resource = 0
	}
' "$BUILD_BUDDY")"

check_resource_parity() {
	local -a resource_properties=()
	while IFS= read -r property; do
		[[ -n "$property" ]] && resource_properties+=("$property")
	done < <(sed -n 's/^--runner_exec_properties=//p' "$1")

	# Record each drift with its specific cause, and do not stop at the first one.
	# The whole reason this test exists is that the drift is otherwise silent, so a
	# failure that only says "they do not match" leaves the reader doing by hand the
	# comparison the test just did.
	local -a drift=()

	while IFS='=' read -r yaml_key _; do
		case "$yaml_key" in
		'') ;;
		cpu | memory | disk) ;;
		*) drift+=("buildbuddy.yaml pr-checks declares resource_requests key '$yaml_key', which this test has no mapping for: add it here and pass it in cmd_test") ;;
		esac
	done <<<"$resource_requests"

	for yaml_key in cpu memory disk; do
		case "$yaml_key" in
		cpu) property="EstimatedCPU" ;;
		memory) property="EstimatedMemory" ;;
		disk) property="EstimatedFreeDiskBytes" ;;
		esac
		yaml_value="$(printf '%s\n' "$resource_requests" | awk -F= -v key="$yaml_key" '$1 == key { print $2 }')"
		ci_value=""
		for candidate in "${resource_properties[@]}"; do
			if [[ "${candidate%%=*}" == "$property" ]]; then
				ci_value="${candidate#*=}"
			fi
		done
		if [[ -z "$yaml_value" ]]; then
			drift+=("buildbuddy.yaml pr-checks declares no '$yaml_key' under resource_requests (parse failure, or the key was removed)")
		elif [[ -z "$ci_value" ]]; then
			drift+=("ci cmd_test passes no $property, but buildbuddy.yaml pr-checks declares $yaml_key: $yaml_value")
		elif [[ "$yaml_value" != "$ci_value" ]]; then
			drift+=("ci cmd_test passes $property=$ci_value, but buildbuddy.yaml pr-checks declares $yaml_key: $yaml_value")
		fi
	done

	for property in "${resource_properties[@]}"; do
		property_name="${property%%=*}"
		case "$property_name" in
		EstimatedCPU | EstimatedMemory | EstimatedFreeDiskBytes | EstimatedComputeUnits) ;;
		Estimated*)
			drift+=("ci cmd_test passes $property_name, which BuildBuddy does not recognise: it will silently fall back to the default rather than fail")
			;;
		esac
	done

	if [[ ${#drift[@]} -ne 0 ]]; then
		printf "%s\n" "${drift[@]}" >&2
		return 1
	fi
}

# Keep deployment folded into the required check. Action names are part of
# BuildBuddy's snapshot key, so accidentally restoring a separate deploy action
# would also restore duplicate main tests and disjoint snapshot state.
action_names="$(awk '
	$0 ~ /^  - name: / {
		name = $0
		sub(/^  - name: "/, "", name)
		sub(/"$/, "", name)
		print name
	}
' "$BUILD_BUDDY")"
if [[ "$action_names" == "pr-checks" ]]; then
	pass "buildbuddy_single_action"
else
	fail "buildbuddy_single_action" "expected only pr-checks, found: ${action_names//$'\n'/, }"
fi

pr_checks_shape="$(awk '
	$0 == "  - name: \"pr-checks\"" { in_action = 1 }
	in_action && $0 ~ /^  - name: / && $0 != "  - name: \"pr-checks\"" { exit }
	in_action { print }
' "$BUILD_BUDDY")"
if grep -q '^    timeout: "2h"$' <<<"$pr_checks_shape" &&
	grep -q '^    git_fetch_depth: 0$' <<<"$pr_checks_shape"; then
	pass "buildbuddy_pr_checks_runner_shape"
else
	fail "buildbuddy_pr_checks_runner_shape" "pr-checks must declare timeout 2h and git_fetch_depth 0"
fi

pr_checks_image="$(sed -n 's/^    container_image: "\(.*\)"$/\1/p' <<<"$pr_checks_shape")"

# Compare the runner image in a bb argument log with the image of pr-checks.
# BuildBuddy resolves an alias for workflows only (resolveImageAliases in its
# workflow service), so the image of each alias stands here.
check_image_parity() {
	local want="" got
	case "$pr_checks_image" in
	ubuntu-24.04) want="docker://gcr.io/flame-public/rbe-ubuntu24-04:latest" ;;
	docker://*) want="$pr_checks_image" ;;
	"")
		echo "buildbuddy.yaml pr-checks declares no container_image (parse failure, or the key was removed)" >&2
		return 1
		;;
	*)
		echo "buildbuddy.yaml pr-checks declares container_image '$pr_checks_image', which this test has no image for: add it here and in runner-resources.env" >&2
		return 1
		;;
	esac
	got="$(sed -n 's/^--container_image=//p' "$1")"
	if [[ -z "$got" ]]; then
		echo "ci cmd_test passes no --container_image, so bb remote uses its own default and not $want" >&2
		return 1
	fi
	if [[ "$got" != "$want" ]]; then
		echo "ci cmd_test passes --container_image=$got, but buildbuddy.yaml pr-checks runs on $want" >&2
		return 1
	fi
}

# The registry logins of pr-checks: from the ghcr.io login to the end of the
# optional docker.io login, without comments and blank lines. An empty default
# loses its colon, as in ci: pr_content_scan.py rejects the other form there.
pr_checks_logins="$(awk '
	/registry-login\.sh ghcr\.io/ { found = 1 }
	!found { next }
	{ sub(/^          /, ""); gsub(/:-[}]/, "-}") }
	/^[[:space:]]*(#|$)/ { next }
	{ print }
	/^fi$/ { exit }
' <<<"$pr_checks_shape")"

# Compare the script in a bb argument log with the logins of pr-checks and the
# Bazel commands in $2. The script is the last argument.
check_script_parity() {
	local want got
	if [[ -z "$pr_checks_logins" ]]; then
		echo "buildbuddy.yaml pr-checks logs in to no registry (parse failure, or the logins were removed)" >&2
		return 1
	fi
	want="--script=#!/usr/bin/env bash"$'\n'"set -euo pipefail"$'\n'"$pr_checks_logins"$'\n'"$2"
	got="$(sed -n '/^--script=/,$p' "$1")"
	if [[ "$got" != "$want" ]]; then
		echo "ci cmd_test sends a script that is not the pr-checks logins and the expected Bazel commands:" >&2
		diff <(printf '%s\n' "$want") <(printf '%s\n' "$got") >&2 || true
		return 1
	fi
}

if grep -Fq '[ -n "${GIT_BRANCH:-}" ]' <<<"$pr_checks_shape" &&
	grep -Fq '[ "${GIT_BRANCH:-}" = "${GIT_REPO_DEFAULT_BRANCH:-}" ]' <<<"$pr_checks_shape" &&
	grep -Fq '[ "${GIT_PR_NUMBER:-0}" = "0" ]' <<<"$pr_checks_shape"; then
	pass "buildbuddy_main_gate"
else
	fail "buildbuddy_main_gate" "main gate must require default-branch identity and a zero PR number"
fi

# Print the line number of the first line of pr-checks with this text.
line_of() {
	grep -nF -- "$1" <<<"$pr_checks_shape" | head -1 | cut -d: -f1 || true
}
guard_ln="$(line_of '[ "${GIT_PR_NUMBER:-0}" = "0" ]')"
publish_ln="$(line_of './bazel/images/push/push-changed.sh')"
write_back_ln="$(line_of './bazel/helm/write-back-versions.sh .chart-version-records --record-publication')"
if [[ -n "$guard_ln" && -n "$publish_ln" && -n "$write_back_ln" ]] &&
	((guard_ln < publish_ln && publish_ln < write_back_ln)) &&
	[[ "$(sed -n '/^    triggers:$/,/^    steps:$/p' <<<"$pr_checks_shape")" == $'    triggers:\n      push:\n        branches:\n          - "main"\n    steps:' ]]; then
	pass "buildbuddy_main_publish_branch"
else
	fail "buildbuddy_main_publish_branch" "only pushes to main may publish changed images and then write chart versions back"
fi

skip_ln="$(line_of '"chore(charts): publish"*)')"
login_ln="$(line_of 'registry-login.sh ghcr.io')"
if grep -Fq 'git log -1 --format=%s' <<<"$pr_checks_shape" &&
	[[ -n "$skip_ln" && -n "$login_ln" && "$skip_ln" -lt "$login_ln" ]] &&
	! grep -Fq '"style: auto-format"*' <<<"$pr_checks_shape"; then
	pass "buildbuddy_generated_commit_skip"
else
	fail "buildbuddy_generated_commit_skip" "only chart-version write-back heads may stop before the registry logins"
fi

package_test_ln="$(line_of '//projects/factory/chart:release_package_test')"
collector_test_ln="$(line_of '//projects/home-cluster/platform/otel-collector/chart:release_collector_optin_test')"
claude_seed_test_ln="$(line_of '//projects/factory/v2/seeds/claude:seed_image_test')"
codex_seed_test_ln="$(line_of '//projects/factory/v2/seeds/codex:seed_image_test')"
evaluator_seed_test_ln="$(line_of '//projects/factory/v2/seeds/evaluator:seed_image_test')"
replay_evaluator_seed_test_ln="$(line_of '//projects/factory/v2/seeds/replay-evaluator:seed_image_test')"
turn_agent_isolate_test_ln="$(line_of '//projects/factory/v2/turn-agent:turn-agent_isolate_test')"
if [[ -n "$package_test_ln" && -n "$collector_test_ln" && -n "$claude_seed_test_ln" && -n "$codex_seed_test_ln" && -n "$evaluator_seed_test_ln" && -n "$replay_evaluator_seed_test_ln" && -n "$turn_agent_isolate_test_ln" && -n "$publish_ln" ]] &&
	((package_test_ln < publish_ln && collector_test_ln < publish_ln && claude_seed_test_ln < publish_ln && codex_seed_test_ln < publish_ln && evaluator_seed_test_ln < publish_ln && replay_evaluator_seed_test_ln < publish_ln && turn_agent_isolate_test_ln < publish_ln)); then
	pass "buildbuddy_tests_before_publish"
else
	fail "buildbuddy_tests_before_publish" "pre-publish image tests (lines $package_test_ln, $collector_test_ln, $claude_seed_test_ln, $codex_seed_test_ln, $evaluator_seed_test_ln, $replay_evaluator_seed_test_ln, $turn_agent_isolate_test_ln) must precede publish (line $publish_ln)"
fi

if grep -q 'local affected-target feedback' "$CI" &&
	grep -q 'SKIP_REMOTE=1' "$CI" &&
	grep -q 'include-secrets=true' "$CI" &&
	grep -q 'ls-files --others --exclude-standard' "$CI"; then
	pass "header_docs"
else
	fail "header_docs" "missing usage/docs markers"
fi

if ! grep -q 'deleted_packages=bazel/tools/python' "$LOCAL_AFFECTED_TEST" &&
	grep -q -- '--config=ci' "$LOCAL_AFFECTED_TEST" &&
	grep -q -- '--script=' "$CI"; then
	pass "ci_affected_argv_locked"
else
	fail "ci_affected_argv_locked" "missing affected script mode or locked Test flags"
fi

for entrypoint in "$BUILD_BUDDY" "$CI" "$LOCAL_AFFECTED_TEST"; do
	if grep -qE -- '--test_tag_filters=.*(external|future)' "$entrypoint"; then
		fail "retired_bdd_exclusions_absent" "obsolete test tag filter in $entrypoint"
	else
		pass "retired_bdd_exclusions_absent:${entrypoint##*/}"
	fi
done

flag_ln=$(grep -n "unexpected flag" "$CI" | head -1 | cut -d: -f1)
bb_ln=$(grep -n "command -v bb" "$CI" | head -1 | cut -d: -f1)
if [[ -n "$flag_ln" && -n "$bb_ln" && "$flag_ln" -lt "$bb_ln" ]]; then
	pass "flags_before_bb"
else
	fail "flags_before_bb" "flag parse (line $flag_ln) must precede bb check (line $bb_ln)"
fi

if grep -qE '\*\.py\)' "$CI" && grep -qE '\*\.js' "$CI" && grep -qE '\*\.svelte' "$CI"; then
	pass "lint_extensions"
else
	fail "lint_extensions" "missing py/js/svelte cases"
fi

if grep -q 'need_generators' "$CI" && grep -q 'need_gazelle' "$CI" &&
	grep -q 'need_helm_deps' "$CI"; then
	pass "regen_helpers"
else
	fail "regen_helpers" "missing need_* helpers"
fi

TMP="${TEST_TMPDIR:-$(mktemp -d)}"
FAKE_ROOT="$TMP/ci-fake-root"
STUB_BIN="$TMP/ci-stub-bin"
mkdir -p "$FAKE_ROOT" "$STUB_BIN"
mkdir -p "$FAKE_ROOT/bazel/tools/ci"
cp "$LOCAL_AFFECTED_TEST" "$FAKE_ROOT/bazel/tools/ci/local-affected-test.sh"
cp "${CI%/*}/ratchets.sh" "${CI%/*}/runner-resources.env" "$FAKE_ROOT/bazel/tools/ci/"
mkdir -p "$FAKE_ROOT/bazel/tools/git"
cp "${CI%/*}/../git/check-commit-msg-ascii.sh" "$FAKE_ROOT/bazel/tools/git/"
(
	cd "$FAKE_ROOT"
	git init -q
	git config user.name fixture
	git config user.email fixture@example.invalid
	git commit -q --allow-empty -m base
	git update-ref refs/remotes/origin/main HEAD
	git commit -q --allow-empty -m "it’s ready…"
	git commit -q --allow-empty -m follow-up
	status=0
	"$CI" ratchet >"$TMP/title-check" 2>&1 || status=$?
	[[ "$status" == 1 ]]
	grep -F "U+2019 (RIGHT SINGLE QUOTATION MARK)" "$TMP/title-check" | grep -F "use ' instead"
	grep -F "U+2026 (HORIZONTAL ELLIPSIS)" "$TMP/title-check" | grep -F "use ... instead"
	grep -F "Reword commit $(git rev-parse HEAD~1 | cut -c1-8)" "$TMP/title-check"
	grep -F "Adding a new commit leaves the original title in history." "$TMP/title-check"
)

# Every Bazel call of pr-checks needs the generated module, image and Go BUILD
# files, so sync-all.sh runs before the first one.
sync_ln=$(grep -nF './bazel/sync/sync-all.sh' "$BUILD_BUDDY" | head -1 | cut -d: -f1 || true)
first_bazel_ln=$(grep -nE '^[[:space:]]+bazel ' "$BUILD_BUDDY" | head -1 | cut -d: -f1 || true)
if [[ -n "$sync_ln" && -n "$first_bazel_ln" && "$sync_ln" -lt "$first_bazel_ln" ]]; then
	pass "bazel_sync_before_first_bazel_call"
else
	fail "bazel_sync_before_first_bazel_call" "sync-all.sh (line $sync_ln) must precede first bazel call (line $first_bazel_ln)"
fi

cat >"$STUB_BIN/git" <<'EOF'
#!/usr/bin/env bash
if [[ "$1 ${2:-}" == "rev-parse --show-toplevel" ]]; then
	echo "$CI_FAKE_ROOT"
elif [[ "$*" == "rev-parse HEAD" ]]; then
	echo local-head
elif [[ "$1 ${2:-}" == "rev-list --count" ]]; then
	echo 2
elif [[ "$1" == "merge-base" ]]; then
	[[ -z "${MERGE_BASE_LOG:-}" ]] || printf '%s\n' "$*" >>"$MERGE_BASE_LOG"
	[[ "${FAIL_MERGE_BASE:-0}" == 0 ]] || exit 1
	echo resolved-merge-base
elif [[ "$1" == "diff" ]]; then
	printf '%s\n' "${CI_CHANGED_FILE:-}"
	for arg in "$@"; do
		if [[ "$arg" == --diff-filter=*D* ]]; then
			printf '%s\n' "${CI_DELETED_FILE:-}"
		fi
	done
fi
exit 0
EOF
chmod +x "$STUB_BIN/git"

cat >"$STUB_BIN/bb" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$BB_LOG"
cat "$BB_FIXTURE"
exit "${BB_STATUS:-0}"
EOF
chmod +x "$STUB_BIN/bb"

cat >"$STUB_BIN/python3" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$GUARD_LOG"
if [[ "${1##*/}" == "${FAIL_GUARD:-}" ]]; then
	exit 7
fi
EOF
chmod +x "$STUB_BIN/python3"

# Run the real regen entry point with a minimal PATH. A developer's installed
# helm or tools cache must not turn the missing-tool case into a false pass.
REGEN_BIN="$TMP/regen-bin"
HELM_BIN="$TMP/helm-bin"
mkdir -p "$REGEN_BIN" "$HELM_BIN" "$FAKE_ROOT/bazel/tools/format"
for tool in bash sed sort; do
	ln -s "$(command -v "$tool")" "$REGEN_BIN/$tool"
done
ln -s "$STUB_BIN/git" "$REGEN_BIN/git"
cat >"$HELM_BIN/helm" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
cat >"$FAKE_ROOT/bazel/tools/format/sync-helm-deps.sh" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' sync >>"$SYNC_LOG"
exit "${SYNC_STATUS:-0}"
EOF
chmod +x "$HELM_BIN/helm" "$FAKE_ROOT/bazel/tools/format/sync-helm-deps.sh"

run_regen_case() {
	local name="$1" changed="$2" helm="$3" sync_status="$4" expected_status="$5" expected_runs="$6"
	local deleted="${7:-}"
	local regen_path="$REGEN_BIN" actual_status=0 actual_runs=0
	[[ "$helm" != available ]] || regen_path="$HELM_BIN:$regen_path"
	if (cd "$FAKE_ROOT" && XDG_CACHE_HOME="$TMP/regen-cache" \
		PATH="$regen_path" CI_FAKE_ROOT="$FAKE_ROOT" CI_CHANGED_FILE="$changed" CI_DELETED_FILE="$deleted" \
		SYNC_LOG="$TMP/$name.sync" SYNC_STATUS="$sync_status" \
		"$CI" regen >"$TMP/$name.out" 2>&1); then
		actual_status=0
	else
		actual_status=$?
	fi
	if [[ -f "$TMP/$name.sync" ]]; then
		actual_runs=$(wc -l <"$TMP/$name.sync")
	fi
	if [[ "$actual_status" -eq "$expected_status" && "$actual_runs" -eq "$expected_runs" ]]; then
		pass "$name"
	else
		fail "$name" "exit=$actual_status syncs=$actual_runs: $(tr '\n' ' ' <"$TMP/$name.out")"
	fi
}

run_regen_case helm_chart_yaml projects/example/chart/Chart.yaml available 0 0 1
run_regen_case helm_chart_lock projects/example/chart/Chart.lock available 0 0 1
run_regen_case helm_tarball projects/example/chart/charts/library-1.0.0.tgz available 0 0 1
run_regen_case helm_root_yaml Chart.yaml available 0 0 1
run_regen_case helm_root_lock Chart.lock available 0 0 1
run_regen_case helm_root_tarball charts/library-1.0.0.tgz available 0 0 1
run_regen_case helm_shallow_lock example/Chart.lock available 0 0 1
run_regen_case helm_library_template projects/shared/helm/example/chart/templates/_a.tpl available 0 0 1
run_regen_case helm_library_values projects/shared/helm/example/chart/values.yaml available 0 0 1
run_regen_case helm_library_deleted "" available 0 0 1 projects/shared/helm/example/chart/templates/_a.tpl
run_regen_case helm_library_golden projects/shared/helm/example/goldens/a.yaml missing 0 0 0
run_regen_case helm_library_testdata projects/shared/helm/example/testdata/chart/values.yaml missing 0 0 0
run_regen_case helm_library_testdata_lock projects/shared/helm/example/testdata/chart/Chart.lock available 0 0 1
run_regen_case helm_chart_template projects/example/chart/templates/a.yaml missing 0 0 0
run_regen_case helm_deleted_lock "" available 0 0 1 projects/example/chart/Chart.lock
run_regen_case helm_deleted_tarball "" available 0 0 1 projects/example/chart/charts/library-1.0.0.tgz
run_regen_case helm_deleted_unrelated "" missing 0 0 0 tools/example.txt
run_regen_case helm_unrelated tools/example.txt missing 0 0 0
run_regen_case helm_missing projects/example/chart/Chart.lock missing 0 1 0
run_regen_case helm_sync_failure projects/example/chart/Chart.lock available 7 7 1
if grep -qF './bootstrap.sh' "$TMP/helm_missing.out" &&
	grep -qF 'helm' "$TMP/helm_missing.out"; then
	pass "helm_missing_bootstrap_hint"
else
	fail "helm_missing_bootstrap_hint" "missing helm/bootstrap diagnostic"
fi

# The real Git, because its rename detection hides the old path of a move.
MOVED_ROOT="$TMP/moved"
mkdir -p "$MOVED_ROOT/projects/shared/helm/example/chart/templates" "$MOVED_ROOT/bazel/tools/format"
cp "$FAKE_ROOT/bazel/tools/format/sync-helm-deps.sh" "$MOVED_ROOT/bazel/tools/format/"
echo 'a library template' >"$MOVED_ROOT/projects/shared/helm/example/chart/templates/_a.tpl"
(
	cd "$MOVED_ROOT"
	git init -q -b main
	git add .
	git -c user.name=ci -c user.email=ci@example.test commit -qm base
	git mv projects/shared/helm/example/chart/templates/_a.tpl projects/a.tpl
)
ln -sf "$(command -v git)" "$REGEN_BIN/git"
FAKE_ROOT="$MOVED_ROOT" CI_BASE_REF=main run_regen_case helm_library_moved "" available 0 0 1

cat >"$TMP/green_run" <<'EOF'
INFO: Analyzed 361 targets
Executed 3 out of 361 tests: 361 tests pass.
EOF
# Keep the hosted runner cases independent of host ports and inherited settings.
export CI_TEST_BACKEND=bb
unset CI_NATIVELINK_ENDPOINT
native_bin="$TMP/native-bin"
mkdir -p "$native_bin" "$FAKE_ROOT/bazel/sync"
cat >"$native_bin/uname" <<'EOF'
#!/usr/bin/env bash
if [[ "$1" == -s ]]; then echo "${OS:-Linux}"; else echo "${ARCH:-x86_64}"; fi
EOF
cat >"$native_bin/timeout" <<'EOF'
#!/usr/bin/env bash
exit "${PROBE_STATUS:-1}"
EOF
cat >"$native_bin/kubectl" <<'EOF'
#!/usr/bin/env bash
echo "$$ $KUBECONFIG $*" >"$TRACE.forward"
echo 'Forwarding from 127.0.0.1:43210 -> 50051'
exec sleep 30
EOF
cat >"$FAKE_ROOT/bazel/sync/sync-all.sh" <<'EOF'
#!/usr/bin/env bash
echo "sync ${NATIVELINK_ENDPOINT:-}" >>"$TRACE"
exit "${SYNC_STATUS:-0}"
EOF
cat >"$FAKE_ROOT/bazel/tools/ci/affected-targets.sh" <<'EOF'
#!/usr/bin/env bash
echo "query ${BAZEL##*/} $*" >>"$TRACE"
if [[ "${NO_CHANGES:-0}" == 1 ]]; then
	echo 'affected-targets: no changes, nothing to test' >&2
else
	echo //affected:test
fi
exit "${QUERY_STATUS:-0}"
EOF
cat >"$native_bin/bazel" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$TRACE"
for arg in "$@"; do
	if [[ "$arg" == --target_pattern_file=* ]]; then cat "${arg#*=}" >>"$TRACE"; fi
done
cat "$BB_FIXTURE"
exit "${TEST_STATUS:-0}"
EOF
chmod +x "$native_bin"/* "$FAKE_ROOT/bazel/sync/sync-all.sh" "$FAKE_ROOT/bazel/tools/ci/affected-targets.sh"

native_case() {
	local name="$1" want="$2" backend="$3" endpoint="$4" status=0
	shift 4
	TRACE="$TMP/$name.trace"
	export TRACE
	: >"$TRACE"
	HOME="$TMP/native-home" XDG_CACHE_HOME="$TMP/native-cache" PATH="${NATIVE_PATH:-$native_bin:$STUB_BIN:$PATH}" \
		CI_FAKE_ROOT="$FAKE_ROOT" CI_TEST_BACKEND="$backend" CI_NATIVELINK_ENDPOINT="$endpoint" \
		KUBECONFIG="$TMP/native-config" BB_LOG="$TRACE.bb" BB_FIXTURE="${FIXTURE:-$TMP/green_run}" \
		"$CI" test "$@" >"$TRACE.out" 2>&1 || status=$?
	if [[ "$status" == "$want" ]]; then
		pass "$name"
	else
		cat "$TRACE.out"
		fail "$name" "expected $want, got $status"
	fi
}
endpoint=grpc://example.invalid:50051
native_case forced_bb 0 bb "$endpoint" -- //pkg:test
grep -qx remote "$TRACE.bb"
native_case invalid_backend 2 invalid ""
grep -q CI_TEST_BACKEND "$TRACE.out"
OS=Darwin native_case mac_native 1 nativelink "$endpoint"
grep -q 'Linux amd64' "$TRACE.out"
ARCH=arm64 native_case arm_auto 0 auto "$endpoint"
grep -qx remote "$TRACE.bb"
native_case auto_closed 0 auto ""
grep -qx remote "$TRACE.bb"
PROBE_STATUS=0 native_case auto_open 0 auto "" -- //pkg:test
grep -qF -- '--remote_executor=grpc://127.0.0.1:50051' "$TRACE"
flags="test --config=nativelink --remote_executor=$endpoint --remote_cache=$endpoint --build_tests_only --test_output=errors --test_summary=short --test_tag_filters=-no-remote-exec,-manual,-no-nativelink"
for backend in auto nativelink; do
	ARCH=amd64 native_case "${backend}_explicit" 0 "$backend" "$endpoint" -- //pkg:a //pkg:b
	diff -u <(printf '%s\n' "sync $endpoint" "$flags //pkg:a //pkg:b") "$TRACE"
	native_case "${backend}_affected" 0 "$backend" "$endpoint"
	diff -u <(printf '%s\n' "sync $endpoint" "query bazel resolved-merge-base HEAD -- --config=nativelink --remote_cache=$endpoint" \
		"$flags --target_pattern_file=FILE" //affected:test) <(sed 's|--target_pattern_file=.*|--target_pattern_file=FILE|' "$TRACE")
done
# Node-1 can have only the bb wrapper. Exclude host Bazel installations.
wrapper_bin="$TMP/wrapper-bin"
mkdir -p "$wrapper_bin"
for tool in bash cat grep mktemp rm tee wc; do
	ln -s "$(command -v "$tool")" "$wrapper_bin/$tool"
done
ln -s "$native_bin/uname" "$wrapper_bin/uname"
ln -s "$STUB_BIN/git" "$wrapper_bin/git"
NATIVE_PATH="$wrapper_bin" native_case native_missing_bazel 1 nativelink "$endpoint"
grep -q 'bazel or bb' "$TRACE.out"
ln -s "$native_bin/bazel" "$wrapper_bin/bb"
NATIVE_PATH="$wrapper_bin" native_case native_bb_wrapper 0 auto "$endpoint"
grep -qF 'query bb resolved-merge-base HEAD' "$TRACE"
grep -qF "$flags --target_pattern_file=" "$TRACE"
NO_CHANGES=1 native_case native_empty 0 nativelink "$endpoint"
NO_CHANGES=1 CI_CHANGED_FILE=changed.sh native_case native_missed_changes 1 nativelink "$endpoint"
grep -qF 'nothing was verified' "$TRACE.out"
SYNC_STATUS=7 native_case native_sync_failure 7 nativelink "$endpoint"
QUERY_STATUS=8 native_case native_query_failure 8 nativelink "$endpoint"
TEST_STATUS=9 native_case native_test_failure 9 nativelink "$endpoint"
FIXTURE=/dev/null native_case native_missing_summary 1 nativelink "$endpoint"
grep -q '#4118' "$TRACE.out"
echo 'Executed 0 out of 2 tests: 2 tests pass.' >"$TMP/native-cached"
FIXTURE="$TMP/native-cached" native_case native_cached 0 nativelink "$endpoint"
grep -q '#5538' "$TRACE.out"
native_case missing_config 1 nativelink ""
grep -qF 'kubectl -n nativelink port-forward pod/nativelink-session-forward-0 50051:50051' "$TRACE.out"
touch "$TMP/native-config"
TEST_STATUS=7 native_case native_forward 7 nativelink ""
grep -qF -- '--remote_executor=grpc://127.0.0.1:43210 --remote_cache=grpc://127.0.0.1:43210' "$TRACE"
read -r pid forward_args <"$TRACE.forward"
[[ "$forward_args" == "$TMP/native-config -n nativelink port-forward pod/nativelink-session-forward-0 :50051" ]]
if kill -0 "$pid" 2>/dev/null; then fail native_forward "kubectl still running"; fi
native_case auto_forward 0 auto "" -- //pkg:test
grep -qF -- '--remote_executor=grpc://127.0.0.1:43210 --remote_cache=grpc://127.0.0.1:43210' "$TRACE"
read -r pid forward_args <"$TRACE.forward"
[[ "$forward_args" == "$TMP/native-config -n nativelink port-forward pod/nativelink-session-forward-0 :50051" ]]
if kill -0 "$pid" 2>/dev/null; then fail auto_forward "kubectl still running"; fi

# Use the same isolated CLI harness as NativeLink. ATE needs no local Bazel.
unset CI_ATE_REMOTE_SERVER ATE_REMOTE_SERVER CI_ATE_REMOTE_TOKEN ATE_REMOTE_TOKEN
unset ATE_CI_RUNNER_BIN CI_ATE_REMOTE_SESSION CI_ATE_REMOTE_REFRESH
ln -s "$(command -v mkfifo)" "$wrapper_bin/mkfifo"
ate_bin="$TMP/ate-bin"
mkdir -p "$ate_bin"
cat >"$ate_bin/ate-ci-runner" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$TRACE"
if [[ -n "${INTERRUPT:-}" ]]; then
	echo "$$" >"$TRACE.client"
	kill -s "$INTERRUPT" "$PPID"
	exec sleep 30
fi
cat "$BB_FIXTURE"
exit "${TEST_STATUS:-0}"
EOF
cat >"$ate_bin/kubectl" <<'EOF'
#!/usr/bin/env bash
echo "$$ $KUBECONFIG $*" >"$TRACE.forward"
if [[ "${FAIL_FORWARD:-0}" == 1 ]]; then
	echo "forward refused" >&2
	exit 1
fi
echo 'Forwarding from 127.0.0.1:43211 -> 8080'
exec sleep 30
EOF
chmod +x "$ate_bin"/*
ate_case() {
	local name="$1" want="$2"
	shift 2
	NATIVE_PATH="${ATE_PATH:-$ate_bin:$STUB_BIN:$PATH}" native_case "$name" "$want" ate "" "$@"
	[[ ! -f "$TRACE.bb" ]]
}
ate_command=(-- ./bazel/tools/ci/ate-remote-test.sh resolved-merge-base)
server=https://ate.example.invalid
CI_BASE_REF=origin/feature MERGE_BASE_LOG="$TMP/ate-base" CI_ATE_REMOTE_SERVER="$server" ate_case ate_affected 0
grep -qx 'merge-base origin/feature HEAD' "$TMP/ate-base"
diff -u <(printf '%s\n' exec --server "$server" --base origin/feature "${ate_command[@]}") "$TRACE"
[[ ! -f "$TRACE.forward" ]]

fixture_token=sample
ATE_CI_RUNNER_BIN="$ate_bin/ate-ci-runner" ATE_PATH="$wrapper_bin" CI_ATE_REMOTE_SERVER="$server" \
	ATE_REMOTE_SERVER=http://unused.invalid CI_ATE_REMOTE_TOKEN="$fixture_token" ATE_REMOTE_TOKEN="$server" \
	CI_ATE_REMOTE_SESSION=work-1 CI_ATE_REMOTE_REFRESH=1 ate_case ate_explicit 0 -- //pkg:a '//pkg:two words'
diff -u <(printf '%s\n' exec --server "$server" --base origin/main --token "$fixture_token" \
	--session work-1 --refresh "${ate_command[@]}" //pkg:a '//pkg:two words') "$TRACE"
if grep -qF "$fixture_token" "$TRACE.out"; then fail ate_explicit "logged the token"; fi
ATE_REMOTE_SERVER="$server" ATE_REMOTE_TOKEN="$fixture_token" TEST_STATUS=124 ate_case ate_cli_defaults 124
diff -u <(printf '%s\n' exec --server "$server" --base origin/main --token "$fixture_token" "${ate_command[@]}") "$TRACE"

CI_ATE_REMOTE_SERVER="$server" FIXTURE=/dev/null ate_case ate_missing_summary 1
grep -qF '#4118' "$TRACE.out"
printf '%s\n' 'affected-targets: no changes, nothing to test' \
	'ci-local-affected: no Bazel targets affected; skipping bazel test' >"$TMP/ate-empty"
CI_ATE_REMOTE_SERVER="$server" FIXTURE="$TMP/ate-empty" ate_case ate_empty 0
CI_ATE_REMOTE_SERVER="$server" FIXTURE="$TMP/ate-empty" CI_CHANGED_FILE=changed.sh ate_case ate_missed_changes 1
grep -qF 'nothing was verified' "$TRACE.out"
ATE_PATH="$wrapper_bin" ate_case ate_missing_client 1
grep -qF 'go install github.com/jomcgi-org/ate-ci-runner/cmd/ate-ci-runner@v0.8.0' "$TRACE.out"
grep -qF ATE_CI_RUNNER_BIN "$TRACE.out"
FAIL_MERGE_BASE=1 ate_case ate_missing_base 1
[[ ! -s "$TRACE" && ! -f "$TRACE.forward" ]]
grep -qF 'cannot find the merge base' "$TRACE.out"
FAIL_FORWARD=1 ate_case ate_forward_failure 1
[[ ! -s "$TRACE" ]]
grep -qF 'forward refused' "$TRACE.out"
grep -qF CI_ATE_REMOTE_SERVER "$TRACE.out"
for exit_code in 0 3 125; do
	TEST_STATUS="$exit_code" ate_case "ate_forward_$exit_code" "$exit_code"
	diff -u <(printf '%s\n' exec --server http://127.0.0.1:43211 --base origin/main "${ate_command[@]}") "$TRACE"
	read -r pid forward_args <"$TRACE.forward"
	[[ "$forward_args" == "$TMP/native-config -n ate-system port-forward pod/bazel-scaleset-ate-ci-runner-remote-0 :8080" ]]
	if kill -0 "$pid" 2>/dev/null; then fail ate_forward "kubectl still running"; fi
done
for signal in TERM INT; do
	want=143
	[[ "$signal" != INT ]] || want=130
	INTERRUPT="$signal" ate_case "ate_signal_$signal" "$want"
	read -r pid _ <"$TRACE.forward"
	if kill -0 "$pid" 2>/dev/null || kill -0 "$(cat "$TRACE.client")" 2>/dev/null; then
		fail "ate_signal_$signal" "left a process running"
	fi
done

cat >"$TMP/singular_green_run" <<'EOF'
INFO: Analyzed 1 target
Executed 1 out of 1 test: 1 test passes.
EOF
cat >"$TMP/no_affected_targets" <<'EOF'
ci-local-affected: no Bazel targets affected; skipping bazel test
EOF
cat >"$TMP/runner_saw_no_change" <<'EOF'
affected-targets: diffing 0123456789abcdef...HEAD
affected-targets: no changes, nothing to test
ci-local-affected: no Bazel targets affected; skipping bazel test
EOF
cat >"$TMP/action_failed" <<'EOF'
Command failed: exit status 1

Action failed: failed to set up git repo: exit status 1
Remote run completed at 2026-07-28 05:20:10 UTC
EOF
cat >"$TMP/missing_summary" <<'EOF'
INFO: Analyzed 361 targets
INFO: Build completed successfully, 361 total actions
EOF
cat >"$TMP/bb_failure" <<'EOF'
Executed 3 out of 361 tests: 361 tests pass.
EOF
cat >"$TMP/summary_reports_failures" <<'EOF'
//projects/foo:bar    FAILED in 0.4s
Executed 361 out of 361 tests: 358 tests pass, 3 fail locally.
EOF
{
	printf '\033[31mAction failed: failed to start remote runner\033[0m\n'
	printf '\033[31mCommand failed: exit status 1\033[0m\n'
} >"$TMP/ansi_prefixed_markers_caught"
cat >"$TMP/midline_marker_not_infra" <<'EOF'
INFO: Analyzed 5 targets
expected output: Command failed: exit status 1 (from fixture)
Executed 5 out of 5 tests: 5 tests pass.
EOF
cat >"$TMP/bb_status_3_propagates" <<'EOF'
Executed 5 out of 5 tests: 5 tests pass.
EOF
cat >"$TMP/duplicate_range_apk_download" <<'EOF'
WARNING: Download from https://packages.wolfi.dev/os/x86_64/erlang-27-27.3.4.2-r0.apk failed:
  UnrecoverableHttpException Multiple entries with same key: Range=[bytes=19853679-] and Range=[bytes=3585-55274638]
ERROR: no package
ERROR: Analysis of target '//projects/embervm/image:image_base_amd64' failed; build aborted
EOF
cat >"$TMP/red_run_with_runner_markers" <<'EOF'
Executed 10 out of 10 tests: 8 tests pass, 2 fail locally.
//projects/foo:bar FAILED in 2s
Command failed: exit status 3
Action failed: exit status 1
EOF
cat >"$TMP/singular_red_run_with_runner_markers" <<'EOF'
//projects/foo:bar    FAILED in 0.4s
Executed 1 out of 1 test: 1 fails locally.
Command failed: exit status 3
Action failed: exit status 1
EOF

cat >"$TMP/genrule_failed" <<'EOF'
ci-local-affected: running bazel test on 3 affected target(s)
ERROR: /repo/p/BUILD:9:8: Executing genrule //p:gen failed: (Exit 1)
FAILED: Build did NOT complete successfully
EOF
cat >"$TMP/executed_zero" <<'EOF'
ci-local-affected: running bazel test on 137 affected target(s)
affected-targets: 137 affected targets
Executed 0 out of 137 tests: 137 tests pass.
EOF

# Exercise bare ci, including lint/regen, with no changed files in the fake repo.
# Only the Python boundary is stubbed: guard logic has its own test suites.
run_guard_case() {
	local name="$1" base_ref="$2" skip_remote="$3" failed_guard="$4"
	local fail_base="$5" want_status="$6" expected_guards="$7"
	local output="$TMP/$name.out" got_status=0
	local guard_log="$TMP/$name.guards" base_log="$TMP/$name.base"
	local bb_log="$TMP/$name.bb.log"
	# Bare ci lints first: invariant records, then document bundles.
	if [[ -z "${8:-}" && "$failed_guard" != check_invariants.py ]]; then
		expected_guards="bazel/tools/format/document_bundles/check_bundles.py${expected_guards:+$'\n'$expected_guards}"
	fi
	if [[ "${8:-}" != ratchet ]]; then
		expected_guards="./bazel/tools/format/invariants/check_invariants.py --records-only${expected_guards:+$'\n'$expected_guards}"
	fi
	local -a command_args=()
	[[ -z "${8:-}" ]] || command_args+=("$8")
	: >"$guard_log"
	: >"$base_log"
	if (cd "$FAKE_ROOT" && XDG_CACHE_HOME="$TMP/$name-cache" \
		PATH="$STUB_BIN:$PATH" CI_FAKE_ROOT="$FAKE_ROOT" \
		CI_BASE_REF="$base_ref" SKIP_REMOTE="$skip_remote" \
		GUARD_LOG="$guard_log" MERGE_BASE_LOG="$base_log" \
		FAIL_GUARD="$failed_guard" FAIL_MERGE_BASE="$fail_base" \
		BB_FIXTURE="$TMP/green_run" BB_STATUS=0 BB_LOG="$bb_log" \
		"$CI" "${command_args[@]}" >"$output" 2>&1); then
		got_status=0
	else
		got_status=$?
	fi
	if [[ "$got_status" -eq "$want_status" ]]; then
		pass "$name status"
	else
		fail "$name status" "expected $want_status, got $got_status: $(tr '\n' ' ' <"$output")"
	fi
	if [[ "$(<"$guard_log")" == "$expected_guards" ]]; then
		pass "$name guard arguments and order"
	else
		fail "$name guard arguments and order" "expected [$expected_guards], got [$(<"$guard_log")]"
	fi
	local expected_base_calls=1
	[[ "$failed_guard" != check_invariants.py ]] || expected_base_calls=0
	# ci test resolves the base once more, for the runner.
	[[ "$want_status" != 0 || "$skip_remote" != 0 ]] || expected_base_calls=2
	if [[ "$(grep -cxF "merge-base ${base_ref:-origin/main} HEAD" "$base_log" || true)" == "$expected_base_calls" ]]; then
		pass "$name merge base"
	else
		fail "$name merge base" "expected $expected_base_calls resolution(s) for ${base_ref:-origin/main}: $(<"$base_log")"
	fi
	if [[ "$want_status" == 0 && "$skip_remote" == 0 ]]; then
		if [[ -s "$bb_log" ]]; then
			pass "$name remote reached"
		else
			fail "$name remote reached" "bb was not invoked"
		fi
	elif [[ ! -e "$bb_log" ]]; then
		pass "$name remote prevented"
	else
		fail "$name remote prevented" "bb must not run after a guard error or with SKIP_REMOTE=1"
	fi
}

run_guard_case invariant_failure "" 0 check_invariants.py 0 1 ""

guard_calls="./bazel/tools/ci/check_state_machines.py"
for skip in 0 1; do
	run_guard_case "registry_failure_${skip}" "" "$skip" check_state_machines.py 0 7 "$guard_calls"
done
for guard in chart_version_guard.py source_ratchet.py; do
	[[ -z "$guard_calls" ]] || guard_calls+=$'\n'
	guard_calls+="./bazel/tools/ci/$guard resolved-merge-base HEAD"
	for skip in 0 1; do
		run_guard_case "guard_failure_${guard}_${skip}" "" "$skip" "$guard" 0 7 "$guard_calls"
	done
done
# After ratchets.sh, ci ratchet checks invariant markers and runs the content
# scan against the same merge base.
scan_calls() {
	printf '%s\n%s\n%s' "$guard_calls" \
		"./bazel/tools/format/invariants/check_invariants.py --records-only --base resolved-merge-base --target $1" \
		"./bazel/tools/ci/pr_content_scan.py resolved-merge-base HEAD"
}
run_guard_case guards_default_base "" 0 "" 0 0 "$(scan_calls origin/main)"
run_guard_case explicit_ratchet "" 1 "" 0 0 "$(scan_calls origin/main)" ratchet
run_guard_case guards_custom_base origin/release 0 "" 0 0 "$(scan_calls origin/release)"
run_guard_case guards_skip_remote "" 1 "" 0 0 "$(scan_calls origin/main)"
run_guard_case content_scan_failure "" 0 pr_content_scan.py 0 7 "$(scan_calls origin/main)"
run_guard_case guards_missing_base origin/missing 0 "" 1 1 ""
if grep -qF 'ratchet: cannot find the merge base of origin/missing and HEAD' "$TMP/guards_missing_base.out"; then
	pass "missing base diagnostic"
else
	fail "missing base diagnostic" "missing fail-closed ratchet diagnostic"
fi

run_behavioral_case() {
	local name="$1"
	local fixture="$2"
	local bb_status="$3"
	local want_status="$4"
	local output="$TMP/$name.out"
	local home="$TMP/$name-home"
	local xdg_cache_home="$TMP/$name-xdg-cache"
	local got_status=0
	mkdir -p "$home" "$xdg_cache_home"

	if (cd "$FAKE_ROOT" && HOME="$home" XDG_CACHE_HOME="$xdg_cache_home" \
		PATH="$STUB_BIN:$PATH" CI_FAKE_ROOT="$FAKE_ROOT" \
		BB_FIXTURE="$fixture" BB_STATUS="$bb_status" BB_LOG="$TMP/$name.bb.log" \
		"$CI" test >"$output" 2>&1); then
		got_status=0
	else
		got_status=$?
	fi
	if [[ "$got_status" -eq "$want_status" ]]; then
		pass "$name"
	else
		fail "$name" "expected exit $want_status, got $got_status: $(tr '\n' ' ' <"$output")"
	fi
}

run_behavioral_case "green_run_passes" "$TMP/green_run" 0 0
# Compare sourced constants, emitted bb arguments and static YAML independently.
source "${CI%/*}/runner-resources.env"
if [[ "$resource_requests" == "cpu=$CI_RUNNER_CPU"$'\n'"memory=$CI_RUNNER_MEMORY"$'\n'"disk=$CI_RUNNER_DISK" ]] &&
	check_resource_parity "$TMP/green_run_passes.bb.log"; then
	pass "buildbuddy_resource_parity_runtime"
else
	fail "buildbuddy_resource_parity_runtime" "sourced values, YAML and emitted bb arguments must agree"
fi
sed 's/EstimatedCPU=8/EstimatedCPU=6/' "$TMP/green_run_passes.bb.log" >"$TMP/wrong-resources"
if check_resource_parity "$TMP/wrong-resources" >"$TMP/wrong-resources.out" 2>&1; then
	fail "resource_mismatch_control" "mismatch passed"
elif grep -qF 'EstimatedCPU=6' "$TMP/wrong-resources.out"; then
	pass "resource_mismatch_control"
else
	fail "resource_mismatch_control" "missing specific diagnostic"
fi
sed 's/EstimatedCPU=/EstimatedCPUs=/' "$TMP/green_run_passes.bb.log" >"$TMP/typo-resources"
if check_resource_parity "$TMP/typo-resources" >"$TMP/typo-resources.out" 2>&1; then
	fail "resource_typo_control" "unknown property passed"
elif grep -qF 'does not recognise' "$TMP/typo-resources.out" &&
	grep -qF 'passes no EstimatedCPU' "$TMP/typo-resources.out"; then
	pass "resource_typo_control"
else
	fail "resource_typo_control" "missing unknown-property or missing-property diagnostic"
fi
saved_requests="$resource_requests"
resource_requests+=$'\n'"accelerators=1"
if check_resource_parity "$TMP/green_run_passes.bb.log" >"$TMP/unknown-resource.out" 2>&1; then
	fail "unknown_yaml_resource_control" "unmapped YAML key passed"
elif grep -qF "key 'accelerators'" "$TMP/unknown-resource.out"; then
	pass "unknown_yaml_resource_control"
else
	fail "unknown_yaml_resource_control" "missing unmapped-key diagnostic"
fi
resource_requests="$saved_requests"

if check_image_parity "$TMP/green_run_passes.bb.log"; then
	pass "buildbuddy_image_parity_runtime"
else
	fail "buildbuddy_image_parity_runtime" "ci test must use the runner image of pr-checks"
fi
# Each control breaks one side of the comparison and expects its own message.
run_image_control() {
	local name="$1" log="$2" want="$3"
	local pr_checks_image="$4"
	if check_image_parity "$log" >"$TMP/$name.out" 2>&1; then
		fail "$name" "drift passed"
	elif grep -qF -- "$want" "$TMP/$name.out"; then
		pass "$name"
	else
		fail "$name" "missing specific diagnostic: $(<"$TMP/$name.out")"
	fi
}
sed 's/^\(--container_image=.*\)24-04/\122-04/' "$TMP/green_run_passes.bb.log" >"$TMP/wrong-image"
sed '/^--container_image=/d' "$TMP/green_run_passes.bb.log" >"$TMP/no-image"
run_image_control "image_mismatch_control" "$TMP/wrong-image" \
	"passes --container_image=docker://gcr.io/flame-public/rbe-ubuntu22-04:latest" "$pr_checks_image"
run_image_control "image_missing_control" "$TMP/no-image" "passes no --container_image" "$pr_checks_image"
run_image_control "image_yaml_change_control" "$TMP/green_run_passes.bb.log" \
	"pr-checks runs on docker://example.invalid/runner:1" "docker://example.invalid/runner:1"
run_image_control "image_yaml_alias_control" "$TMP/green_run_passes.bb.log" \
	"declares container_image 'ubuntu-26.04'" "ubuntu-26.04"
run_image_control "image_yaml_removed_control" "$TMP/green_run_passes.bb.log" "declares no container_image" ""

run_behavioral_case "singular_green_passes" "$TMP/singular_green_run" 0 0
run_behavioral_case "no_affected_targets_passes" "$TMP/no_affected_targets" 0 0
run_behavioral_case "runner_sees_no_change_either_passes" "$TMP/runner_saw_no_change" 0 0
CI_CHANGED_FILE=projects/example/a.go run_behavioral_case "unseen_change_caught" "$TMP/runner_saw_no_change" 0 1
CI_DELETED_FILE=projects/example/a.go run_behavioral_case "unseen_deletion_caught" "$TMP/runner_saw_no_change" 0 1
if grep -qF "the runner saw no changed file, but this checkout has 1 against origin/main" "$TMP/unseen_change_caught.out"; then
	pass "unseen_change_diagnosed"
else
	fail "unseen_change_diagnosed" "$(tr '\n' ' ' <"$TMP/unseen_change_caught.out")"
fi
run_behavioral_case "action_failed_caught" "$TMP/action_failed" 0 1
run_behavioral_case "missing_summary_caught" "$TMP/missing_summary" 0 1
run_behavioral_case "bb_failure_propagates" "$TMP/bb_failure" 1 1
run_behavioral_case "summary_reports_failures_caught" "$TMP/summary_reports_failures" 0 1
run_behavioral_case "ansi_prefixed_markers_caught" "$TMP/ansi_prefixed_markers_caught" 0 1
run_behavioral_case "midline_marker_not_infra" "$TMP/midline_marker_not_infra" 0 0
run_behavioral_case "bb_status_3_propagates" "$TMP/bb_status_3_propagates" 3 3
run_behavioral_case "genrule_failure_caught" "$TMP/genrule_failed" 0 1
run_behavioral_case "executed_zero_passes" "$TMP/executed_zero" 0 0

# A red build action must read as a red build, not as the #4118 infra arm.
if grep -qF "a build action failed" "$TMP/genrule_failure_caught.out" &&
	! grep -qF "no bazel test summary was found" "$TMP/genrule_failure_caught.out"; then
	pass "genrule_failure_reads_as_red"
else
	fail "genrule_failure_reads_as_red" \
		"$(tr '\n' ' ' <"$TMP/genrule_failure_caught.out")"
fi

# An affected run where every test was a cache hit gets the Executed-0 note.
if grep -qF "issue #5538" "$TMP/executed_zero_passes.out"; then
	pass "executed_zero_note"
else
	fail "executed_zero_note" "$(tr '\n' ' ' <"$TMP/executed_zero_passes.out")"
fi

if grep -qxF -- "--env=CI_BASE_REF=resolved-merge-base" "$TMP/green_run_passes.bb.log" &&
	grep -qxF -- "--env=CI_HEAD=local-head" "$TMP/green_run_passes.bb.log" &&
	grep -qxF -- "--env=CI_DEPTH=3" "$TMP/green_run_passes.bb.log" &&
	grep -qF -- "--script=#!/usr/bin/env bash" "$TMP/green_run_passes.bb.log" &&
	grep -qF -- "--config=ci" "$TMP/green_run_passes.bb.log" &&
	! grep -qxF "run" "$TMP/green_run_passes.bb.log"; then
	pass "default_uses_affected_runner"
else
	fail "default_uses_affected_runner" "args=$(tr '\n' ' ' <"$TMP/green_run_passes.bb.log")"
fi
# The branch history block of ci, then the shared script.
affected_commands="$(sed -n '/^if \[ "$(git rev-parse HEAD)" = "$CI_HEAD" \]/,/^EOF$/p' "$CI" | sed '$d')"$'\n'"$(cat "$LOCAL_AFFECTED_TEST")"
if check_script_parity "$TMP/green_run_passes.bb.log" "$affected_commands" &&
	grep -qxF -- '--runner_exec_properties=include-secrets=true' "$TMP/green_run_passes.bb.log"; then
	pass "exact_shared_script_and_secret_scope"
else
	fail "exact_shared_script_and_secret_scope" "embedded script or secret access changed"
fi
# //... reads images of private packages, so a run without the logins of
# pr-checks fails in analysis. Each control breaks one side.
run_login_control() {
	local name="$1" log="$2" want="$3"
	local pr_checks_logins="$4"
	if check_script_parity "$log" "$affected_commands" >"$TMP/$name.out" 2>&1; then
		fail "$name" "drift passed"
	elif grep -qF -- "$want" "$TMP/$name.out"; then
		pass "$name"
	else
		fail "$name" "missing specific diagnostic: $(<"$TMP/$name.out")"
	fi
}
sed '/registry-login\.sh ghcr\.io/d' "$TMP/green_run_passes.bb.log" >"$TMP/no-login"
run_login_control "login_missing_control" "$TMP/no-login" \
	"< printf '%s\n' \"\$GHCR_TOKEN\" | ./bazel/tools/ci/registry-login.sh ghcr.io jomcgi" "$pr_checks_logins"
run_login_control "login_yaml_change_control" "$TMP/green_run_passes.bb.log" \
	"registry-login.sh ghcr.io someone-else" "${pr_checks_logins/ghcr.io jomcgi/ghcr.io someone-else}"
run_login_control "login_yaml_removed_control" "$TMP/green_run_passes.bb.log" "logs in to no registry" ""

# Run the emitted script where bb remote runs it: a clone with one commit and no
# history. Git, local-affected-test.sh and affected-targets.sh are real here. The
# branch changes a file under bazel/, which selects //... without a query.
HOSTED="$TMP/hosted"
HOSTED_WORK="$HOSTED/work"
mkdir -p "$HOSTED/bin" "$HOSTED_WORK/bazel/tools/ci" "$HOSTED_WORK/bazel/sync"
cp "$STUB_BIN/bb" "$HOSTED/bin/bb"
cp "$LOCAL_AFFECTED_TEST" "$AFFECTED_TARGETS" "${CI%/*}/runner-resources.env" "$HOSTED_WORK/bazel/tools/ci/"
cat >"$HOSTED_WORK/bazel/tools/ci/registry-login.sh" <<'EOF'
#!/usr/bin/env bash
cat >/dev/null
EOF
cat >"$HOSTED_WORK/bazel/sync/sync-all.sh" <<'EOF'
#!/usr/bin/env bash
EOF
cat >"$HOSTED/bin/bazel" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$BAZEL_LOG"
EOF
chmod +x "$HOSTED/bin/bazel" "$HOSTED_WORK/bazel/tools/ci"/*.sh "$HOSTED_WORK/bazel/sync/sync-all.sh"

work_git() { git -C "$HOSTED_WORK" -c user.name=T -c user.email=t@example.invalid "$@"; }
work_commit() {
	mkdir -p "$HOSTED_WORK/${1%/*}"
	echo change >"$HOSTED_WORK/$1"
	work_git add -A
	work_git commit -q -m "$1"
}
git init -q --bare "$HOSTED/origin.git"
git init -q "$HOSTED_WORK"
work_git remote add origin "file://$HOSTED/origin.git"
work_git checkout -q -b feature
work_commit bazel/base.txt
work_git push -q origin feature:main
work_commit bazel/one.txt
work_commit bazel/two.txt
work_git push -q origin feature
# main moves on after the branch point.
work_git checkout -q -b later origin/main
work_commit bazel/later.txt
work_git push -q origin later:main
work_git checkout -q feature
(cd "$HOSTED_WORK" && XDG_CACHE_HOME="$HOSTED/cache" PATH="$HOSTED/bin:$PATH" \
	BB_FIXTURE="$TMP/green_run" BB_STATUS=0 BB_LOG="$HOSTED/bb.log" "$CI" test) >"$HOSTED/ci.out" 2>&1 ||
	fail "hosted_script_emitted" "$(tr '\n' ' ' <"$HOSTED/ci.out")"
sed -n '/^--script=/,$p' "$HOSTED/bb.log" | sed '1s/^--script=//' >"$HOSTED/script"

# Arguments: name, commit that the runner fetches, wanted exit, wanted output,
# and an optional variable that replaces an emitted one.
run_hosted_case() {
	local name="$1" commit="$2" want_status="$3" want_output="$4" override="${5:-CI_CASE=$1}"
	local runner="$HOSTED/$name" got_status=0
	local -a emitted=()
	mapfile -t emitted < <(sed -n 's/^--env=//p' "$HOSTED/bb.log")
	git init -q "$runner"
	git -C "$runner" remote add origin "file://$HOSTED/origin.git"
	git -C "$runner" fetch -q --depth=1 origin "$commit"
	git -C "$runner" checkout -q -b feature "$commit"
	work_git diff --binary "$commit" >"$runner.patch"
	[[ ! -s "$runner.patch" ]] || git -C "$runner" apply "$runner.patch"
	# The fixture login reads the token and drops it.
	(cd "$runner" && env -u BUILD_WORKSPACE_DIRECTORY "${emitted[@]}" "$override" GHCR_TOKEN="$name" \
		PATH="$HOSTED/bin:$PATH" BAZEL_LOG="$runner.bazel" bash "$HOSTED/script") >"$runner.out" 2>&1 || got_status=$?
	if [[ "$got_status" == "$want_status" ]] && grep -qF "$want_output" "$runner.out" &&
		[[ -e "$runner.bazel" || "$want_status" != 0 ]]; then
		pass "$name"
	else
		fail "$name" "exit=$got_status: $(tr '\n' ' ' <"$runner.out")"
	fi
}
hosted_tests="ci-local-affected: running bazel test on 1 affected target(s)"
run_hosted_case "pushed_branch_is_tested" "$(work_git rev-parse feature)" 0 "$hosted_tests"
run_hosted_case "local_branch_is_tested" "$(work_git rev-parse origin/main)" 0 "$hosted_tests"
run_hosted_case "short_history_is_red" "$(work_git rev-parse feature)" 1 \
	"ci: the runner has no history from HEAD to $(work_git merge-base origin/main feature)" CI_DEPTH=2

explicit_output="$TMP/explicit_target.out"
if (cd "$FAKE_ROOT" && HOME="$TMP/explicit-home" XDG_CACHE_HOME="$TMP/explicit-cache" \
	PATH="$STUB_BIN:$PATH" CI_FAKE_ROOT="$FAKE_ROOT" \
	BB_FIXTURE="$TMP/singular_green_run" BB_STATUS=0 BB_LOG="$TMP/explicit.bb.log" \
	"$CI" test -- //projects/example:test >"$explicit_output" 2>&1) &&
	check_script_parity "$TMP/explicit.bb.log" \
		"./bazel/sync/sync-all.sh"$'\n'"bazel test //projects/example:test --config=ci" &&
	check_image_parity "$TMP/explicit.bb.log"; then
	pass "explicit_target_override"
else
	fail "explicit_target_override" "args=$(tr '\n' ' ' <"$TMP/explicit.bb.log")"
fi

red_run_output="$TMP/red_run_diagnosed_as_red.out"
red_run_status=0
if (cd "$FAKE_ROOT" && HOME="$TMP/red_run_diagnosed_as_red-home" \
	XDG_CACHE_HOME="$TMP/red_run_diagnosed_as_red-xdg-cache" \
	PATH="$STUB_BIN:$PATH" CI_FAKE_ROOT="$FAKE_ROOT" \
	BB_FIXTURE="$TMP/red_run_with_runner_markers" BB_STATUS=0 "$CI" test \
	>"$red_run_output" 2>&1); then
	red_run_status=0
else
	red_run_status=$?
fi
if [[ "$red_run_status" -ne 0 ]] &&
	grep -qF "the run reported test failures, so this is a red run" "$red_run_output" &&
	! grep -qF "remote runner failed" "$red_run_output"; then
	pass "red_run_diagnosed_as_red"
else
	fail "red_run_diagnosed_as_red" "expected red-run diagnosis, got exit $red_run_status: $(tr '\n' ' ' <"$red_run_output")"
fi

singular_red_stderr="$TMP/singular_red_diagnosed.err"
singular_red_stdout="$TMP/singular_red_diagnosed.out"
singular_red_status=0
if (cd "$FAKE_ROOT" && HOME="$TMP/singular_red_diagnosed-home" \
	XDG_CACHE_HOME="$TMP/singular_red_diagnosed-xdg-cache" \
	PATH="$STUB_BIN:$PATH" CI_FAKE_ROOT="$FAKE_ROOT" \
	BB_FIXTURE="$TMP/singular_red_run_with_runner_markers" BB_STATUS=0 "$CI" test \
	>"$singular_red_stdout" 2>"$singular_red_stderr"); then
	singular_red_status=0
else
	singular_red_status=$?
fi
if [[ "$singular_red_status" -ne 0 ]] &&
	grep -qF "the run reported test failures, so this is a red run" "$singular_red_stderr" &&
	! grep -qF "remote runner failed" "$singular_red_stderr"; then
	pass "singular_red_diagnosed"
else
	fail "singular_red_diagnosed" "expected red-run diagnosis, got exit $singular_red_status: $(tr '\n' ' ' <"$singular_red_stderr")"
fi

duplicate_range_output="$TMP/duplicate_range_apk_download.out"
duplicate_range_status=0
if (cd "$FAKE_ROOT" && HOME="$TMP/duplicate_range_apk_download-home" \
	XDG_CACHE_HOME="$TMP/duplicate_range_apk_download-xdg-cache" \
	PATH="$STUB_BIN:$PATH" CI_FAKE_ROOT="$FAKE_ROOT" \
	BB_FIXTURE="$TMP/duplicate_range_apk_download" BB_STATUS=0 "$CI" test \
	>"$duplicate_range_output" 2>&1); then
	duplicate_range_status=0
else
	duplicate_range_status=$?
fi
duplicate_range_note="duplicate Range in apk download for https://packages.wolfi.dev/os/x86_64/erlang-27-27.3.4.2-r0.apk"
duplicate_range_note_line="$(grep -nF "$duplicate_range_note" "$duplicate_range_output" | cut -d: -f1 || true)"
duplicate_range_summary_line="$(grep -nF "no bazel test summary was found" "$duplicate_range_output" | cut -d: -f1 || true)"
if [[ "$duplicate_range_status" -eq 1 ]] &&
	grep -qF "$duplicate_range_note" "$duplicate_range_output" &&
	grep -qF "aborted before any test ran; re-running usually succeeds (issue #4849)" "$duplicate_range_output" &&
	[[ "$duplicate_range_note_line" -lt "$duplicate_range_summary_line" ]]; then
	pass "duplicate_range_apk_download_diagnosed"
else
	fail "duplicate_range_apk_download_diagnosed" "expected duplicate Range diagnosis before missing summary, got exit $duplicate_range_status: $(tr '\n' ' ' <"$duplicate_range_output")"
fi

# Run the whole script of buildbuddy.yaml. Only external commands and repository
# tools are stubs, and each one adds a line to the trace. Git diffs use real trees.
workflow_body="$TMP/workflow.sh"
awk '
    /^      - run: \|$/ { capture = 1; next }
    capture && /^          / { sub(/^          /, ""); print; next }
    capture && /^$/ { print; next }
    capture { exit }
' "$BUILD_BUDDY" >"$workflow_body"
publish_trace="login ghcr.io jomcgi
sync-all
bazel test --config=ci //projects/factory/chart:release_package_test //projects/home-cluster/platform/otel-collector/chart:release_collector_optin_test //projects/factory/v2/seeds/claude:seed_image_test //projects/factory/v2/seeds/codex:seed_image_test //projects/factory/v2/seeds/evaluator:seed_image_test //projects/factory/v2/seeds/replay-evaluator:seed_image_test //projects/factory/v2/turn-agent:turn-agent_isolate_test
push-changed
write-back-versions .chart-version-records --record-publication
python3 ./bazel/helm/mirror-chart.py push projects/service/chart-mirror.json
mirror-cilium-images true HEAD
cleanup"
real_git=$(command -v git)
# Arguments: scenario, wanted result (skip, publish or refuse).
run_workflow_case() {
	local scenario="$1" want="$2" root="$TMP/workflow-$1" rc=0 want_rc=0 want_trace=cleanup
	local project tool subject='chore(charts): publish 1 chart version(s)'
	# Not local: Bash drops local variables before the EXIT trap of a failed command.
	export TRACE="$root.trace"
	mkdir -p "$root/projects/service/chart" "$root/projects/service/deploy"
	"$real_git" -C "$root" init -q -b fixture
	"$real_git" -C "$root" config user.name author
	"$real_git" -C "$root" config user.email author@example.invalid
	printf 'version: 1.0.0\n' >"$root/projects/service/chart/Chart.yaml"
	printf 'targetRevision: 1.0.0\n' >"$root/projects/service/deploy/application.yaml"
	touch "$root/projects/service/chart-mirror.json"
	printf 'source\n' >"$root/source.py"
	# The destination must be new for Git's default rename detection to hide
	# source.py behind the allowed destination. This case catches that regression.
	[[ "$scenario" != rename-in ]] || rm "$root/projects/service/chart/Chart.yaml"
	"$real_git" -C "$root" add .
	"$real_git" -C "$root" commit -qm 'chore(charts): publish initial'
	case "$scenario" in
	app-only) printf 'targetRevision: 1.0.1\n' >"$root/projects/service/deploy/application.yaml" ;;
	empty | missing-parent) ;;
	rename-in) "$real_git" -C "$root" mv source.py projects/service/chart/Chart.yaml ;;
	rename-out) "$real_git" -C "$root" mv projects/service/chart/Chart.yaml outside.yaml ;;
	*) printf 'version: 1.0.1\n' >"$root/projects/service/chart/Chart.yaml" ;;
	esac
	case "$scenario" in
	qualifying) printf 'targetRevision: 1.0.1\n' >"$root/projects/service/deploy/application.yaml" ;;
	multi-project)
		mkdir -p "$root/projects/other/deploy"
		printf 'targetRevision: 1.0.1\n' >"$root/projects/other/deploy/application.yaml"
		;;
	mixed | handmade) printf 'changed\n' >"$root/source.py" ;;
	nested | nested-values | newline | space)
		project='nested/group/service'
		[[ "$scenario" != newline ]] || project=$'service\nother'
		[[ "$scenario" != space ]] || project='service other'
		mkdir -p "$root/projects/$project/chart" "$root/projects/$project/deploy"
		printf 'version: 1.0.1\n' >"$root/projects/$project/chart/Chart.yaml"
		case "$scenario" in
		nested) printf 'targetRevision: 1.0.1\n' >"$root/projects/$project/deploy/application.yaml" ;;
		nested-values) printf 'replicas: 2\n' >"$root/projects/$project/chart/values.yaml" ;;
		esac
		;;
	esac
	case "$scenario" in
	ordinary | handmade | dockerhub | fail-*) subject='chore: update chart' ;;
	formatter) subject='style: auto-format' ;;
	esac
	if [[ "$scenario" != missing-parent ]]; then
		"$real_git" -C "$root" add .
		"$real_git" -C "$root" commit -q --allow-empty -m "$subject"
	fi
	for tool in bazel/sync/sync-all.sh bazel/images/push/push-changed.sh bazel/helm/write-back-versions.sh bazel/helm/mirror-cilium-images.sh; do
		mkdir -p "$root/${tool%/*}"
		cat >"$root/$tool" <<'EOF'
#!/usr/bin/env bash
name=${0##*/}
name=${name%.sh}
echo "$name${*:+ $*}" >>"$TRACE"
[[ "${FAIL_TOOL:-}" != "$name" ]] || exit 7
EOF
	done
	# The login stub drains the piped token, so printf cannot race it.
	mkdir -p "$root/bazel/tools/ci"
	printf '#!/usr/bin/env bash\ncat >/dev/null\necho "login $*" >>"$TRACE"\n' >"$root/bazel/tools/ci/registry-login.sh"
	chmod +x "$root"/bazel/{sync,images/push,helm,tools/ci}/*.sh
	: >"$TRACE"
	set +e
	(
		cd "$root" || exit 99
		unset DOCKERHUB_TOKEN DOCKERHUB_USERNAME
		export GIT_BRANCH=main GIT_REPO_DEFAULT_BRANCH=main GIT_PR_NUMBER=0 GHCR_TOKEN="$scenario"
		case "$scenario" in
		pr-main) GIT_PR_NUMBER=7 ;;
		queue) GIT_BRANCH=gh-readonly-queue/main/pr-7 ;;
		feature) GIT_BRANCH=feature ;;
		missing-branch) unset GIT_BRANCH ;;
		missing-default) unset GIT_REPO_DEFAULT_BRANCH ;;
		missing-both) unset GIT_BRANCH GIT_REPO_DEFAULT_BRANCH ;;
		dockerhub) export DOCKERHUB_TOKEN="$scenario" DOCKERHUB_USERNAME=user ;;
		esac
		git() {
			[[ "$1 $2" != 'remote set-url' ]] || return 0
			if [[ "$1" == diff ]]; then
				case "$scenario" in
				diff-failure) return 9 ;;
				partial-diff)
					printf 'projects/service/chart/Chart.yaml\0'
					return 9
					;;
				esac
			fi
			"$real_git" "$@"
		}
		bazel() {
			echo "bazel $*" >>"$TRACE"
			[[ "${FAIL_TOOL:-}" != bazel ]]
		}
		python3() { echo "python3 $*" >>"$TRACE"; }
		df() { :; }
		du() { :; }
		rm() {
			if [[ "$*" == *sandbox_stash* ]]; then echo cleanup >>"$TRACE"; else command rm "$@"; fi
		}
		# shellcheck source=/dev/null # Workflow excerpt generated by this fixture.
		source "$workflow_body"
	) >"$root.out" 2>&1
	rc=$?
	set -e
	case "$want" in
	publish) want_trace="$publish_trace" ;;
	refuse) want_rc=1 ;;
	esac
	case "$scenario" in
	dockerhub) want_trace="${want_trace/jomcgi/jomcgi$'\n'login docker.io user}" ;;
	fail-*)
		# The trace stops at the failed command, and cleanup still runs.
		want_rc=7
		[[ "$FAIL_TOOL" != bazel ]] || want_rc=1
		want_trace="$(sed "/^$FAIL_TOOL/q" <<<"$publish_trace")"$'\ncleanup'
		;;
	esac
	if [[ "$rc" == "$want_rc" && "$(<"$TRACE")" == "$want_trace" ]] &&
		{ [[ "$want" != refuse ]] || grep -q '^ERROR: .*default branch only' "$root.out"; }; then
		pass "workflow_${scenario}_$want"
	else
		fail "workflow_${scenario}_$want" "exit=$rc trace: $(<"$TRACE") output: $(<"$root.out")"
	fi
}
for scenario in qualifying chart-only app-only multi-project nested; do
	run_workflow_case "$scenario" skip
done
for scenario in mixed empty missing-parent diff-failure partial-diff rename-in rename-out nested-values newline space ordinary handmade formatter dockerhub; do
	run_workflow_case "$scenario" publish
done
for scenario in pr-main queue feature missing-branch missing-default missing-both; do
	run_workflow_case "$scenario" refuse
done
for tool in sync-all bazel push-changed write-back-versions; do
	FAIL_TOOL="$tool" run_workflow_case "fail-$tool" publish
done

echo "--- $PASS passed, $FAIL failed ---"
[[ $FAIL -eq 0 ]]
