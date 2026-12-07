#!/usr/bin/env bash
# Computes Bazel targets affected by committed and worktree changes.
#
# Usage: affected-targets.sh <base-ref> [<head-ref>] [-- <bazel-query-args>...]
#   base-ref  : git ref (e.g., origin/main)
#   head-ref  : git ref (default HEAD)
#   bazel-query-args : extra args passed to bazel query (after --)
#
# Outputs to stdout:
#   - A single line "//..." if fallback to full test suite needed
#   - Otherwise: one target label per line that should be tested
#   - Nothing if no files changed or all changed files are outside packages
#
# Outputs to stderr:
#   - One line prefixed "affected-targets:" explaining the decision
#
# Exit: label probe errors propagate; timeouts fall back to //...
#
# Algorithm:
#   1. Collect all changed files (merge-base, working tree, staged, and untracked)
#   2. Fallback to //... if any file in the graph-mutation set changed:
#      - The root BUILD file (its directives reach every package)
#      - Workspace files: WORKSPACE, WORKSPACE.bazel, MODULE.bazel, MODULE.bazel.lock
#      - Config files: .bazelrc, .bazelversion, buildbuddy.yaml
#      - Deps and locks: *.bzl, *.lock, *requirements.txt, pnpm-lock.yaml,
#        package.json, go.mod, go.sum, *.apko.yaml
#      - Tooling: anything under bazel/ directory
#      - Deleted files: except factory Go sources (use their owning package), any file removed from the tree
#   3. Otherwise map each changed file to a Bazel label: //package:relative/path
#      (root package uses //:relative/path). A changed BUILD file maps to every
#      target in its package (//package:*). An added BUILD file also maps to its
#      parent package, which loses the files the new package now owns.
#   4. Probe for label existence with one set() query; fail on unexpected probe errors
#   5. Build a global test-only universe and find tests that transitively depend
#      on the labels.
#   6. Filter out external repos (@) and output sorted results
#
# The fallback set covers changes that invalidate a reverse dependency walk over
# source files. Graph-shape mutations (imports, deps changes, toolchain changes)
# make the forward walk unreliable, so the full test suite is needed as the
# gate. A package BUILD file is not in that set: the query reads the new graph,
# so the tests that depend on the package's targets now are the honest set. A
# BUILD edit that breaks another package makes the test-universe query exit 3,
# and that falls back to //.... The queue still runs //... before every merge.
# Deleted source files cannot be mapped to labels by static inspection (the
# file no longer exists to find a containing package).
#
# Integration with buildbuddy.yaml (pr-checks action):
#   - Queue candidates (gh-readonly-queue/* branches) run //... (full gate)
#   - Main pushes run //... (full snapshot seed for fast PR fallbacks)
#   - PR branches use this script to run only affected targets (fast feedback)
#   - Local ci test runs use this script inside one hosted Linux runner

set -euo pipefail

usage() {
	cat >&2 <<EOF
Usage: affected-targets.sh <base-ref> [<head-ref>] [-- <bazel-query-args>...]
  base-ref  : git ref (e.g., origin/main)
  head-ref  : git ref (default HEAD)
  bazel-query-args : extra args passed to bazel query (after --)
EOF
	exit 2
}

base_ref="${1:-}"
if [[ -z "$base_ref" ]]; then
	usage
fi

# Parse remaining args: head-ref and optional --
head_ref="HEAD"
bazel_args=()
shift

if [[ $# -gt 0 && "$1" != "--" ]]; then
	head_ref="$1"
	shift
fi

if [[ $# -gt 0 && "$1" == "--" ]]; then
	shift
	bazel_args=("$@")
fi

# Get changed files relative to the merge base
echo "affected-targets: diffing $base_ref...$head_ref" >&2
changed_files=()
while IFS= read -r file; do
	[[ -n "$file" ]] && changed_files+=("$file")
done < <(git diff --no-renames --name-only --diff-filter=ACMRD "$base_ref...$head_ref" 2>/dev/null || true)

# Include uncommitted changes (working tree, staged, and untracked)
while IFS= read -r file; do
	[[ -n "$file" ]] && changed_files+=("$file")
done < <(git diff --no-renames --name-only 2>/dev/null || true)

while IFS= read -r file; do
	[[ -n "$file" ]] && changed_files+=("$file")
done < <(git diff --cached --name-only 2>/dev/null || true)

while IFS= read -r file; do
	[[ -n "$file" ]] && changed_files+=("$file")
done < <(git ls-files --others --exclude-standard 2>/dev/null || true)

# Deduplicate (but only if non-empty to avoid mapfile adding an empty element)
if [[ ${#changed_files[@]} -gt 0 ]]; then
	mapfile -t changed_files < <(printf '%s\n' "${changed_files[@]}" | sort -u)
fi

# If no changes, nothing to test
if [[ ${#changed_files[@]} -eq 0 ]]; then
	echo "affected-targets: no changes, nothing to test" >&2
	exit 0
fi

# Check for deleted files in the diff (three-dot range, working tree, and cached)
deleted_files=()
while IFS= read -r file; do
	[[ -n "$file" ]] && deleted_files+=("$file")
done < <(git diff --no-renames --name-only --diff-filter=D "$base_ref...$head_ref" 2>/dev/null || true)

while IFS= read -r file; do
	[[ -n "$file" ]] && deleted_files+=("$file")
done < <(git diff --no-renames --name-only --diff-filter=D 2>/dev/null || true)

while IFS= read -r file; do
	[[ -n "$file" ]] && deleted_files+=("$file")
done < <(git diff --cached --name-only --diff-filter=D 2>/dev/null || true)

declare -A deleted_factory_go=()
for file in "${deleted_files[@]}"; do
	if [[ "$file" == projects/factory/*.go ]]; then
		deleted_factory_go["$file"]=1
		continue
	fi
	echo "affected-targets: fallback to //... because deleted file: $file" >&2
	echo "//..."
	exit 0
done

# Check each file against fallback patterns (graph-shape mutations)
for file in "${changed_files[@]}"; do
	# Check basename
	basename_only="${file##*/}"
	case "$file" in
	BUILD | BUILD.bazel)
		echo "affected-targets: fallback to //... because the root BUILD file changed: $file" >&2
		echo "//..."
		exit 0
		;;
	esac
	case "$basename_only" in
	WORKSPACE | WORKSPACE.bazel | MODULE.bazel | MODULE.bazel.lock | .bazelrc | .bazelversion | buildbuddy.yaml | package.json | go.mod | go.sum | pnpm-lock.yaml)
		echo "affected-targets: fallback to //... because BUILD-shaped file changed: $file" >&2
		echo "//..."
		exit 0
		;;
	esac

	# Check suffixes and patterns
	case "$file" in
	bazel/*)
		echo "affected-targets: fallback to //... because file under bazel/ tooling: $file" >&2
		echo "//..."
		exit 0
		;;
	*.bzl)
		echo "affected-targets: fallback to //... because Starlark import changed: $file" >&2
		echo "//..."
		exit 0
		;;
	*requirements.txt)
		echo "affected-targets: fallback to //... because Python deps changed: $file" >&2
		echo "//..."
		exit 0
		;;
	*.lock)
		echo "affected-targets: fallback to //... because dependency lock changed: $file" >&2
		echo "//..."
		exit 0
		;;
	*.apko.yaml)
		echo "affected-targets: fallback to //... because apko image config changed: $file" >&2
		echo "//..."
		exit 0
		;;
	esac
done

# ShellCheck reads tracked scripts directly, including files without Bazel labels.
if ! git diff --quiet "$base_ref...$head_ref" -- '*.sh' ||
	! git diff --quiet HEAD -- '*.sh'; then
	echo "//bazel/tools/ci:shellcheck_test"
fi

# Added BUILD files (committed, staged or untracked) split a package out of its
# parent, so the parent's globs change too.
added_files=$(
	{
		git diff --no-renames --name-only --diff-filter=A "$base_ref...$head_ref" 2>/dev/null || true
		git diff --cached --name-only --diff-filter=A 2>/dev/null || true
		git ls-files --others --exclude-standard 2>/dev/null || true
	} | sort -u
)

# Nearest enclosing package of a directory, or "." for the root package, or
# empty when no BUILD file encloses it.
package_of() {
	local dir="$1"
	while [[ "$dir" != "" && "$dir" != "." ]]; do
		if [[ -f "$dir/BUILD" || -f "$dir/BUILD.bazel" ]]; then
			printf '%s\n' "$dir"
			return
		fi
		if [[ "$dir" == */* ]]; then
			dir="${dir%/*}"
		else
			dir="."
		fi
	done
	if [[ -f "BUILD" || -f "BUILD.bazel" ]]; then
		printf '.\n'
	fi
}

package_pattern() {
	if [[ "$1" == "." ]]; then
		printf '//:*\n'
	else
		printf '//%s:*\n' "$1"
	fi
}

# Map changed files to source labels: //package:relative/path or //:relative/path for root
echo "affected-targets: ${#changed_files[@]} changed file(s), mapping to labels" >&2
source_labels=()
package_patterns=()
outside_count=0

for file in "${changed_files[@]}"; do
	case "${file##*/}" in
	BUILD | BUILD.bazel)
		pkg_dir="${file%/*}"
		package_patterns+=("$(package_pattern "$pkg_dir")")
		if grep -Fxq "$file" <<<"$added_files"; then
			parent="${pkg_dir%/*}"
			[[ "$parent" == "$pkg_dir" ]] && parent="."
			parent_pkg=$(package_of "$parent")
			[[ -n "$parent_pkg" ]] && package_patterns+=("$(package_pattern "$parent_pkg")")
		fi
		continue
		;;
	esac

	# Find the nearest enclosing package (directory with BUILD or BUILD.bazel)
	dir="${file%/*}"
	[[ "$dir" == "$file" ]] && dir="."

	package_root=""
	while [[ "$dir" != "" && "$dir" != "." ]]; do
		if [[ -f "$dir/BUILD" || -f "$dir/BUILD.bazel" ]]; then
			package_root="$dir"
			break
		fi
		if [[ "$dir" == */* ]]; then
			dir="${dir%/*}"
		else
			dir="."
		fi
	done

	# Check the repo root
	if [[ -z "$package_root" ]]; then
		if [[ -f "BUILD" || -f "BUILD.bazel" ]]; then
			package_root="."
		fi
	fi

	# If no package found, the file is outside any Bazel package
	if [[ -z "$package_root" ]]; then
		((outside_count++)) || true
		continue
	fi

	# The deleted source label no longer exists. Its owning package still
	# contains the rules whose inputs changed, including generated Go rules.
	if [[ ${deleted_factory_go[$file]:-} ]]; then
		package_patterns+=("$(package_pattern "$package_root")")
		continue
	fi

	# Compute the label: //:relative/path for root, //package:relative/path otherwise
	if [[ "$package_root" == "." ]]; then
		relative_path="${file#./}"
		label="//:$relative_path"
	else
		relative_path="${file#$package_root/}"
		label="//${package_root}:$relative_path"
	fi

	source_labels+=("$label")
done

if [[ ${#package_patterns[@]} -gt 0 ]]; then
	mapfile -t package_patterns < <(printf '%s\n' "${package_patterns[@]}" | LC_ALL=C sort -u)
	echo "affected-targets: BUILD file(s) changed, testing rdeps of ${#package_patterns[@]} package(s): ${package_patterns[*]}" >&2
fi

if [[ ${#source_labels[@]} -eq 0 && ${#package_patterns[@]} -eq 0 ]]; then
	if [[ $outside_count -gt 0 ]]; then
		echo "affected-targets: changed files are outside every Bazel package; nothing to test ($outside_count files)" >&2
	else
		echo "affected-targets: no changes, nothing to test" >&2
	fi
	exit 0
fi

# Probe for label existence with ONE query: if any label doesn't exist in the graph,
# the probe still succeeds with exit 0 or 3, but only existing labels appear in output.
# Both queries run under a hard timeout. A bazel query that wedges (two
# docs-only PR runs on 2026-08-22 sat silent until BuildBuddy's 1h limit,
# with the server unresponsive afterwards) must cost minutes, not the hour,
# and must end in the full run rather than a green PR with no tests.
# After a timed-out query the server is usually the thing that is wedged, and
# the //... fallback would block on it for the rest of the hour. Ask it to
# stop, briefly; if that hangs too, kill the server JVM so the next command
# starts a fresh one.
recover_bazel() {
	timeout 60 "${BAZEL:-bazel}" shutdown >/dev/null 2>&1 || pkill -9 -f 'A-server.jar' >/dev/null 2>&1 || true
}

# Labels are QUOTED in both set() calls below, and both must stay that way.
# Bazel's query lexer reads + as an operator, so an unquoted
# //pkg:src/routes/+page.svelte is a syntax error and bazel exits 2, which the
# fail-closed paths below turn into a full //... run. Do not collapse either
# printf through `xargs`: xargs does its own quote removal and would silently
# undo the fix on the line it touches.
QUERY_TIMEOUT="${AFFECTED_TARGETS_QUERY_TIMEOUT:-600}"
echo "affected-targets: probing ${#source_labels[@]} file label(s) (timeout ${QUERY_TIMEOUT}s)" >&2
probe_errors=$(mktemp)
# The ci config sets --color=yes and --curses=yes; plain diagnostics keep the
# awk patterns below anchored to "ERROR:" and "WARNING:".
trap 'rm -f "$probe_errors"' EXIT
probe_rc=0
probe_output=""
if [[ ${#source_labels[@]} -gt 0 ]]; then
	probe_output=$(timeout "$QUERY_TIMEOUT" "${BAZEL:-bazel}" query "set($(printf '"%s" ' "${source_labels[@]}"))" --keep_going --output=label "${bazel_args[@]}" --color=no --curses=no 2>"$probe_errors") || probe_rc=$?
else
	: >"$probe_errors"
fi
# Exit 3 is also used for real loading errors. Accept partial results only
# when the missing-source diagnostic accounts for the failure.
if [[ $probe_rc -eq 3 ]]; then
	if awk '
		{
			diagnostic = $0
			sub(/^\([0-9][0-9]:[0-9][0-9]:[0-9][0-9]\) /, "", diagnostic)
		}
		diagnostic ~ /^ERROR: Skipping .*: no such target .*however, a source file of this name exists/ { missing = 1; next }
		diagnostic ~ /^WARNING: --keep_going specified, ignoring errors\. Results may be inaccurate\.?$/ { next }
		diagnostic ~ /^ERROR:/ { failed = 1 }
		{ print }
		END { exit (!missing || failed) }
	' "$probe_errors" >&2; then
		probe_rc=0
	fi
else
	cat "$probe_errors" >&2
fi
if [[ $probe_rc -eq 124 ]]; then
	echo "affected-targets: fallback to //... because the label probe timed out after ${QUERY_TIMEOUT}s" >&2
	recover_bazel
	echo "//..."
	exit 0
fi

if [[ $probe_rc -ne 0 ]]; then
	echo "affected-targets: label existence probe failed (exit $probe_rc)" >&2
	exit "$probe_rc"
fi

# Extract which labels exist (grep only the labels we queried)
valid_labels=()
while IFS= read -r label; do
	[[ "$label" == //* ]] && valid_labels+=("$label")
done < <(printf '%s\n' "$probe_output")

# Check which labels were unreferenced (in input but not in output)
unreferenced=0
for label in "${source_labels[@]}"; do
	found=0
	for valid in "${valid_labels[@]}"; do
		if [[ "$valid" == "$label" ]]; then
			found=1
			break
		fi
	done
	if [[ $found -eq 0 ]]; then
		((unreferenced++)) || true
	fi
done

# Package patterns from changed BUILD files go straight to the test-universe
# query: the package exists (a deleted BUILD file already fell back), and a
# package that no longer loads fails that query, which falls back to //....
valid_labels+=("${package_patterns[@]}")

if [[ ${#valid_labels[@]} -eq 0 ]]; then
	echo "affected-targets: $((outside_count + unreferenced)) files not referenced by any Bazel rule; nothing to test" >&2
	exit 0
fi

# Query within the dependency closure of all tests instead of using //... as the
# rdeps universe. This avoids loading packages and targets that cannot affect a
# test.
# Bazel renders tags as a bracketed, comma-separated list. Match a whole tag.
manual_tag='(\[|, )manual(, |\])'
test_query="let all_tests = tests(//...) in let affected = tests(rdeps(deps(\$all_tests), set($(printf '"%s" ' "${valid_labels[@]}")))) in \$affected except attr(tags, \"$manual_tag\", \$affected)"
echo "affected-targets: test-universe query over ${#valid_labels[@]} label(s) (timeout ${QUERY_TIMEOUT}s)" >&2
query_output=$(timeout "$QUERY_TIMEOUT" "${BAZEL:-bazel}" query "$test_query" --keep_going --output=label "${bazel_args[@]}") || query_rc=$?
query_rc=${query_rc:-0}
if [[ $query_rc -eq 124 ]]; then
	echo "affected-targets: fallback to //... because the test-universe query timed out after ${QUERY_TIMEOUT}s" >&2
	recover_bazel
	echo "//..."
	exit 0
fi

# A BUILD edit can break a package that depends on it. --keep_going then drops
# that package's tests and exits 3, so run the full suite instead.
if [[ $query_rc -eq 3 && ${#package_patterns[@]} -gt 0 ]]; then
	echo "affected-targets: fallback to //... because the test-universe query had loading errors after a BUILD change" >&2
	echo "//..."
	exit 0
fi

# Fail CLOSED. Anything but a clean exit, or a --keep_going partial result
# (exit 3) that still produced labels, falls back to //...: an empty list
# here would make the PR run skip every test and report green.
if [[ $query_rc -ne 0 ]] && { [[ $query_rc -ne 3 ]] || [[ -z "$query_output" ]]; }; then
	echo "affected-targets: fallback to //... because test-universe query failed (exit $query_rc)" >&2
	echo "//..."
	exit 0
fi

# Keep main-repo labels only (drops @external repos and any stray line)
filtered=$(printf '%s\n' "$query_output" | grep "^//" | grep -v '\.venv$' | sort -u || true)
target_count=$(printf '%s\n' "$filtered" | grep -c . || true)

# A BUILD edit can break a package's images, charts or binaries that no test
# depends on. Build every target in the edited packages: the test command
# builds non-test patterns and runs only the tests.
build_patterns=()
for pattern in "${package_patterns[@]}"; do
	build_patterns+=("${pattern%:\*}:all")
done

if [[ $target_count -eq 0 ]]; then
	echo "affected-targets: test-universe query returned no tests" >&2
	if [[ ${#build_patterns[@]} -gt 0 ]]; then
		printf '%s\n' "${build_patterns[@]}"
	fi
	exit 0
fi

if [[ $unreferenced -gt 0 ]]; then
	echo "affected-targets: $target_count affected targets ($unreferenced files unreferenced)" >&2
else
	echo "affected-targets: $target_count affected targets" >&2
fi

printf '%s\n' "$filtered"
if [[ ${#build_patterns[@]} -gt 0 ]]; then
	printf '%s\n' "${build_patterns[@]}"
fi

exit 0
