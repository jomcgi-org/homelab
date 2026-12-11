#!/usr/bin/env bash
# Run the migration grant test in the rootless Alpine coder sandbox.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
runtime="$work/runtime"
apk --root "$runtime" --initdb --no-cache --no-scripts --no-commit-hooks \
	--keys-dir /etc/apk/keys --repositories-file /etc/apk/repositories \
	add --no-chown go postgresql16
mkdir "$work/postgres_test"
ln -s "$runtime/usr/libexec/postgresql16" "$work/postgres_test/bin"
ln -s "$runtime/usr/share/postgresql16" "$work/postgres_test/share"
icu_data=("$runtime"/usr/share/icu/*)
export ICU_DATA="${icu_data[0]}" TZ=UTC
export TEST_SRCDIR="$work" LD_LIBRARY_PATH="$runtime/usr/lib:$runtime/lib"
# These packages need only the postgres driver. Use the checkout's version
# and checksums without downloading the monorepo's unrelated toolchains.
{
	grep '^module ' go.mod
	echo 'go 1.24'
	awk '$1 == "github.com/lib/pq" {print "require", $1, $2}' go.mod
} >"$work/grants.mod"
cp go.sum "$work/grants.sum"
GOTOOLCHAIN=local GOPROXY=direct CGO_ENABLED=0 "$runtime/usr/lib/go/bin/go" test \
	-modfile="$work/grants.mod" -count=1 -run '^Test(PlannerConversationReaderGrants|OutboxReaderColumns)$' \
	./projects/factory/connector/migrations
