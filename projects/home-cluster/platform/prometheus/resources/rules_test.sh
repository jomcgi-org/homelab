#!/usr/bin/env bash
# Check every rule file and run its promtool unit tests:
# rules_test.sh <promtool> <rules directory>
set -euo pipefail
promtool="$1"
dir="$2"

shopt -s nullglob globstar
rules=()
tests=()
for file in "$dir"/**/*.yml; do
	case "$file" in
	*_test.yml) tests+=("$file") ;;
	*)
		rules+=("$file")
		# A rule file with no test file would pass with nothing tested.
		if [[ ! -f "${file%.yml}_test.yml" ]]; then
			echo "$file: add ${file%.yml}_test.yml" >&2
			exit 1
		fi
		;;
	esac
done
if ((${#rules[@]} == 0)); then
	echo "$dir: no rule files" >&2
	exit 1
fi

"$promtool" check rules "${rules[@]}"

# One promtool for each test file, all at the same time.
logs="${TEST_TMPDIR:-$(mktemp -d)}"
pids=()
for file in "${tests[@]}"; do
	"$promtool" test rules "$file" >"$logs/$(basename "$file").log" 2>&1 &
	pids+=("$!")
done
failed=0
for i in "${!tests[@]}"; do
	if ! wait "${pids[$i]}"; then
		failed=1
		cat "$logs/$(basename "${tests[$i]}").log" >&2
	fi
done
if ((failed)); then
	exit 1
fi
echo "${#rules[@]} rule files, ${#tests[@]} test files: SUCCESS"
