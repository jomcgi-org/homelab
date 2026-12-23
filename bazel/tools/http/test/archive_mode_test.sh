#!/usr/bin/env bash
set -euo pipefail

[[ -x "$1" ]]
[[ "$("$1")" == goose ]]
tar -xzf "$2" -p -C "$TEST_TMPDIR" ./usr/local/bin/goose
[[ "$(stat -c %a "$TEST_TMPDIR/usr/local/bin/goose")" == 755 ]]
cmp "$1" "$TEST_TMPDIR/usr/local/bin/goose"

# A second build of the same archive has the same digest, also with another
# umask.
tar -tvzf "$2" --utc --full-time | awk '
	$1 !~ /^[d-]rwxr-xr-x$/ || $2 != "0/0" || $4 " " $5 != "1970-01-01 00:00:00" { print "changes with the build: " $0; bad = 1 }
	END { exit bad || NR == 0 }'
