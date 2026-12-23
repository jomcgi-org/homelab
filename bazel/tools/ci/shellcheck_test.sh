#!/usr/bin/env bash
set -euo pipefail

source_path=$(realpath "$1")
checker=$(realpath "$2")
cd "$(dirname "$source_path")/../../.."

# This test has no cached result, and one process needed 10 s for all scripts.
# ShellCheck reads a sourced script only if the script is on the same command
# line, or with --external-sources. A process gets five scripts, so without the
# flag it misses findings that need the sourced script.
git ls-files -z -- '*.sh' | while IFS= read -r -d '' script; do
	if [[ "$script" == */templates/* && -f "${script%/templates/*}/Chart.yaml" ]]; then
		continue
	fi
	printf '%s\0' "$script"
done | xargs -0 -P 8 -n 5 "$checker" --external-sources --severity=warning --format=gcc --
