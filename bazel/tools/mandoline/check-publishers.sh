#!/usr/bin/env bash
# CI guard: verify every OCI publisher depending on //bazel/tools/mandoline:layer
# is an explicitly allowed guarded harness.
#
# Only intended to run in CI where Bazel is available.
set -euo pipefail

cd "${BUILD_WORKSPACE_DIRECTORY:-$(git rev-parse --show-toplevel)}"

TMPDIR_CHECK=$(mktemp -d)
trap 'rm -rf "$TMPDIR_CHECK"' EXIT

# Retry `bazel query` on transient external/infrastructure exit codes.
# Bazel exit codes: 32=REMOTE_ENVIRONMENTAL_ERROR, 34=REMOTE_ERROR,
# 36=LOCAL_ENVIRONMENTAL_ERROR, 37=INTERNAL_ERROR, 38=EXTERNAL_DEPS_ERROR,
# 39=REMOTE_CACHE_EVICTED. CI uses an ephemeral repo cache, so loading-phase
# queries (kind(..., //...)) periodically hit a transient fetch failure that
# clears on retry. All other exit codes are surfaced immediately.
bazel_query_retry() {
	local query="$1"
	local attempt=1
	local max=3
	local delay=4
	local rc=0
	local stderr
	while [ "$attempt" -le "$max" ]; do
		stderr=$(mktemp "$TMPDIR_CHECK/stderr.XXXXXX")
		if bazel query "$query" 2>"$stderr"; then
			rm -f "$stderr"
			return 0
		else
			rc=$?
		fi
		case "$rc" in
		32 | 34 | 36 | 37 | 38 | 39)
			echo "  bazel query (transient rc=$rc, attempt $attempt/$max): $query" >&2
			sed 's/^/    /' "$stderr" >&2
			rm -f "$stderr"
			if [ "$attempt" -lt "$max" ]; then
				sleep "$delay"
				delay=$((delay * 2))
			fi
			attempt=$((attempt + 1))
			;;
		*)
			cat "$stderr" >&2
			rm -f "$stderr"
			return "$rc"
			;;
		esac
	done
	echo "  bazel query failed after $max attempts: $query" >&2
	return "$rc"
}

# Keep only Bazel target labels from a query capture, dropping any bb-sidecar log
# noise that lands on stdout when the BES endpoint is flaky. Those WRN/INF
# "connection reset by peer" lines would otherwise pollute the query output and
# break the diff against the expected labels, even though the build graph
# (and the real target list) is unchanged. `|| true` so an empty match is not a
# pipefail; genuine drift is still caught by the diff.
filter_labels() {
	grep -E '^(@[^/]*)?//' || true
}

# Every OCI publisher depending on the private layer must be a guarded harness.
# Query the workspace so even a push omitted from push_all is covered.
# Limit the transitive closure to image publishers and their dependencies.
# Using //... as the rdeps universe also loads unrelated test toolchains.
# shellcheck disable=SC2016 # $pushes is a Bazel query variable.
bazel_query_retry 'let pushes = kind("oci_push|apko_push", //...) in $pushes intersect rdeps($pushes, //bazel/tools/mandoline:layer)' |
	filter_labels | LC_ALL=C sort >"$TMPDIR_CHECK/mandoline_actual.txt"

cat >"$TMPDIR_CHECK/mandoline_expected.txt" <<'LABELS'
//projects/factory/harness/claude:image.push
//projects/factory/harness/codex:image.push
//projects/factory/reviewer/harness:image.push
LABELS

if diff -u "$TMPDIR_CHECK/mandoline_expected.txt" "$TMPDIR_CHECK/mandoline_actual.txt" >"$TMPDIR_CHECK/diff" 2>&1; then
	echo "mandoline-publishers: PASS"
else
	echo "mandoline-publishers: FAIL"
	echo "  OCI publishers depending on //bazel/tools/mandoline:layer differ from the allowlist."
	echo "  Diff (- = expected allowlist, + = actual bazel query):"
	sed 's/^/  /' "$TMPDIR_CHECK/diff"
	exit 1
fi
