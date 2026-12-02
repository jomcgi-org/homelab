#!/usr/bin/env bash
# One weekly INTSEC audit run in the audit binding's sandbox (HOME-235).
#
#   audit.sh REPO MODEL SUBSYSTEM BASE KNOWN_FILE [DIFF_ROOT...]
#
# REPO is a throwaway clone of main. BASE is the last audited commit, or "-"
# for none. The sandbox reaches only the broker and github.com, so the image
# (projects/factory/harness/claude) holds Python, Go and a Go module proxy
# directory. The script fills the Go module cache from that directory, then
# runs intsec_harness.weekly, which prints two lines: INTSEC-RESULT with the
# envelope, and INTSEC-CHECK with its sha256 and length. On any error it
# exits non-zero and prints one INTSEC-REASON line instead. The audit job
# quotes that line in its failure comment (connector/intsecaudit).
set -euo pipefail

# reason prints the failure line: one line of printable text, clipped.
reason() {
	printf 'INTSEC-REASON audit.sh: %s\n' "$(printf '%s' "$*" | tr -d '\000-\010\013-\037\177' | tr '\n\t' '  ' | cut -c1-400)"
}
trap 'rc=$?; reason "line $LINENO failed (exit $rc)"' ERR

if [[ $# -lt 5 ]]; then
	echo "usage: audit.sh REPO MODEL SUBSYSTEM BASE KNOWN_FILE [DIFF_ROOT...]" >&2
	reason "usage error"
	exit 2
fi
repo="$(cd "$1" && pwd)"
model="$2"
subsystem="$3"
base="$4"
known="$5"
shift 5
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

for tool in /opt/python/bin/python3 /usr/local/go/bin/go; do
	if [[ ! -x "$tool" ]]; then
		echo "audit.sh: $tool is missing: use the Claude+mandoline harness image" >&2
		reason "$tool is missing"
		exit 1
	fi
done
export PATH="/opt/python/bin:/usr/local/go/bin:$PATH"
export GOROOT=/usr/local/go
export GOPATH="$HOME/.cache/intsec-go"
export GOMODCACHE="$GOPATH/pkg/mod"
export GOTOOLCHAIN=local
export CGO_ENABLED=0
export GOFLAGS=-mod=readonly

# A stale image must not read as a clean run: each problem goes into the
# envelope, and the job names it in the run comment.
problems=()
want="$(awk '$1 == "go" { print $2; exit }' "$repo/go.mod")"
if [[ "$(go env GOVERSION)" != "go$want" ]]; then
	echo "audit.sh: the image has $(go env GOVERSION); go.mod names go$want" >&2
	problems+=(go-version)
fi
# The reproductions run with GOPROXY=off, so the module cache must hold every
# module first. The image's proxy directory is built from go.sum; a module
# newer than the image stays missing, and a reproduction that needs it fails.
(cd "$repo" && GOPROXY=file:///opt/go-proxy GOSUMDB=off go mod download >&2) || true
export GOPROXY=off
if ! (cd "$repo" && go mod download >&2); then
	echo "audit.sh: the image's module proxy does not cover go.sum" >&2
	problems+=(module-cache)
fi

args=(--repo "$repo" --subsystem "$subsystem" --known "$known" --model "$model" --no-skills)
if [[ "$base" != "-" ]]; then
	args+=(--base "$base")
fi
for root in "$@"; do
	args+=(--diff-root "$root")
done
for problem in "${problems[@]}"; do
	args+=(--toolchain-problem "$problem")
done
# Not -I: the package is in this directory. Its stderr goes to a file, and
# then to this script's stderr, so a failure can quote its last lines.
cd "$here"
errlog="$(mktemp)"
rc=0
python3 -m intsec_harness.weekly "${args[@]}" 2>"$errlog" || rc=$?
cat "$errlog" >&2
if [[ $rc -ne 0 ]]; then
	# The last lines that are not progress logs: the harness's error, or a
	# traceback's end.
	last="$(grep -v -e '^\[intsec\]' -e '^[[:space:]]*$' "$errlog" | tail -n 3 || true)"
	rm -f "$errlog"
	trap - ERR
	reason "the harness exited $rc: ${last:-no error text}"
	exit "$rc"
fi
rm -f "$errlog"
