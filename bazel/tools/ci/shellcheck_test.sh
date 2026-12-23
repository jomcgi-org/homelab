#!/usr/bin/env bash
set -euo pipefail

source_path=$(realpath "$1")
checker=$(realpath "$2")
cd "$(dirname "$source_path")/../../.."

# This test runs in every CI run, and one process needed 10 s for all scripts.
# With --format=gcc a finding is one line, so the processes do not mix them.
git ls-files -z -- '*.sh' | while IFS= read -r -d '' script; do
	if [[ "$script" == */templates/* && -f "${script%/templates/*}/Chart.yaml" ]]; then
		continue
	fi
	printf '%s\0' "$script"
done | xargs -0 -P 8 -n 5 "$checker" --severity=warning --format=gcc --
