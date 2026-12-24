#!/usr/bin/env bash
# Check every rule file and run its promtool unit tests:
# rules_test.sh <promtool> <rules directory>
set -euo pipefail
promtool="$1"
dir="$2"

if [[ -n "${TEST_SHARD_STATUS_FILE:-}" ]]; then
	: >"$TEST_SHARD_STATUS_FILE"
fi
total_shards="${TEST_TOTAL_SHARDS:-1}"
shard_index="${TEST_SHARD_INDEX:-0}"
if ((total_shards < 1 || shard_index < 0 || shard_index >= total_shards)); then
	echo "invalid shard $shard_index/$total_shards" >&2
	exit 1
fi

export LC_ALL=C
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

if ((shard_index == 0)); then
	"$promtool" check rules "${rules[@]}"
fi

shard_tests=()
for i in "${!tests[@]}"; do
	if ((i % total_shards == shard_index)); then
		shard_tests+=("${tests[$i]}")
	fi
done

# One promtool for each test file in this shard, all at the same time.
logs="${TEST_TMPDIR:-$(mktemp -d)}"
pids=()
for i in "${!shard_tests[@]}"; do
	"$promtool" test rules "${shard_tests[$i]}" >"$logs/$i.log" 2>&1 &
	pids+=("$!")
done
failed=0
for i in "${!shard_tests[@]}"; do
	if ! wait "${pids[$i]}"; then
		failed=1
		cat "$logs/$i.log" >&2
	fi
done
if ((failed)); then
	exit 1
fi
echo "${#rules[@]} rule files, ${#shard_tests[@]}/${#tests[@]} test files (shard $((shard_index + 1))/${total_shards}): SUCCESS"
