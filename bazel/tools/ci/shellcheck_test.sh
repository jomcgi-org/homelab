#!/usr/bin/env bash
set -euo pipefail

source_path=$(realpath "$1")
checker=$(realpath "$2")
cd "$(dirname "$source_path")/../../.."

git ls-files -z -- '*.sh' | while IFS= read -r -d '' script; do
	if [[ "$script" == */templates/* && -f "${script%/templates/*}/Chart.yaml" ]]; then
		continue
	fi
	printf '%s\0' "$script"
done | xargs -0 "$checker" --severity=warning --
