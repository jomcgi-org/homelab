#!/usr/bin/env bash
# One weekly INTSEC audit run in the audit binding's sandbox (HOME-235).
#
#   audit.sh REPO MODEL SUBSYSTEM BASE KNOWN_FILE [DIFF_ROOT...]
#
# REPO is a throwaway clone of main. BASE is the last audited commit, or "-"
# for none. The script installs Python from the image's signed Alpine
# repository and the Go toolchain that go.mod names, fills the Go module
# cache, then runs intsec_harness.weekly. Its last line is INTSEC-RESULT and
# the envelope. On any error it exits non-zero, and no result line follows.
set -euo pipefail

if [[ $# -lt 5 ]]; then
	echo "usage: audit.sh REPO MODEL SUBSYSTEM BASE KNOWN_FILE [DIFF_ROOT...]" >&2
	exit 2
fi
repo="$(cd "$1" && pwd)"
model="$2"
subsystem="$3"
base="$4"
known="$5"
shift 5
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

release="$(cat /etc/alpine-release 2>/dev/null || true)"
if [[ "$(uname -m)" != x86_64 || ! "$release" =~ ^([0-9]+)\.([0-9]+)\. ]]; then
	echo "audit.sh needs the Alpine amd64 Claude harness image" >&2
	exit 1
fi
branch="v${BASH_REMATCH[1]}.${BASH_REMATCH[2]}"

tools="${XDG_CACHE_HOME:-$HOME/.cache}/intsec-tools"
mkdir -p "$tools/bin"

# Python for the harness and for Python reproductions. APK checks the
# packages with the image's Alpine keys. It installs into a private root,
# without root privileges, chown or package scripts.
if [[ ! -x "$tools/alpine/usr/bin/python3" ]]; then
	printf '%s\n' "https://dl-cdn.alpinelinux.org/alpine/$branch/main" >"$tools/repositories"
	apk --root "$tools/alpine" --initdb --no-cache --no-scripts --no-commit-hooks \
		--keys-dir /etc/apk/keys --repositories-file "$tools/repositories" \
		--arch x86_64 add --no-chown python3 >&2
fi
cat >"$tools/bin/python3" <<WRAPPER
#!/usr/bin/env bash
export LD_LIBRARY_PATH="$tools/alpine/usr/lib:$tools/alpine/lib"
exec "$tools/alpine/usr/bin/python3" "\$@"
WRAPPER
chmod 0755 "$tools/bin/python3"
export PATH="$tools/bin:$PATH"

# The Go toolchain go.mod names: its toolchain line, else its go line. The
# release archives hold static binaries, so they run on musl.
go_version="$(awk '$1 == "toolchain" { sub(/^go/, "", $2); print $2; exit }' "$repo/go.mod")"
if [[ -z "$go_version" ]]; then
	go_version="$(awk '$1 == "go" { print $2; exit }' "$repo/go.mod")"
fi
if [[ ! "$go_version" =~ ^[0-9]+\.[0-9]+(\.[0-9]+)?$ ]]; then
	echo "audit.sh: no usable Go version in go.mod" >&2
	exit 1
fi
goroot="$tools/go-$go_version"
if [[ ! -x "$goroot/bin/go" ]]; then
	archive="$tools/go.tar.gz"
	python3 -I -c 'import shutil, sys, urllib.request
with urllib.request.urlopen(sys.argv[1], timeout=300) as r, open(sys.argv[2], "wb") as f:
    shutil.copyfileobj(r, f)' "https://dl.google.com/go/go$go_version.linux-amd64.tar.gz" "$archive"
	rm -rf "$goroot.partial"
	mkdir -p "$goroot.partial"
	tar -xzf "$archive" -C "$goroot.partial" --strip-components=1
	rm -f "$archive"
	mv "$goroot.partial" "$goroot"
fi
export GOROOT="$goroot"
export PATH="$GOROOT/bin:$PATH"
export GOPATH="$tools/gopath"
export GOMODCACHE="$tools/gomodcache"
export GOTOOLCHAIN=local
export CGO_ENABLED=0
# The reproductions run with GOPROXY=off, so they need every module in the
# cache first. A gap only stops a Go reproduction, and its finding then fails
# verification; it never adds a record.
if ! (cd "$repo" && GOPROXY=https://proxy.golang.org GOFLAGS=-mod=readonly go mod download >&2); then
	echo "audit.sh: the Go module cache is incomplete" >&2
fi

args=(--repo "$repo" --subsystem "$subsystem" --known "$known" --model "$model" --no-skills)
if [[ "$base" != "-" ]]; then
	args+=(--base "$base")
fi
for root in "$@"; do
	args+=(--diff-root "$root")
done
# Not -I: the package is in this directory.
cd "$here"
exec python3 -m intsec_harness.weekly "${args[@]}"
