#!/usr/bin/env bash
# Tests for affected-targets.sh
set -euo pipefail

SCRIPT=""
for candidate in \
	"${RUNFILES_DIR:-}/_main/bazel/tools/ci/affected-targets.sh" \
	"${TEST_SRCDIR:-}/_main/bazel/tools/ci/affected-targets.sh" \
	"${BASH_SOURCE[0]%/*}/affected-targets.sh"; do
	if [[ -f "$candidate" ]]; then
		SCRIPT="$(cd "${candidate%/*}" && pwd)/${candidate##*/}"
		break
	fi
done
if [[ -z "$SCRIPT" ]]; then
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

# Set up temporary test environment
TMP="${TEST_TMPDIR:-$(mktemp -d)}"
FAKE_BAZEL="$TMP/bazel"
WORK="$TMP/work"
mkdir -p "$WORK"

# Create a fake bazel command
mkdir -p "$(dirname "$FAKE_BAZEL")"
cat >"$FAKE_BAZEL" <<'EOFBAZEL'
#!/usr/bin/env bash
log_file="${BAZEL_LOG_FILE:-}"
if [[ -n "$log_file" ]]; then
	printf '%s\n' "$@" >> "$log_file"
fi
if [[ -n "${BAZEL_SLEEP:-}" ]]; then sleep "$BAZEL_SLEEP"; fi
# Real bazel chatters on stderr; none of it may be parsed as a label.
echo "WARNING: fake bazel noise" >&2
echo "Loading: 0 packages loaded" >&2

# Look for "query" to identify this as a bazel query
for arg in "$@"; do
	if [[ "$arg" =~ ^set\( ]]; then
		# Label existence probe: extract labels from the set() call and output them
		# Format: set("//pkg:label1" "//pkg:label2" ...). Real bazel needs those
		# quotes because its query lexer treats characters like + as operators;
		# it strips them before resolving the label, so this must too.
		labels="${arg#set(}"
		labels="${labels%)}"
		labels="${labels//\"/}"
		if [[ "$arg" == *'"//p:notes.md"'* ]]; then
			echo "${PROBE_TIMESTAMP:-}ERROR: Skipping '//p:notes.md': no such target '//p:notes.md': target 'notes.md' not declared in package 'p'; however, a source file of this name exists." >&2
			echo "${PROBE_TIMESTAMP:-}WARNING: --keep_going specified, ignoring errors. Results may be inaccurate" >&2
			[[ -z "${BROKEN_PACKAGE:-}" ]] || echo "${PROBE_TIMESTAMP:-}ERROR: error loading package 'p'" >&2
			exit 3
		fi
		[[ -n "$labels" ]] && printf '%s\n' $labels
		exit "${BAZEL_SET_EXIT:-0}"
	elif [[ "$arg" == *"rdeps("* ]]; then
		# Apply the query's tag exclusion to the source's fixture target.
		if [[ -n "${FIXTURE_SOURCE:-}" && "$arg" == *"//p:$FIXTURE_SOURCE.sh"* ]]; then
			attr='except attr\(tags, "([^"]+)",'
			if [[ "$arg" =~ $attr ]]; then
				pattern=${BASH_REMATCH[1]}
				[[ "$FIXTURE_TAGS" =~ $pattern ]] && exit 0
			fi
			echo "//p:${FIXTURE_SOURCE}_test"
		fi
		# Test-universe query: output fixture if provided
		if [[ -n "${BAZEL_RDEPS_OUTPUT:-}" && -f "${BAZEL_RDEPS_OUTPUT}" ]]; then
			cat "${BAZEL_RDEPS_OUTPUT}"
		fi
		exit "${BAZEL_RDEPS_EXIT:-0}"
	fi
done
exit 0
EOFBAZEL
chmod +x "$FAKE_BAZEL"

run_test() {
	local name="$1" setup="$2"
	local repo="$WORK/$name"
	rm -rf "$repo"
	mkdir -p "$repo"
	cd "$repo"

	git init -q .
	git config user.email "t@x"
	git config user.name "T"

	$setup

	local out="$TMP/$name.out" err="$TMP/$name.err" log="$TMP/$name.log"
	rm -f "$log"
	local rc=0
	BAZEL="$FAKE_BAZEL" BAZEL_LOG_FILE="$log" "$SCRIPT" "origin/main" "HEAD" >"$out" 2>"$err" || rc=$?
	if [[ "$name" != broken_probe && $rc -ne 0 ]]; then
		fail "$name" "unexpected exit $rc"
	else
		check_$name "$out" "$err" "$log" "$rc"
	fi
}

# Test 1: a package BUILD file maps to every target in its package
setup_build_chg() {
	mkdir -p p
	echo "" >p/BUILD
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "x" >p/BUILD
}

check_build_chg() {
	if [[ "$(cat "$1")" == "//..." ]]; then
		fail "BUILD_package" "fell back to //..."
	elif ! grep -q 'rdeps(.*set("//p:\*" ))' "$3"; then
		fail "BUILD_package" "rdeps query lacks //p:*: $(cat "$3")"
	elif grep -q '^set(' "$3"; then
		fail "BUILD_package" "probed a package pattern: $(cat "$3")"
	elif ! grep -Fxq '//p:all' "$1"; then
		fail "BUILD_package" "edited package not built: $(cat "$1")"
	else
		pass "BUILD_package"
	fi
}

# A moved BUILD file dissolves its old package: git must not pair it as a
# rename, so the deleted-file fallback runs the full suite.
setup_moved_build() {
	mkdir -p a/p a/q
	echo "" >a/BUILD
	echo "" >a/p/BUILD
	echo "x" >a/p/lib.py
	git add .
	git commit -q -m "base"
	git branch origin/main
	git mv a/p/BUILD a/q/BUILD
	git commit -q -m "move"
}
check_moved_build() {
	[[ "$(cat "$1")" == "//..." ]] && pass "moved_BUILD_fallback" || fail "moved_BUILD_fallback" "$(cat "$1")"
}

# The root BUILD file holds directives for every package: still the full gate
setup_root_build_chg() {
	echo "" >BUILD
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "x" >BUILD
}
check_root_build_chg() {
	[[ "$(cat "$1")" == "//..." ]] && pass "root_BUILD_fallback" || fail "root_BUILD_fallback" "$(cat "$1")"
}

# A new package takes files from its parent, so both packages are queried
setup_new_package() {
	mkdir -p a/b
	echo "" >a/BUILD
	echo "x" >a/b/lib.py
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "" >a/b/BUILD
	git add a/b/BUILD
}
check_new_package() {
	if grep -qF '"//a:*"' < <(grep 'rdeps(' "$3") && grep -qF '"//a/b:*"' < <(grep 'rdeps(' "$3"); then
		pass "new_package"
	else
		fail "new_package" "$(cat "$3")"
	fi
}

# A BUILD edit that breaks a dependent package must not drop its tests
setup_build_load_error() {
	setup_build_chg
	echo "//p:p_test" >"$TMP/build_load_error.rdeps"
	export BAZEL_RDEPS_OUTPUT="$TMP/build_load_error.rdeps" BAZEL_RDEPS_EXIT=3
}
check_build_load_error() {
	unset BAZEL_RDEPS_OUTPUT BAZEL_RDEPS_EXIT
	[[ "$(cat "$1")" == "//..." ]] && pass "build_load_error" || fail "build_load_error" "$(cat "$1")"
}

setup_new_shell_script() {
	git commit -q --allow-empty -m base
	git branch origin/main
	printf '#!/bin/sh\n' >'new script.sh'
	git add 'new script.sh'
}
check_new_shell_script() {
	grep -Fxq '//bazel/tools/ci:shellcheck_test' "$1" && pass new_shell_script || fail new_shell_script "$(cat "$1")"
}

# Test 2: Root package label //:file
setup_root_label() {
	echo "" >BUILD
	echo "x" >tool.py
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "y" >tool.py
}

check_root_label() {
	grep -q "^set(.*//:tool.py" "$3" && pass "root_label" || fail "root_label" "$(cat "$3")"
}

# Test 3: Deleted file is fallback
setup_deleted() {
	mkdir -p p
	echo "" >p/BUILD
	echo "x" >p/old.py
	git add .
	git commit -q -m "base"
	git branch origin/main
	rm p/old.py
	git add p/old.py
}

check_deleted() {
	[[ "$(cat "$1")" == "//..." ]] && pass "deleted_fallback" || fail "deleted_fallback" "$(cat "$1")"
}

setup_deleted_factory_go() {
	mkdir -p projects/factory/broker
	touch projects/factory/broker/{BUILD,worker.go}
	git add .
	git commit -qm base
	git branch origin/main
	git rm -q projects/factory/broker/worker.go
}
check_deleted_factory_go() {
	[[ "$(cat "$1")" == "//..." ]] && pass deleted_factory_go || fail deleted_factory_go "$(cat "$1")"
}

# Test 4: rdeps failure fallback
setup_rdeps_fail() {
	mkdir -p p
	echo "" >p/BUILD
	echo "x" >p/f.py
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "y" >p/f.py
}

check_rdeps_fail() {
	[[ "$(cat "$1")" == "//..." ]] && pass "rdeps_fail_fallback" || fail "rdeps_fail_fallback" "got $(cat "$1")"
}

# Fallback set: a file under bazel/, a lockfile, a .bzl
setup_bazel_dir() {
	mkdir -p bazel/tools p
	echo "" >p/BUILD
	echo "x" >bazel/tools/x.sh
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "y" >bazel/tools/x.sh
}
check_bazel_dir() {
	[[ "$(cat "$1")" == "//..." ]] && pass "bazel_dir_fallback" || fail "bazel_dir_fallback" "$(cat "$1")"
}
setup_lockfile() {
	mkdir -p p
	echo "" >p/BUILD
	echo "x" >p/requirements.lock
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "y" >p/requirements.lock
}
check_lockfile() {
	[[ "$(cat "$1")" == "//..." ]] && pass "lockfile_fallback" || fail "lockfile_fallback" "$(cat "$1")"
}
setup_bzl() {
	mkdir -p p
	echo "" >p/BUILD
	echo "x" >p/defs.bzl
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "y" >p/defs.bzl
}
check_bzl() {
	[[ "$(cat "$1")" == "//..." ]] && pass "bzl_fallback" || fail "bzl_fallback" "$(cat "$1")"
}

# rdeps --keep_going exit 3 with EMPTY output must fall back, never fail open
setup_rdeps_empty3() { setup_rdeps_fail; }
check_rdeps_empty3() {
	[[ "$(cat "$1")" == "//..." ]] && pass "rdeps_exit3_empty_fallback" || fail "rdeps_exit3_empty_fallback" "got '$(cat "$1")'"
}

# Keep defensive filtering for rules_py venv helper targets (<py_test>.venv).
setup_venv() { setup_rdeps_fail; }
check_venv() {
	local got
	got="$(cat "$1" | tr '\n' ' ' | sed 's/ *$//')"
	if [[ "$got" == "//p:chart_test //p:other_lib" ]]; then
		pass "venv_targets_dropped"
	else
		fail "venv_targets_dropped" "got '$got'"
	fi
}

# stderr noise from the fake bazel never leaks into stdout or the rdeps query
setup_noise() { setup_rdeps_fail; }
check_noise() {
	if grep -q "WARNING" "$1" || grep -q "Loading" "$3"; then
		fail "stderr_not_parsed" "noise leaked: stdout=$(cat "$1")"
	else
		pass "stderr_not_parsed"
	fi
}

# The affected query must use the global test dependency closure.
setup_test_universe() { setup_rdeps_fail; }
check_test_universe() {
	local query
	query="$(grep 'let all_tests = ' "$3" || true)"
	if [[ "$query" == *'tests(//...)'* ]] &&
		[[ "$query" == *'tests(rdeps(deps($all_tests), set('* ]]; then
		pass "global_test_universe"
	else
		fail "global_test_universe" "query='$query'"
	fi
}

# A wedged bazel query must end in //..., bounded by the timeout
setup_hang() { setup_rdeps_fail; }
check_hang() {
	[[ "$(cat "$1")" == "//..." ]] && grep -q "timed out" "$2" && pass "query_timeout_fallback" || fail "query_timeout_fallback" "stdout='$(cat "$1")' stderr='$(cat "$2")'"
}

# Test 5: Single set() probe call
setup_single_probe() {
	mkdir -p p
	echo "" >p/BUILD
	touch p/a.py p/b.py
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "x" >p/a.py
	echo "y" >p/b.py
}

check_single_probe() {
	local cnt
	cnt=$(grep -c "^set(" "$3" || true)
	[[ $cnt -eq 1 ]] && pass "single_set_probe" || fail "single_set_probe" "got $cnt"
}

# Test 6: Args passed through (base head -- args)
setup_args() {
	mkdir -p p
	echo "" >p/BUILD
	echo "x" >p/f.py
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "y" >p/f.py
}

check_args() {
	grep -q "\-\-config=ci" "$3" && pass "args_passthrough" || fail "args_passthrough" "args missing"
}

# Test 7: .py file to label mapping
setup_py_map() {
	mkdir -p p
	cat >p/BUILD <<'EOF'
genrule(name = "g", srcs = ["f.py"], outs = ["o.txt"], cmd = "echo")
EOF
	echo "x" >p/f.py
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "y" >p/f.py
}

check_py_map() {
	grep -q "p:f.py" < <(grep "^set(" "$3") && pass "py_file_label" || fail "py_file_label" "label missing"
}

# Test 8: Nested packages a/BUILD a/b/BUILD
setup_nested() {
	mkdir -p a/b
	echo "" >a/BUILD
	echo "" >a/b/BUILD
	echo "x" >a/b/nested.go
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "y" >a/b/nested.go
}

check_nested() {
	grep -q "a/b:nested.go" < <(grep "^set(" "$3") && pass "nested_label" || fail "nested_label" "label missing"
}

# Test 9: File outside package
setup_outside() {
	mkdir -p p
	echo "" >p/BUILD
	echo "x" >README.md
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "y" >README.md
}

check_outside() {
	[[ -z "$(cat "$1")" ]] && pass "file_outside_pkg" || fail "file_outside_pkg" "expected empty"
}

# Test 10: File under a top-level directory outside any package
setup_dotdir_outside() {
	mkdir -p .claude/skills p
	echo "" >p/BUILD
	echo "x" >.claude/skills/SKILL.md
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "y" >.claude/skills/SKILL.md
}

check_dotdir_outside() {
	[[ -z "$(cat "$1")" ]] && pass "dotdir_outside_pkg" || fail "dotdir_outside_pkg" "expected empty"
}

# Test 11: Untracked file inside a package
setup_untracked() {
	mkdir -p p
	echo "" >p/BUILD
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "x" >p/new.py
}

check_untracked() {
	grep -q "p:new.py" < <(grep "^set(" "$3") && pass "untracked_file_label" || fail "untracked_file_label" "label missing"
}

# Test 11a: SvelteKit + prefixed route files must be quoted in the query.
# Unquoted, `set(//p:src/routes/+page.svelte)` is a query SYNTAX error, bazel
# exits 2, and the whole PR falls back to //.... That cost 100.7 GB over the
# 5 days to 2026-08-27 on PR branches alone.
setup_plus_label() {
	mkdir -p p/src/routes
	echo "" >p/BUILD
	echo "x" >"p/src/routes/+page.svelte"
	echo "x" >"p/src/routes/+server.js"
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "y" >"p/src/routes/+page.svelte"
	echo "y" >"p/src/routes/+server.js"
}

check_plus_label() {
	if [[ "$(cat "$1")" == "//..." ]]; then
		fail "plus_label" "fell back to //..."
	elif [[ "$(cat "$1")" != "//p:route_test" ]]; then
		fail "plus_label" "expected //p:route_test, got '$(cat "$1")'"
	elif grep -q '"//p:src/routes/+page.svelte"' < <(grep "^set(" "$3"); then
		pass "plus_label"
	else
		fail "plus_label" "unquoted label: $(grep '^set(' "$3")"
	fi
}

# Test 12: Unstaged deleted file is fallback
setup_unstaged_deleted() {
	mkdir -p p
	echo "" >p/BUILD
	echo "x" >p/old.py
	git add .
	git commit -q -m "base"
	git branch origin/main
	rm p/old.py
}

check_unstaged_deleted() {
	[[ "$(cat "$1")" == "//..." ]] && pass "unstaged_deleted_fallback" || fail "unstaged_deleted_fallback" "$(cat "$1")"
}

setup_tagged_source() {
	mkdir -p p
	touch p/BUILD "p/$FIXTURE_SOURCE.sh"
	git add .
	git commit -q -m base
	git branch origin/main
	echo changed >"p/$FIXTURE_SOURCE.sh"
}

check_manual_source() {
	[[ "$(cat "$1")" == "//bazel/tools/ci:shellcheck_test" ]] && pass manual_source || fail manual_source "$(cat "$1")"
}

check_ordinary_source() {
	[[ "$(cat "$1")" == $'//bazel/tools/ci:shellcheck_test\n//p:ordinary_test' ]] && pass ordinary_source || fail ordinary_source "$(cat "$1")"
}

# Test 13: No changes
setup_no_change() {
	mkdir -p p
	echo "" >p/BUILD
	git add .
	git commit -q -m "base"
	git branch origin/main
}

check_no_change() {
	[[ -z "$(cat "$1")" ]] && pass "no_changes" || fail "no_changes" "expected empty"
}

# A base that git cannot compare with the head runs everything, never nothing.
# A clone with one commit has no merge base, like these unrelated commits.
setup_no_merge_base() {
	mkdir -p p
	echo "" >p/BUILD
	git add .
	git commit -q -m "change"
	git branch origin/main "$(git commit-tree -m "base" "HEAD^{tree}")"
}
check_no_merge_base() {
	[[ "$(cat "$1")" == "//..." ]] && grep -q "git cannot diff origin/main...HEAD" "$2" && pass "no_merge_base_fallback" || fail "no_merge_base_fallback" "stdout='$(cat "$1")' stderr='$(cat "$2")'"
}
setup_missing_base() { git commit -q --allow-empty -m "change"; }
check_missing_base() {
	[[ "$(cat "$1")" == "//..." ]] && pass "missing_base_fallback" || fail "missing_base_fallback" "stdout='$(cat "$1")' stderr='$(cat "$2")'"
}

setup_unowned() {
	setup_no_change
	touch p/notes.md
}

check_unowned() {
	if [[ ! -s "$1" ]] && ! grep -Eq 'ERROR:|--keep_going specified' "$2" && grep -q '1 files not referenced' "$2"; then
		pass unowned
	else
		fail unowned "$(cat "$2")"
	fi
}

check_broken_probe() {
	if [[ $4 -eq 3 ]] && grep -q "ERROR: error loading package" "$2"; then
		pass broken_probe
	else
		fail broken_probe "exit $4: $(cat "$2")"
	fi
}

echo "--- Running affected-targets.sh tests ---"
run_test unowned setup_unowned
PROBE_TIMESTAMP='(12:34:56) ' run_test unowned setup_unowned
BROKEN_PACKAGE=1 run_test broken_probe setup_unowned
PROBE_TIMESTAMP='(12:34:56) ' BROKEN_PACKAGE=1 run_test broken_probe setup_unowned
run_test "build_chg" "setup_build_chg"
run_test "root_build_chg" "setup_root_build_chg"
run_test "moved_build" "setup_moved_build"
run_test "new_package" "setup_new_package"
run_test "build_load_error" "setup_build_load_error"
run_test "new_shell_script" "setup_new_shell_script"
run_test "root_label" "setup_root_label"
run_test deleted_factory_go setup_deleted_factory_go
run_test "deleted" "setup_deleted"
BAZEL_RDEPS_EXIT="1" run_test "rdeps_fail" "setup_rdeps_fail"
run_test "single_probe" "setup_single_probe"

# Special test for args: run with -- flag
repo="$WORK/args"
rm -rf "$repo"
mkdir -p "$repo"
cd "$repo"
git init -q .
git config user.email "t@x"
git config user.name "T"
setup_args
log="$TMP/args.log"
rm -f "$log"
BAZEL="$FAKE_BAZEL" BAZEL_LOG_FILE="$log" "$SCRIPT" "origin/main" "HEAD" -- --config=ci >/dev/null 2>&1 || true
grep -q "\-\-config=ci" "$log" && pass "args_passthrough" || fail "args_passthrough" "args missing"

# base -- args form (no explicit head) must not take "--" as the head ref
repo="$WORK/args2"
rm -rf "$repo"
mkdir -p "$repo"
cd "$repo"
git init -q .
git config user.email "t@x"
git config user.name "T"
setup_args
log="$TMP/args2.log"
rm -f "$log"
out="$TMP/args2.out"
BAZEL="$FAKE_BAZEL" BAZEL_LOG_FILE="$log" "$SCRIPT" "origin/main" -- --config=ci >"$out" 2>/dev/null || true
if grep -q "^--config=ci$" "$log" && ! grep -q "^--$" "$log" && [[ "$(cat "$out")" != "//..." ]]; then
	pass "args_without_head"
else
	fail "args_without_head" "log=$(tr '\n' ' ' <"$log") out=$(cat "$out")"
fi

BAZEL_SLEEP=5 AFFECTED_TARGETS_QUERY_TIMEOUT=1 run_test "hang" "setup_hang"
run_test "bazel_dir" "setup_bazel_dir"
run_test "lockfile" "setup_lockfile"
run_test "bzl" "setup_bzl"
BAZEL_RDEPS_EXIT="3" run_test "rdeps_empty3" "setup_rdeps_empty3"
run_test "noise" "setup_noise"
run_test "test_universe" "setup_test_universe"
venv_fixture="$TMP/rdeps_venv.txt"
printf '%s\n' "//p:chart_test" "//p:chart_test.venv" "//p:other_lib" >"$venv_fixture"
BAZEL_RDEPS_OUTPUT="$venv_fixture" run_test "venv" "setup_venv"
run_test "py_map" "setup_py_map"
run_test "nested" "setup_nested"
run_test "outside" "setup_outside"
run_test "dotdir_outside" "setup_dotdir_outside"
run_test "untracked" "setup_untracked"
plus_fixture="$TMP/rdeps_plus.txt"
printf '%s\n' "//p:route_test" >"$plus_fixture"
BAZEL_RDEPS_OUTPUT="$plus_fixture" run_test "plus_label" "setup_plus_label"
run_test "unstaged_deleted" "setup_unstaged_deleted"
FIXTURE_SOURCE=live FIXTURE_TAGS='[local, manual]' run_test manual_source setup_tagged_source
FIXTURE_SOURCE=ordinary FIXTURE_TAGS='[manual-review]' run_test ordinary_source setup_tagged_source
# Test 23: bazel.toml edit triggers //... fallback
setup_bazel_toml() {
	mkdir -p p
	echo "" >p/BUILD
	echo "x" >bazel.toml
	git add .
	git commit -q -m "base"
	git branch origin/main
	echo "y" >bazel.toml
}

check_bazel_toml() {
	[[ "$(cat "$1")" == "//..." ]] && pass "bazel_toml_fallback" || fail "bazel_toml_fallback" "expected //..., got $(cat "$1")"
}

# Test 24: git-ignored generated BUILD maps source edits without tripping //...
setup_gitignored_build() {
	mkdir -p p
	printf '/p/BUILD\n' >.gitignore
	echo "x" >p/app.py
	git add .gitignore p/app.py
	git commit -q -m "base"
	git branch origin/main
	echo "# Generated by bazel-sync. DO NOT EDIT." >p/BUILD
	echo "y" >p/app.py
}

check_gitignored_build() {
	if grep -q "^set(.*p:app\.py" "$3" && [[ "$(cat "$1")" != "//..." ]]; then
		pass "gitignored_build_maps_source"
	else
		fail "gitignored_build_maps_source" "out=$(cat "$1") log=$(cat "$3")"
	fi
}

run_test "no_change" "setup_no_change"
run_test "no_merge_base" "setup_no_merge_base"
run_test "missing_base" "setup_missing_base"
run_test "bazel_toml" "setup_bazel_toml"
run_test "gitignored_build" "setup_gitignored_build"

echo "--- $PASS passed, $FAIL failed ---"
[[ $FAIL -eq 0 ]]
