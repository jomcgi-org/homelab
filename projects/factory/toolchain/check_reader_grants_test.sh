#!/usr/bin/env bash
# Exercise the coder entry point without downloading packages in Bazel.
set -euo pipefail
script="$(cd "$(dirname "$0")" && pwd)/check-reader-grants.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
git init -q
mkdir bin scratch
export TMPDIR="$work/scratch" PATH="$work/bin:$PATH"
printf 'module example\nrequire (\n github.com/lib/pq v1.2.3\n)\n' >go.mod
touch go.sum
cat >bin/apk <<'STUB'
#!/bin/sh
set -eu
test "$1" = --root
mkdir -p "$2/usr/lib/go/bin"
cp "$PWD/bin/test-go" "$2/usr/lib/go/bin/go"
STUB
cat >bin/test-go <<'STUB'
#!/bin/sh
set -eu
test "$#" = 6
test "$1" = test
grep -Fxq 'require github.com/lib/pq v1.2.3' "${2#-modfile=}"
test "$3" = -count=1
test "$4" = -run
test "$5" = '^Test(PlannerConversationReaderGrants|OutboxReaderColumns)$'
test "$6" = ./projects/factory/connector/migrations
touch invoked
exit "$TEST_GO_STATUS"
STUB
chmod +x bin/*
for expected in 0 17; do
	rm -f invoked
	status=0
	TEST_GO_STATUS=$expected bash "$script" || status=$?
	test -f invoked
	test "$status" = "$expected"
done
