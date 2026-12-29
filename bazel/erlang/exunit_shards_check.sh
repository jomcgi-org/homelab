#!/usr/bin/env bash
# exunit_shards_check.sh MIX_EXS SHARD_LOG...
# Fail unless the shards of mix_test.sh ran each test file of the project once.
# Every .exs file in test/ counts, except test/support/ and test_helper.exs, so
# a file with a name that Mix does not load fails too.
set -euo pipefail

project="$(dirname "$1")"
shift
expected="$(cd "$project" && find -L test -name '*.exs' ! -path 'test/support/*' ! -path test/test_helper.exs | LC_ALL=C sort)"
if [[ -z $expected ]]; then
	echo "Found no test files in $project/test" >&2
	exit 1
fi
actual="$(sed -n 's/^exunit file: //p' "$@" | LC_ALL=C sort)"
if ! diff <(echo "$expected") <(echo "$actual"); then
	echo "'<' is a test file that no shard ran. '>' is one that ran twice or is gone." >&2
	exit 1
fi
