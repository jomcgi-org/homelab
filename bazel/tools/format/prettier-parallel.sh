#!/usr/bin/env bash
# Format a list of files with several prettier processes. One process formats
# one file after another, and that took 11 s of the 15 s format stage in CI.
#
# Usage: prettier-parallel.sh [flag]... file...
set -euo pipefail

# The launcher of :prettier is in the runfiles, next to this script.
prettier="${0%/*}/prettier_/prettier"
if [[ ! -x "$prettier" ]]; then
	echo "ERROR: prettier not found at $prettier" >&2
	exit 1
fi

flags=()
while [[ "${1:-}" == -* ]]; do
	flags+=("$1")
	shift
done

# Eight processes are not faster than four: both took 5 s on a CI runner.
# xargs fails if one process fails.
jobs=4
printf '%s\0' "$@" |
	xargs -0 -P "$jobs" -n "$((($# + jobs - 1) / jobs))" "$prettier" "${flags[@]}"
