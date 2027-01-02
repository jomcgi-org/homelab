#!/usr/bin/env bash
set -euo pipefail

runner=$1 mutator=$2 layer=$3 manifest=$4 contract=$5
shift 5
if [[ -n ${TEST_SHARD_STATUS_FILE:-} ]]; then
	: >"$TEST_SHARD_STATUS_FILE"
fi
set -- "$@" --shard-index="${TEST_SHARD_INDEX:-0}" --shard-count="${TEST_TOTAL_SHARDS:-1}"
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/audit.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir "$work/tree"
tar -xzf "$layer" -C "$work"
# Dereference Bazel runfiles into regular files. Preserve repository paths.
mapfile -t files <"$manifest"
tar -chf - -- "${files[@]}" | tar -xf - -C "$work/tree"
export TMPDIR="$work"
"$runner" --mutator="$mutator" --root="$work/tree" --oracle-root="$work" "$@" "$contract"
