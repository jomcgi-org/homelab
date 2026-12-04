#!/usr/bin/env bash
# Tests registry-login.sh with a stub docker that fails a set number of times,
# and checks that pr-checks logs in through it.
set -euo pipefail

find_file() {
	local name="$1"
	shift
	local candidate
	for candidate in "$@"; do
		if [[ -f "$candidate" ]]; then
			echo "$(cd "${candidate%/*}" && pwd)/${candidate##*/}"
			return 0
		fi
	done
	echo "ERROR: cannot locate $name" >&2
	exit 1
}

LOGIN="$(find_file registry-login.sh \
	"${RUNFILES_DIR:-}/_main/bazel/tools/ci/registry-login.sh" \
	"${TEST_SRCDIR:-}/_main/bazel/tools/ci/registry-login.sh" \
	"${BASH_SOURCE[0]%/*}/registry-login.sh")"
YAML="$(find_file buildbuddy.yaml \
	"${RUNFILES_DIR:-}/_main/buildbuddy.yaml" \
	"${TEST_SRCDIR:-}/_main/buildbuddy.yaml" \
	"${BASH_SOURCE[0]%/*}/../../../buildbuddy.yaml")"

PASS=0
FAIL=0
pass() {
	echo "PASS [$1]"
	PASS=$((PASS + 1))
}
fail() {
	echo "FAIL [$1]: $2"
	FAIL=$((FAIL + 1))
}

TMP="${TEST_TMPDIR:-$(mktemp -d)}"
STUB_BIN="$TMP/bin"
mkdir -p "$STUB_BIN"
# The stub records each call and its stdin, and fails while calls <= FAILS.
cat >"$STUB_BIN/docker" <<'EOF'
#!/usr/bin/env bash
calls=$(($(cat "$CALLS" 2>/dev/null || echo 0) + 1))
echo "$calls" >"$CALLS"
printf '%s\n' "$*" >>"$ARGS_LOG"
cat >>"$STDIN_LOG"
if [ "$calls" -le "$FAILS" ]; then
	echo 'Error response from daemon: Get "https://ghcr.io/v2/": EOF' >&2
	exit 1
fi
EOF
chmod +x "$STUB_BIN/docker"

run_login() {
	local fails="$1"
	rm -f "$TMP/calls" "$TMP/args" "$TMP/stdin"
	set +e
	printf '%s\n' "s3cret" | PATH="$STUB_BIN:$PATH" CALLS="$TMP/calls" \
		ARGS_LOG="$TMP/args" STDIN_LOG="$TMP/stdin" FAILS="$fails" \
		REGISTRY_LOGIN_DELAYS="0 0 0 0" "$LOGIN" ghcr.io jomcgi 2>"$TMP/stderr"
	STATUS=$?
	set -e
	CALLS_MADE="$(cat "$TMP/calls" 2>/dev/null || echo 0)"
}

run_login 0
if [ "$STATUS" -eq 0 ] && [ "$CALLS_MADE" -eq 1 ]; then
	pass "first attempt succeeds"
else
	fail "first attempt succeeds" "status $STATUS, calls $CALLS_MADE"
fi
if [ "$(head -1 "$TMP/args")" = "login ghcr.io -u jomcgi --password-stdin" ] &&
	[ "$(head -1 "$TMP/stdin")" = "s3cret" ]; then
	pass "password goes to stdin only"
else
	fail "password goes to stdin only" "args '$(head -1 "$TMP/args")'"
fi

run_login 2
if [ "$STATUS" -eq 0 ] && [ "$CALLS_MADE" -eq 3 ]; then
	pass "transient EOF retries then succeeds"
else
	fail "transient EOF retries then succeeds" "status $STATUS, calls $CALLS_MADE"
fi
if [ "$(grep -c '^s3cret$' "$TMP/stdin")" -eq 3 ]; then
	pass "each retry sends the password"
else
	fail "each retry sends the password" "$(wc -l <"$TMP/stdin") lines"
fi

run_login 99
if [ "$STATUS" -ne 0 ] && [ "$CALLS_MADE" -eq 5 ] &&
	grep -q "failed after 5 attempts" "$TMP/stderr"; then
	pass "persistent failure stops the run after 5 attempts"
else
	fail "persistent failure stops the run after 5 attempts" "status $STATUS, calls $CALLS_MADE"
fi

# pr-checks must log in to ghcr.io through the retrying script.
if grep -q '| ./bazel/tools/ci/registry-login.sh ghcr.io jomcgi$' "$YAML" &&
	! grep -q 'docker login ghcr.io' "$YAML"; then
	pass "pr-checks uses registry-login.sh for ghcr.io"
else
	fail "pr-checks uses registry-login.sh for ghcr.io" "buildbuddy.yaml calls docker login directly"
fi

echo "$PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
