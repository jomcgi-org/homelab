#!/usr/bin/env bash
# Unit tests for check-publishers.sh. A stub bazel gives the answer of the query.
set -o errexit -o nounset -o pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/check-publishers.sh"
FAILURES=0
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
export BUILD_WORKSPACE_DIRECTORY="$WORK"
export XDG_CACHE_HOME="$WORK/cache"
echo 'apko.translate_lock(name = "demo_lock")' >"$WORK/MODULE.bazel"
mkdir "$WORK/bin"
cat >"$WORK/bin/bazel" <<'STUB'
#!/usr/bin/env bash
# The stub cannot run the query, so it asks for the parts that make it complete.
for part in 'kind("oci_push|apko_push", //...)' ', //bazel/tools/mandoline:layer)' 'labels(image, $pushes)'; do
	if [[ "$1" != query || "$2" != *"$part"* ]]; then
		echo "the query has no $part" >&2
		exit 9
	fi
done
# Record each stub repo and its content as Bazel would see it.
for arg in "$@"; do
	[[ "$arg" == --override_repository=* ]] || continue
	echo "$arg"
	grep -r '' "${arg##*=}"
	stat -c '%n %i %Y' "${arg##*=}"/*
done >"$STUB_REPOS"
printf '%s\n' "$STUB_ANSWER"
exit "$STUB_STATUS"
STUB
chmod +x "$WORK/bin/bazel"

ANSWER="//bazel/tools/image:image
//projects/factory/harness/claude:image
//projects/factory/harness/codex:image
//projects/factory/reviewer/harness:image"

# check <name> <pass|fail> <text in the output> <answer> [query status]
check() {
	local name="$1" want="$2" text="$3" got=pass out
	out=$(STUB_REPOS="$WORK/repos" PATH="$WORK/bin:$PATH" STUB_ANSWER="$4" STUB_STATUS="${5:-0}" bash "$SCRIPT" 2>&1) || got=fail
	if [ "$got" = "$want" ] && grep -qF -- "$text" <<<"$out"; then
		echo "  PASS: $name"
	else
		echo "  FAIL: $name ($got)"
		echo "        ${out//$'\n'/$'\n'        }"
		FAILURES=$((FAILURES + 1))
	fi
}

check "the expected images alone pass" pass "mandoline-publishers: PASS" "$ANSWER"
check "log lines in the answer do not matter" pass "mandoline-publishers: PASS" \
	"2026/12/23 06:00:00.000 WRN connection reset by peer
$ANSWER"
check "a publisher with the layer fails" fail "+//projects/new:image.push" \
	"$ANSWER
//projects/new:image.push"
check "an empty answer fails" fail "-//projects/factory/harness/codex:image" ""
check "an image without the layer fails" fail "-//projects/factory/reviewer/harness:image" \
	"${ANSWER%$'\n'*}"
check "a query that finds no push fails" fail "-//bazel/tools/image:image" "${ANSWER#*$'\n'}"
check "a failed query fails" fail "" "$ANSWER" 7

# same_stubs <name>: the last two calls gave Bazel the same stub repos.
same_stubs() {
	if diff "$WORK/repos.before" "$WORK/repos"; then
		echo "  PASS: $1"
	else
		echo "  FAIL: $1"
		FAILURES=$((FAILURES + 1))
	fi
}

check "a first call passes" pass "PASS" "$ANSWER"
grep -q '^--override_repository=mandoline_layer=' "$WORK/repos"
grep -q '^--override_repository=demo_lock=' "$WORK/repos"
cp "$WORK/repos" "$WORK/repos.before"
check "a second call passes" pass "PASS" "$ANSWER"
same_stubs "a second call changes no stub"

# Compare names and content only: a repaired stub is a new file.
stub="$XDG_CACHE_HOME/homelab-mandoline-stubs/mandoline_layer"
echo 'filegroup(name = "other")' >>"$stub/BUILD.bazel"
echo 'filegroup(name = "extra")' >"$stub/BUILD"
check "a call with a changed stub passes" pass "PASS" "$ANSWER"
for file in "$WORK/repos.before" "$WORK/repos"; do
	sed -i -E '/ [0-9]+ [0-9]+$/d' "$file"
done
same_stubs "a changed stub is repaired"

rm -rf "$XDG_CACHE_HOME"
mkdir "$XDG_CACHE_HOME" "$WORK/other"
ln -s "$WORK/other" "$XDG_CACHE_HOME/homelab-mandoline-stubs"
check "a stub directory that is a link is not used" pass "PASS" "$ANSWER"
if grep -q "$XDG_CACHE_HOME" "$WORK/repos" || [ -n "$(ls -A "$WORK/other")" ]; then
	echo "  FAIL: the stubs went through the link"
	FAILURES=$((FAILURES + 1))
fi

if [ "$FAILURES" -ne 0 ]; then
	echo "$FAILURES test(s) failed"
	exit 1
fi
