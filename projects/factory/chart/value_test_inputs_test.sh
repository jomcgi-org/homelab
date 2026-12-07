#!/usr/bin/env bash
set -euo pipefail
if [[ -s $1 ]]; then
	echo "Value tests have runtime render inputs:" >&2
	cat "$1" >&2
	exit 1
fi
test -f "$1"
