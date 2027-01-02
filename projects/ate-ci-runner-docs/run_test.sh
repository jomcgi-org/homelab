#!/usr/bin/env bash
# Tests run.sh with a stub wrangler.
set -o errexit -o nounset -o pipefail
RUN="$(cd "$(dirname "$0")" && pwd)/run.sh"
[[ -f "$RUN" ]] || RUN="${TEST_SRCDIR}/_main/projects/ate-ci-runner-docs/run.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

mkdir -p "$work/src/dist"
echo '{}' >"$work/src/wrangler.jsonc"
echo '<html>' >"$work/src/dist/index.html"
cat >"$work/wrangler" <<'STUB'
#!/usr/bin/env bash
set -eu
printf '%s\n' "$PWD" "$@" >"$CALL"
# The copy must be writable and complete, without a file of an earlier run.
touch "$PWD/.wrangler"
test -f "$PWD/wrangler.jsonc" -a -f "$PWD/dist/index.html" -a ! -e "$PWD/stale"
exit "${WRANGLER_EXIT:-0}"
STUB
chmod +x "$work/wrangler"

run() {
	CALL="$work/call" SITE_SRC="$work/src" SITE_DIR="$work/site" \
		WRANGLER_BIN="$work/wrangler" env "$@" bash "$RUN"
}
expect() {
	diff <(printf '%s\n' "$work/site" deploy --config "$work/site/wrangler.jsonc" \
		--message "$1") "$work/call"
}

run RELEASE="chart 0.1.0 image abc"
expect "ate-ci-runner-docs chart 0.1.0 image abc"

# A second run replaces the copy.
touch "$work/site/stale"
run -u RELEASE
expect "ate-ci-runner-docs manual"
[[ ! -e "$work/site/stale" ]]
[[ ! -e "$work/src/.wrangler" ]]

# A failed deploy fails the Job.
status=0
run WRANGLER_EXIT=7 || status=$?
[[ "$status" == 7 ]]

echo "PASS"
