#!/usr/bin/env bash
set -euo pipefail

# A positional base is already resolved by the workflow. Never fetch it again.
if [[ $# -gt 1 || ($# -eq 1 && -z "$1") ]]; then
	echo "usage: local-affected-test.sh [resolved-base]" >&2
	exit 2
fi
base_ref="${1:-${CI_BASE_REF:-origin/main}}"
query_args=(
	--config=ci
)
test_args=(
	"${query_args[@]}"
)

workspace="${BUILD_WORKSPACE_DIRECTORY:-}"
if [[ -z "$workspace" ]]; then
	workspace="$(git rev-parse --show-toplevel)"
fi
cd "$workspace"

while IFS= read -r buildbuddy_patch; do
	if [[ "$buildbuddy_patch" =~ ^[0-9a-f]{64}$ ]] &&
		[[ "$(head -n 1 -- "$buildbuddy_patch")" == "diff --git "* ]]; then
		rm -f -- "$buildbuddy_patch"
	fi
done < <(git ls-files --others --exclude-standard)

if [[ $# -eq 0 && "$base_ref" == origin/* ]]; then
	git fetch origin "${base_ref#origin/}" --quiet
fi

if [[ "${BAZEL_SYNC_DONE:-0}" != "1" ]]; then
	./bazel/sync/sync-all.sh
fi

targets_file="$(mktemp)"
trap 'rm -f "$targets_file"' EXIT
./bazel/tools/ci/affected-targets.sh "$base_ref" HEAD -- "${query_args[@]}" >"$targets_file"

target_count="$(grep -c . "$targets_file" || true)"
if [[ "$target_count" -eq 0 ]]; then
	echo "ci-local-affected: no Bazel targets affected; skipping bazel test"
	exit 0
fi

echo "ci-local-affected: running bazel test on $target_count affected target(s)"
test_status=0
bazel test "${test_args[@]}" --target_pattern_file="$targets_file" || test_status=$?
if [[ "$test_status" -eq 4 ]]; then
	echo "ci-local-affected: affected targets contain no tests; build succeeded"
	exit 0
fi
exit "$test_status"
