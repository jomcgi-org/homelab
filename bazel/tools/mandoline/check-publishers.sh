#!/usr/bin/env bash
# CI guard: verify that no OCI publisher depends on the private layer
# //bazel/tools/mandoline:layer.
#
# Only intended to run in CI where Bazel is available.
set -euo pipefail

cd "${BUILD_WORKSPACE_DIRECTORY:-$(git rev-parse --show-toplevel)}"

TMPDIR_CHECK=$(mktemp -d)
trap 'rm -rf "$TMPDIR_CHECK"' EXIT

# Stub heavy/private external repos during graph queries so this check never
# downloads private GHCR blobs (@mandoline_layer), pulls multi-GB harness OCI
# base images (@claude_harness_linux_amd64, @codex_harness_linux_amd64), or
# triggers @intsec_toolchain's ~500 MB go-mod-download + tar repository rule
# just to inspect workspace rdeps of //bazel/tools/mandoline:layer (external
# repos cannot depend on //...). Use apparent names from MODULE.bazel so Bazel
# resolves each to its exact canonical repo name and fails closed on typos.
MANDOLINE_STUB="$TMPDIR_CHECK/mandoline_layer_stub"
mkdir -p "$MANDOLINE_STUB"
: >"$MANDOLINE_STUB/REPO.bazel"
printf '%s\n' 'exports_files(["layer.tar.gz"])' >"$MANDOLINE_STUB/BUILD.bazel"

INTSEC_STUB="$TMPDIR_CHECK/intsec_toolchain_stub"
mkdir -p "$INTSEC_STUB"
: >"$INTSEC_STUB/REPO.bazel"
cat >"$INTSEC_STUB/BUILD.bazel" <<'EOF'
package(default_visibility = ["//visibility:public"])
exports_files(["go.tar", "python.tar"])
filegroup(name = "goproxy_layers", srcs = [])
EOF

CLAUDE_HARNESS_STUB="$TMPDIR_CHECK/claude_harness_stub"
mkdir -p "$CLAUDE_HARNESS_STUB"
: >"$CLAUDE_HARNESS_STUB/REPO.bazel"
cat >"$CLAUDE_HARNESS_STUB/BUILD.bazel" <<'EOF'
package(default_visibility = ["//visibility:public"])
exports_files(["index.json"])
filegroup(name = "claude_harness_linux_amd64", srcs = [])
EOF

CODEX_HARNESS_STUB="$TMPDIR_CHECK/codex_harness_stub"
mkdir -p "$CODEX_HARNESS_STUB"
: >"$CODEX_HARNESS_STUB/REPO.bazel"
cat >"$CODEX_HARNESS_STUB/BUILD.bazel" <<'EOF'
package(default_visibility = ["//visibility:public"])
exports_files(["index.json"])
filegroup(name = "codex_harness_linux_amd64", srcs = [])
EOF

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
		if bazel query "$query" \
			--noimplicit_deps \
			--notool_deps \
			--order_output=no \
			"--override_repository=mandoline_layer=$MANDOLINE_STUB" \
			"--override_repository=intsec_toolchain=$INTSEC_STUB" \
			"--override_repository=claude_harness_linux_amd64=$CLAUDE_HARNESS_STUB" \
			"--override_repository=codex_harness_linux_amd64=$CODEX_HARNESS_STUB" \
			2>"$stderr"; then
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

# A query that finds nothing must not pass. So the answer must also have these:
# CI builds and tests these images with the layer and does not publish them. The
# answer loses them when it no longer sees the layer.
IMAGES=(
	//projects/factory/harness/claude:image
	//projects/factory/harness/codex:image
	//projects/factory/reviewer/harness:image
)
# The image of a public push, not the push itself: a push in the answer is
# always a leak. The answer loses it when kind() no longer sees the pushes.
PUSHED_IMAGE=//bazel/tools/image:image

# Query the workspace so even a push omitted from push_all is covered.
# Limit the transitive closure to image publishers and their dependencies.
# Using //... as the rdeps universe also loads unrelated test toolchains.
bazel_query_retry "let pushes = kind(\"oci_push|apko_push\", //...) in
	let roots = \$pushes union set(${IMAGES[*]}) in
	(\$roots intersect rdeps(\$roots, //bazel/tools/mandoline:layer))
	union (set($PUSHED_IMAGE) intersect labels(image, \$pushes))" |
	filter_labels | LC_ALL=C sort >"$TMPDIR_CHECK/mandoline_actual.txt"

printf '%s\n' "${IMAGES[@]}" "$PUSHED_IMAGE" | LC_ALL=C sort >"$TMPDIR_CHECK/mandoline_expected.txt"

if diff -u "$TMPDIR_CHECK/mandoline_expected.txt" "$TMPDIR_CHECK/mandoline_actual.txt" >"$TMPDIR_CHECK/diff" 2>&1; then
	echo "mandoline-publishers: PASS"
else
	echo "mandoline-publishers: FAIL"
	echo "  '+' is an OCI publisher that depends on //bazel/tools/mandoline:layer. None may:"
	echo "  the layer is private. '-$PUSHED_IMAGE': the query finds no publisher."
	echo "  Any other '-' is an image that lost the layer: update IMAGES."
	sed 's/^/  /' "$TMPDIR_CHECK/diff"
	exit 1
fi
