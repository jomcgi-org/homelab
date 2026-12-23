#!/usr/bin/env bash
# Unit tests for push-changed.sh, the main-branch image publisher.
#
# The script decides NOT to do things (skip a push), and a wrong skip leaves a
# chart pinned to a digest that was never uploaded, which surfaces in prod as
# ImagePullBackOff rather than as a red build. So the cases pinned here are
# mostly the fail-closed ones: an unknown digest, a registry that will not
# answer, and an image the manifest does not cover at all.
#
# bazel and crane are both stubbed. The real ones are not needed to test the
# decision logic, and stubbing them is what makes the registry-error and
# manifest-drift paths reachable at all.

set -o errexit -o nounset -o pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/push-changed.sh"
FAILURES=0

pass() { echo "  PASS: $1"; }
fail() {
	echo "  FAIL: $1"
	echo "$2" | sed 's/^/        /'
	FAILURES=$((FAILURES + 1))
}

# Build a throwaway workspace: a generated-shaped bazel/images/BUILD, a digest
# manifest, and stub bazel/crane binaries that record what they were asked to
# do. PUBLISHED is a newline-separated list of "repo@digest" refs crane will
# claim already exist; CRANE_BROKEN makes every lookup fail instead.
setup() {
	local manifest="$1" published="$2" broken="${3:-}"
	WORK=$(mktemp -d)
	mkdir -p "$WORK/bazel/images" "$WORK/bazel-bin/bazel/images/digests" "$WORK/bin" "$WORK/lookups"

	# The chart pair is not decoration. Subtracting push_charts from push_all
	# with `comm` reported a chart that is in BOTH lists as an
	# uncovered image: comm compares in the ambient locale while the inputs were
	# sorted LC_ALL=C, and under en_GB.UTF-8 the two disagree. These are the
	# exact labels that reproduced it, so case 6 is the regression test.
	cat >"$WORK/bazel/images/BUILD" <<'BUILD'
multirun(
    name = "push_all",
    commands = [
        "//projects/alpha:image.push",
        "//projects/alpha/chart:chart.push",
        "//projects/beta:image.push",
        "//projects/gamma:image.push",
    ],
    jobs = 0,
    visibility = ["//visibility:public"],
)

multirun(
    name = "push_charts",
    commands = [
        "//projects/alpha/chart:chart.push",
    ],
    jobs = 0,
    visibility = ["//visibility:public"],
)
BUILD

	printf '%s' "$manifest" >"$WORK/bazel-bin/bazel/images/digests/manifest.txt"

	# Stub bazel: `run` appends its label to run.log, everything else is a no-op.
	# argv.log keeps the WHOLE command line as well. The two are separate on
	# purpose: most cases assert on labels alone and compare them exactly, so
	# widening run.log would break them, while the flags are what case 9 needs.
	cat >"$WORK/bin/bazel" <<'STUB'
#!/usr/bin/env bash
# `query` answers with STUB_LAYERS (one label per line) only for the image
# named in STUB_LAYERED_IMAGE, and `build` records what it was asked to fetch.
if [ "${1:-}" = "query" ]; then
	echo "query $2" >>"$STUB_ORDER_LOG"
	if [ -n "${STUB_QUERY_FAIL:-}" ] && [[ "$2" == *"deps(${STUB_QUERY_FAIL%.push},"* ]]; then
		exit 1
	fi
	if [ -n "${STUB_LAYERED_IMAGE:-}" ] && [[ "$2" == *"deps(${STUB_LAYERED_IMAGE%.push},"* ]]; then
		printf '%s\n' "$STUB_LAYERS"
	fi
	exit 0
fi
if [ "${1:-}" = "build" ] && [[ "$*" == *"--remote_download_toplevel"* ]]; then
	echo "$*" >>"$STUB_ORDER_LOG"
	[ -z "${STUB_LAYER_BUILD_FAIL:-}" ] || exit 1
	exit 0
fi
if [ "${1:-}" = "build" ]; then
	for target in "$@"; do
		tool="${target#@multitool//tools/}"
		if [ "$tool" != "$target" ] && [ "$tool" != "${STUB_MISSING_TOOL:-}" ]; then
			mkdir -p "bazel-bin/external/multitool/tools/$tool"
			cp bin/crane "bazel-bin/external/multitool/tools/$tool/$tool"
		fi
	done
fi
if [ "${1:-}" = "run" ]; then
	if [[ "$*" == *"--run_under="* ]]; then
		echo "$2" >>"$STUB_PREFLIGHT_LOG"
		echo "check $2" >>"$STUB_ORDER_LOG"
		[ "$2" != "${STUB_PREFLIGHT_FAIL:-}" ] || exit 1
		exit 0
	fi
	echo "$2" >>"$STUB_RUN_LOG"
	echo "$*" >>"$STUB_ARGV_LOG"
	echo "push $2" >>"$STUB_ORDER_LOG"
	git rev-parse --verify --quiet origin/main >"$STUB_MAIN_LOG" 2>/dev/null
fi
exit 0
STUB

	if [ "$broken" = "broken" ]; then
		printf '#!/usr/bin/env bash\nexit 1\n' >"$WORK/bin/crane"
	else
		cat >"$WORK/bin/crane" <<STUB
#!/usr/bin/env bash
# \$1 is "digest" or "tag". For "tag", record the call and succeed. For
# "digest", \$2 is the repo@digest or repo:tag ref. Only digest-addressed
# refs are pre-seeded by these tests. Stamped tag refs model the registry result
# after the corresponding successful push, and the floating tools tag resolves
# to whatever STUB_TOOLS_TAG_DIGEST says (unset: the tag does not exist).
if [ "\$1" = "tag" ]; then
	echo "\$2 \$3" >>"\$STUB_TAG_LOG"
	[ -z "\${STUB_TAG_FAIL:-}" ] || exit 1
	exit 0
fi
if [ "\$2" = "ghcr.io/jomcgi/homelab/alpha:main" ]; then
	[ -n "\${STUB_TOOLS_TAG_DIGEST:-}" ] || exit 1
	echo "\$STUB_TOOLS_TAG_DIGEST"
	exit 0
fi
if [ -n "\${STUB_LOOKUPS_AT_ONCE:-}" ] && [[ "\$2" == *@* ]]; then
	# Answer only while the other lookups run too.
	: >"$WORK/lookups/\${2##*:}"
	for _ in {1..50}; do
		[ "\$(ls "$WORK/lookups" | wc -l)" -lt "\$STUB_LOOKUPS_AT_ONCE" ] || break
		sleep 0.1
	done
	[ "\$(ls "$WORK/lookups" | wc -l)" -ge "\$STUB_LOOKUPS_AT_ONCE" ] || exit 1
fi
if printf '%s\n' "$published" | grep -qxF "\$2"; then
	printf '%s\n' "\${2##*@}"
	exit "\${STUB_LOOKUP_STATUS:-0}"
fi
case "\$2" in
	ghcr.io/jomcgi/homelab/alpha:tag-alpha) echo sha256:aaa ;;
	ghcr.io/jomcgi/homelab/beta:tag-beta) echo sha256:bbb ;;
	ghcr.io/jomcgi/homelab/gamma:tag-gamma) echo sha256:ccc ;;
	ghcr.io/jomcgi/homelab/projects/factory/reviewer/harness:tag-private) echo "\${STUB_REVIEWER_DIGEST:-sha256:private}" ;;
	*) exit 1 ;;
esac
STUB
	fi
	cat >"$WORK/bin/verifier" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >"$STUB_VERIFY_ARGV"
printf '%s\n' "$HELM" "$YQ" >"$STUB_VERIFY_TOOLS"
cp "$2" "$STUB_VERIFY_RESULTS" || exit 1
exit "${STUB_VERIFY_STATUS:-0}"
STUB

	chmod +x "$WORK/bin/bazel" "$WORK/bin/crane" "$WORK/bin/verifier"
	export STUB_RUN_LOG="$WORK/run.log"
	export STUB_ARGV_LOG="$WORK/argv.log"
	export STUB_PREFLIGHT_LOG="$WORK/preflight.log"
	export STUB_ORDER_LOG="$WORK/order.log"
	export STUB_MAIN_LOG="$WORK/main.log"
	export STUB_VERIFY_ARGV="$WORK/verifier-argv.log"
	export STUB_VERIFY_TOOLS="$WORK/verifier-tools.log"
	export STUB_VERIFY_RESULTS="$WORK/verifier-results.log"
	export STUB_TAG_LOG="$WORK/tag.log"
	: >"$STUB_TAG_LOG"
	: >"$STUB_RUN_LOG"
	: >"$STUB_ARGV_LOG"
	: >"$STUB_PREFLIGHT_LOG"
	: >"$STUB_ORDER_LOG"
	: >"$STUB_VERIFY_ARGV"
	: >"$STUB_VERIFY_RESULTS"
}

teardown() { rm -rf "$WORK"; }

run_script() {
	local tools=(CRANE="$WORK/bin/crane" HELM="$WORK/bin/helm" YQ="$WORK/bin/yq")
	[ -z "${TOOLS_FROM_BUILD:-}" ] || tools=(-u CRANE -u HELM -u YQ)
	env "${tools[@]}" BUILD_WORKSPACE_DIRECTORY="$WORK" BAZEL="$WORK/bin/bazel" \
		PUBLISH_RUN_ID=test-run VERIFY_PUBLISHED_IMAGES="$WORK/bin/verifier" \
		TOOLS_VERSION_FILE="${TOOLS_VERSION_FILE:-$WORK/.tools-version}" \
		bash "$SCRIPT" 2>&1
}

# Names alpha as the tools image with a floating `main` tag, the shape
# .tools-version has in the real repo. Cases that do not write this file
# exercise the "no .tools-version" path, where the retag step is a no-op.
tools_version_alpha() {
	printf 'ghcr.io/jomcgi/homelab/alpha:main\n' >"$WORK/.tools-version"
}

MANIFEST_3=$(
	printf '%s\t%s\t%s\t%s\n' \
		"//projects/alpha:image.push" "ghcr.io/jomcgi/homelab/alpha" "sha256:aaa" "tag-alpha" \
		"//projects/beta:image.push" "ghcr.io/jomcgi/homelab/beta" "sha256:bbb" "tag-beta" \
		"//projects/gamma:image.push" "ghcr.io/jomcgi/homelab/gamma" "sha256:ccc" "tag-gamma"
)

ALL_PUBLISHED=$(printf '%s\n%s\n%s' \
	"ghcr.io/jomcgi/homelab/alpha@sha256:aaa" \
	"ghcr.io/jomcgi/homelab/beta@sha256:bbb" \
	"ghcr.io/jomcgi/homelab/gamma@sha256:ccc")

echo "push-changed.sh"

# 1. An image whose digest is already in the registry must not be pushed. This
#    is the entire point of the script; everything else guards it.
setup "$MANIFEST_3" "ghcr.io/jomcgi/homelab/alpha@sha256:aaa"
OUT=$(run_script)
LOG=$(cat "$STUB_RUN_LOG")
if grep -q "alpha:image.push" <<<"$LOG"; then
	fail "skips an image already in the registry" "$LOG"
elif grep -q "beta:image.push" <<<"$LOG" && grep -q "gamma:image.push" <<<"$LOG"; then
	pass "skips an image already in the registry, pushes the other two"
else
	fail "skips an image already in the registry" "$LOG"
fi
if grep -q $'\tskipped\t//projects/alpha:image.push\tghcr.io/jomcgi/homelab/alpha\tsha256:aaa' "$STUB_VERIFY_RESULTS" &&
	grep -q $'\tpushed\t//projects/beta:image.push\tghcr.io/jomcgi/homelab/beta\tsha256:bbb' "$STUB_VERIFY_RESULTS" &&
	grep -q $'\tpushed\t//projects/gamma:image.push\tghcr.io/jomcgi/homelab/gamma\tsha256:ccc' "$STUB_VERIFY_RESULTS"; then
	pass "passes registry-observed push and skip results to the final verifier"
else
	fail "passes actual image results to the final verifier" "$(cat "$STUB_VERIFY_RESULTS")"
fi
teardown

# 2. Nothing changed at all: every image is skipped and only the charts run.
#    This is the common case on main, where most commits touch no image input.
#
#    Also the regression test for the trailing-newline bug: MANIFEST_3 comes
#    from a command substitution, so its last line has no newline, and a plain
#    `read` loop drops that line at EOF. gamma is last, so before the fix it was
#    never compared and could never be skipped.
setup "$MANIFEST_3" "$ALL_PUBLISHED"
OUT=$(run_script)
LOG=$(cat "$STUB_RUN_LOG")
if [ "$LOG" = "//bazel/images:push_charts" ]; then
	pass "pushes no images when every digest is already published"
else
	fail "pushes no images when every digest is already published" "$LOG"
fi
teardown

# The lookups run at the same time, and each answer goes to its own image: the
# results keep the manifest's order, and only the unpublished image is pushed.
setup "$MANIFEST_3" "ghcr.io/jomcgi/homelab/alpha@sha256:aaa
ghcr.io/jomcgi/homelab/gamma@sha256:ccc"
OUT=$(STUB_LOOKUPS_AT_ONCE=3 run_script)
EXPECTED=$(printf 'test-run\t%s\t//projects/%s:image.push\tghcr.io/jomcgi/homelab/%s\t%s\n' \
	skipped alpha alpha sha256:aaa \
	skipped gamma gamma sha256:ccc \
	pushed beta beta sha256:bbb)
if [ "$(cat "$STUB_VERIFY_RESULTS")" = "$EXPECTED" ]; then
	pass "looks up every image at the same time"
else
	fail "looks up every image at the same time" "$(cat "$STUB_VERIFY_RESULTS")"
fi
teardown

# 3. FAIL CLOSED: a registry that will not answer must not be read as
#    "already there". A broken crane pushes everything.
setup "$MANIFEST_3" "" broken
OUT=$(run_script)
LOG=$(cat "$STUB_RUN_LOG")
if grep -q "alpha:image.push" <<<"$LOG" &&
	grep -q "beta:image.push" <<<"$LOG" &&
	grep -q "gamma:image.push" <<<"$LOG"; then
	pass "pushes everything when the registry lookup fails"
else
	fail "pushes everything when the registry lookup fails" "$LOG"
fi
teardown

# FAIL CLOSED: what a lookup prints before it fails is no answer, even when it
# is the right digest.
setup "$MANIFEST_3" "$ALL_PUBLISHED"
OUT=$(STUB_LOOKUP_STATUS=1 run_script)
if [ "$(grep -c "image.push" "$STUB_RUN_LOG")" = 3 ]; then
	pass "pushes an image whose lookup prints its digest and then fails"
else
	fail "pushes an image whose lookup prints its digest and then fails" "$(cat "$STUB_RUN_LOG")"
fi
teardown

# 4. FAIL CLOSED: a blank digest is not a match, even against a stub crane that
#    would happily say yes to "repo@".
setup "$(printf '%s\t%s\t%s\t%s\n' "//projects/alpha:image.push" "ghcr.io/jomcgi/homelab/alpha" "" "tag-alpha")" \
	"ghcr.io/jomcgi/homelab/alpha@"
OUT=$(run_script)
if grep -q "alpha:image.push" "$STUB_RUN_LOG"; then
	pass "pushes an image whose manifest digest is blank"
else
	fail "pushes an image whose manifest digest is blank" "$(cat "$STUB_RUN_LOG")"
fi
teardown

# 5. FAIL CLOSED: manifest drift. gamma is in push_all but absent from the
#    manifest, so it must be pushed unconditionally and say so. Without this
#    the deploy would look green while never publishing gamma.
setup "$(printf '%s\t%s\t%s\n' \
	"//projects/alpha:image.push" "ghcr.io/jomcgi/homelab/alpha" "sha256:aaa" \
	"//projects/beta:image.push" "ghcr.io/jomcgi/homelab/beta" "sha256:bbb")" \
	"$ALL_PUBLISHED"
OUT=$(run_script)
LOG=$(cat "$STUB_RUN_LOG")
if grep -q "gamma:image.push" <<<"$LOG" && grep -q "not in the digest manifest" <<<"$OUT"; then
	pass "pushes an image missing from the manifest and warns"
else
	fail "pushes an image missing from the manifest and warns" "$LOG"$'\n'"$OUT"
fi
teardown

# 6. A chart target is not an image: it must never be treated as one, and it
#    must not appear in the uncovered-images warning. REGRESSION TEST for the
#    comm collation bug, which reported a chart present in both push_all and
#    push_charts as uncovered and pushed it a second time.
setup "$MANIFEST_3" "$ALL_PUBLISHED"
OUT=$(run_script)
if grep -q "chart.push" <<<"$OUT"; then
	fail "never treats a chart target as an uncovered image" "$OUT"
else
	pass "never treats a chart target as an uncovered image"
fi
teardown

# 7. Charts publish LAST. A chart pins image digests, so publishing it before
#    its images have finished uploading is the race 819a36cc2 had to work
#    around when push_all ran everything concurrently.
setup "$MANIFEST_3" ""
OUT=$(run_script)
if [ "$(tail -1 "$STUB_RUN_LOG")" = "//bazel/images:push_charts" ]; then
	pass "publishes charts after every image push"
else
	fail "publishes charts after every image push" "$(cat "$STUB_RUN_LOG")"
fi
teardown

# 8. An empty manifest means the build did not produce what we asked for.
#    Guessing would either skip everything or push everything; both are worse
#    than stopping, because the format stage that would catch it runs later.
setup "" ""
if run_script >/dev/null 2>&1; then
	fail "fails loudly on an empty manifest" "expected a non-zero exit"
else
	pass "fails loudly on an empty manifest"
fi
teardown

# The tools come from the build output. Another repository's file of the same
# name is not the tool, and a missing tool stops the run before any push.
tools_from_build() {
	mkdir -p "$WORK/bazel-bin/external/other_toolchain"
	printf '#!/bin/sh\nexit 1\n' | tee "$WORK"/bazel-bin/external/other_toolchain/{crane,helm,yq} >/dev/null
	chmod +x "$WORK"/bazel-bin/external/other_toolchain/*
	TOOLS_FROM_BUILD=1 run_script
}
setup "$MANIFEST_3" "$ALL_PUBLISHED"
OUT=$(tools_from_build)
EXPECTED=$(printf '%s\n' "$WORK"/bazel-bin/external/multitool/tools/{helm/helm,yq/yq})
if [ "$(cat "$STUB_VERIFY_TOOLS")" = "$EXPECTED" ] && [ "$(cat "$STUB_RUN_LOG")" = "//bazel/images:push_charts" ]; then
	pass "takes crane, helm and yq from the build output"
else
	fail "takes crane, helm and yq from the build output" "$OUT"
fi
teardown
for tool in crane helm yq; do
	setup "$MANIFEST_3" ""
	if OUT=$(STUB_MISSING_TOOL=$tool tools_from_build); then
		fail "a missing $tool stops the run before any push" "$OUT"
	elif grep -q "ERROR: $tool not found" <<<"$OUT" && [ ! -s "$STUB_RUN_LOG" ]; then
		pass "a missing $tool stops the run before any push"
	else
		fail "a missing $tool stops the run before any push" "$OUT"
	fi
	teardown
done

# 9. An image push must build its runfiles tree. preset.bazelrc sets
#    `common --nobuild_runfile_links` repo-wide, and apko_push.sh.tpl resolves
#    IMAGE_DIR through rlocation, which without a tree falls back to the
#    manifest and cannot resolve a DIRECTORY. Without the flag every push dies
#    on `jq: Could not open file .../image/index.json` (#4685).
#
#    Pinned as a command line rather than as behaviour because the failure needs
#    a bazel-built binary on a remote runner, which no local test reproduces.
#    The reason it needs pinning at all is that this branch does not run when
#    every image is content-identical, so a regression here stays invisible
#    until the next commit that genuinely publishes something.
setup "$MANIFEST_3" ""
OUT=$(run_script)
IMAGE_ARGV=$(grep "alpha:image.push" "$STUB_ARGV_LOG" || true)
if [ -z "$IMAGE_ARGV" ]; then
	fail "image push builds its runfiles tree" "no image push was recorded"
elif grep -q -- "--build_runfile_links" <<<"$IMAGE_ARGV"; then
	pass "image push builds its runfiles tree"
else
	fail "image push builds its runfiles tree" "$IMAGE_ARGV"
fi
teardown

# 10. And it must NOT carry a download-mode override. 57c2dd16c added
#     --remote_download_outputs=all on the theory that the layout was stranded
#     in CAS. It was not the cause and it did not fix anything, but it does pull
#     every layer of every changed image to the runner, which is exactly the
#     BuildBuddy egress push-changed.sh exists to cut (PR #4586, 488 GB/day).
#     Measured on a runner: --build_runfile_links alone materialises the layout.
setup "$MANIFEST_3" ""
OUT=$(run_script)
IMAGE_ARGV=$(grep "alpha:image.push" "$STUB_ARGV_LOG" || true)
if grep -q -- "--remote_download_outputs" <<<"$IMAGE_ARGV"; then
	fail "image push does not pay for a download-mode override" "$IMAGE_ARGV"
else
	pass "image push does not pay for a download-mode override"
fi
teardown

# 11. The floating tools tag follows the published digest even when the image
#     itself was SKIPPED as already present. This is the case that bit: every
#     push carries only the stamped tag, so once the branch tag was dropped
#     from remote_tags nothing moved `:main` again and fresh bootstraps pulled
#     a fossil. A skip must still repair a stale tag.
setup "$MANIFEST_3" "$ALL_PUBLISHED"
tools_version_alpha
OUT=$(STUB_TOOLS_TAG_DIGEST=sha256:old run_script)
if grep -qxF "ghcr.io/jomcgi/homelab/alpha@sha256:aaa main" "$STUB_TAG_LOG"; then
	pass "stale floating tools tag is moved to the published digest on the skip path"
else
	fail "stale floating tools tag is moved to the published digest on the skip path" "$OUT
tag.log: $(cat "$STUB_TAG_LOG")"
fi
teardown

# With the same stale tag, verifier rejection must stop the publisher.
setup "$MANIFEST_3" "$ALL_PUBLISHED"
tools_version_alpha
if OUT=$(STUB_TOOLS_TAG_DIGEST=sha256:old STUB_VERIFY_STATUS=1 run_script); then
	fail "rejected chart verification fails the publisher" "$OUT"
elif [ -s "$STUB_VERIFY_RESULTS" ] && [ ! -s "$STUB_TAG_LOG" ]; then
	pass "rejected chart verification leaves the stale floating tag alone"
else
	fail "rejected chart verification leaves the stale floating tag alone" "$OUT
tag.log: $(cat "$STUB_TAG_LOG")"
fi
teardown

# 12. A tag that does not exist yet is created the same way, after a push.
setup "$MANIFEST_3" ""
tools_version_alpha
OUT=$(run_script)
if grep -qxF "ghcr.io/jomcgi/homelab/alpha@sha256:aaa main" "$STUB_TAG_LOG"; then
	pass "missing floating tools tag is created after a push"
else
	fail "missing floating tools tag is created after a push" "$OUT
tag.log: $(cat "$STUB_TAG_LOG")"
fi
teardown

# 13. A tag already at the published digest is left alone: no registry write
#     per deploy for an image that did not change.
setup "$MANIFEST_3" "$ALL_PUBLISHED"
tools_version_alpha
OUT=$(STUB_TOOLS_TAG_DIGEST=sha256:aaa run_script)
if [ ! -s "$STUB_TAG_LOG" ]; then
	pass "current floating tools tag is not rewritten"
else
	fail "current floating tools tag is not rewritten" "tag.log: $(cat "$STUB_TAG_LOG")"
fi
teardown

# 14. The retag runs AFTER the charts are published and verified, and a registry
#     error moving the tag warns instead of failing the deploy: nothing in the
#     cluster reads this tag, so it must not be able to hold a rollout hostage.
setup "$MANIFEST_3" ""
tools_version_alpha
STUB_TAG_FAIL=1
export STUB_TAG_FAIL
OUT=$(run_script) && STATUS=0 || STATUS=$?
unset STUB_TAG_FAIL
if [ "$STATUS" -eq 0 ] && grep -q "WARNING: could not point" <<<"$OUT" && grep -q "push_charts" "$STUB_RUN_LOG"; then
	pass "a failed retag warns after the charts are published"
else
	fail "a failed retag warns after the charts are published" "status=$STATUS
$OUT"
fi
teardown

# 15. No published digest for the tools repo this run (its stamped-tag lookup
#     came back empty) leaves the tag alone and says so, instead of going quiet
#     the way the original bug did.
setup "$MANIFEST_3" ""
printf 'ghcr.io/jomcgi/homelab/delta:main\n' >"$WORK/.tools-version"
OUT=$(run_script)
if grep -q "no published digest recorded for ghcr.io/jomcgi/homelab/delta" <<<"$OUT" && [ ! -s "$STUB_TAG_LOG" ]; then
	pass "an unrecorded tools digest warns and does not retag"
else
	fail "an unrecorded tools digest warns and does not retag" "$OUT"
fi
teardown

# 16. Only the tools image gets a floating tag. Nothing retags beta or gamma.
setup "$MANIFEST_3" ""
tools_version_alpha
OUT=$(run_script)
if grep -qE 'beta|gamma' "$STUB_TAG_LOG"; then
	fail "only the tools image is retagged" "tag.log: $(cat "$STUB_TAG_LOG")"
else
	pass "only the tools image is retagged"
fi
teardown

# 17. Check only selected image runfiles, and finish all checks before the first
#     image or chart push. Registry-proven images retain the cheap skip path.
setup "$MANIFEST_3" "ghcr.io/jomcgi/homelab/alpha@sha256:aaa"
OUT=$(run_script)
EXPECTED=$(printf '%s\n' \
	"query labels(tars, deps(//projects/beta:image, 3))" \
	"check //projects/beta:image.push" \
	"query labels(tars, deps(//projects/gamma:image, 3))" \
	"check //projects/gamma:image.push" \
	"push //projects/beta:image.push" \
	"push //projects/gamma:image.push" \
	"push //bazel/images:push_charts")
if [ "$(cat "$STUB_ORDER_LOG")" = "$EXPECTED" ]; then
	pass "all selected layouts are checked before any push"
else
	fail "all selected layouts are checked before any push" "$(cat "$STUB_ORDER_LOG")"
fi
teardown

# 18. An unreadable later image cannot leave earlier images or charts published.
setup "$MANIFEST_3" ""
export STUB_PREFLIGHT_FAIL="//projects/beta:image.push"
if OUT=$(run_script); then
	fail "unreadable layout stops publication" "$OUT"
elif [ -s "$STUB_RUN_LOG" ] || [ -s "$STUB_VERIFY_RESULTS" ] || [ -s "$STUB_TAG_LOG" ]; then
	fail "unreadable layout stops publication" "$(cat "$STUB_ORDER_LOG")"
else
	pass "unreadable layout stops publication before registry writes"
fi
unset STUB_PREFLIGHT_FAIL
teardown

# 19. A layered image downloads its own layer tars, top-level, before its layout
#     check. Under --remote_download_minimal a layer blob otherwise dangles.
setup "$MANIFEST_3" "ghcr.io/jomcgi/homelab/alpha@sha256:aaa
ghcr.io/jomcgi/homelab/gamma@sha256:ccc"
export STUB_LAYERED_IMAGE="//projects/beta:image.push"
export STUB_LAYERS="//bazel/tools/image:prettier_tar"
OUT=$(run_script)
EXPECTED=$(printf '%s\n' \
	"query labels(tars, deps(//projects/beta:image, 3))" \
	"build --config=ci --stamp --experimental_check_output_files --remote_download_toplevel //bazel/tools/image:prettier_tar" \
	"check //projects/beta:image.push" \
	"push //projects/beta:image.push" \
	"push //bazel/images:push_charts")
if [ "$(cat "$STUB_ORDER_LOG")" = "$EXPECTED" ]; then
	pass "layer tars are downloaded before the layout check"
else
	fail "layer tars are downloaded before the layout check" "$(cat "$STUB_ORDER_LOG")"
fi
# The push itself must also re-check outputs, or its runfiles stay remote.
if grep -q -- "--experimental_check_output_files" "$STUB_ARGV_LOG"; then
	pass "image push re-checks remote outputs"
else
	fail "image push re-checks remote outputs" "$(cat "$STUB_ARGV_LOG")"
fi
unset STUB_LAYERED_IMAGE STUB_LAYERS
teardown

# 20. The chart multirun re-checks remote outputs too. A chart without images
#     reuses its unstamped .package output from an earlier invocation, and
#     without the check that .tgz stays remote and rlocation returns "".
setup "$MANIFEST_3" "ghcr.io/jomcgi/homelab/alpha@sha256:aaa
ghcr.io/jomcgi/homelab/beta@sha256:bbb
ghcr.io/jomcgi/homelab/gamma@sha256:ccc"
OUT=$(run_script)
if grep -E -- "^run //bazel/images:push_charts .*--experimental_check_output_files" "$STUB_ARGV_LOG" >/dev/null; then
	pass "chart push re-checks remote outputs"
else
	fail "chart push re-checks remote outputs" "$(cat "$STUB_ARGV_LOG")"
fi
teardown

# 21. Another run writes a chart version to main while this one pushes images.
#     push.sh.tpl compares with origin/main, so the charts must see that commit.
setup "$MANIFEST_3" "$ALL_PUBLISHED"
person=(git -C "$WORK" -c user.name=person -c user.email=person@example.invalid)
git init --quiet --bare --initial-branch=main "$WORK/origin.git"
"${person[@]}" init --quiet --initial-branch=main
"${person[@]}" remote add origin "$WORK/origin.git"
"${person[@]}" commit --quiet --allow-empty -m "this run"
"${person[@]}" push --quiet origin main
"${person[@]}" commit --quiet --allow-empty -m "another run"
EXPECTED=$("${person[@]}" rev-parse HEAD)
"${person[@]}" push --quiet "$WORK/origin.git" main
"${person[@]}" reset --quiet --hard HEAD~1
OUT=$(run_script)
if [ "$(cat "$STUB_MAIN_LOG")" = "$EXPECTED" ]; then
	pass "reads main again before the charts"
else
	fail "reads main again before the charts" "$OUT"
fi
# Without the remote, the charts compare with the main that the run knows.
rm -r "$WORK/origin.git"
if OUT=$(run_script) && [ "$(cat "$STUB_MAIN_LOG")" = "$EXPECTED" ] &&
	grep -q "WARNING: could not fetch main" <<<"$OUT"; then
	pass "a failed fetch does not stop the charts"
else
	fail "a failed fetch does not stop the charts" "$OUT"
fi
teardown

# A query failure defers to the layout check. When alpha is readable,
# fail beta's layout so the log shows how far preflight got before aborting.
alpha="//projects/alpha:image.push"
beta="//projects/beta:image.push"
alpha_query="query labels(tars, deps(//projects/alpha:image, 3))"
beta_query="query labels(tars, deps(//projects/beta:image, 3))"
for unreadable in "$alpha" "$beta"; do
	setup "$MANIFEST_3" ""
	tools_version_alpha
	EXPECTED=$(printf '%s\n' "$alpha_query" "check $alpha")
	if [ "$unreadable" = "$beta" ]; then
		EXPECTED+=$(printf '\n%s\n%s' "$beta_query" "check $beta")
	fi
	if OUT=$(STUB_QUERY_FAIL="$alpha" STUB_PREFLIGHT_FAIL="$unreadable" run_script); then
		fail "unreadable $unreadable stops publication after a query failure" "$OUT"
	elif grep -qF "WARNING: could not list layer tars for $alpha" <<<"$OUT" &&
		[ "$(cat "$STUB_ORDER_LOG")" = "$EXPECTED" ] && [ ! -s "$STUB_RUN_LOG" ] && [ ! -s "$STUB_TAG_LOG" ]; then
		pass "failed query checks layouts through $unreadable before aborting"
	else
		fail "failed query checks layouts through $unreadable before aborting" "$OUT
$(cat "$STUB_ORDER_LOG" "$STUB_TAG_LOG")"
	fi
	teardown
done

# Alpha is ready, but a failed download for beta must abort before its check.
setup "$MANIFEST_3" ""
tools_version_alpha
layer="//bazel/tools/image:prettier_tar"
EXPECTED=$(printf '%s\n' "$alpha_query" "check $alpha" "$beta_query" \
	"build --config=ci --stamp --experimental_check_output_files --remote_download_toplevel $layer")
if OUT=$(STUB_LAYERED_IMAGE="$beta" STUB_LAYERS="$layer" STUB_LAYER_BUILD_FAIL=1 run_script); then
	fail "failed layer download stops publication" "$OUT"
elif [ "$(cat "$STUB_ORDER_LOG")" = "$EXPECTED" ] && [ ! -s "$STUB_RUN_LOG" ] && [ ! -s "$STUB_TAG_LOG" ]; then
	pass "failed layer download stops publication after an earlier layout passed"
else
	fail "failed layer download stops publication after an earlier layout passed" "$OUT
$(cat "$STUB_ORDER_LOG" "$STUB_TAG_LOG")"
fi
teardown

# The manifest's missing-target fallback must not bypass the private check.
for harness in harness/claude harness/codex reviewer/harness; do
	private_label="//projects/factory/$harness:image.push"
	private_repo="ghcr.io/jomcgi/homelab/projects/factory/$harness"
	setup "$MANIFEST_3" "$ALL_PUBLISHED"
	sed -i "/\"\/\/projects\/gamma:image.push\",/a\\        \"$private_label\"," "$WORK/bazel/images/BUILD"
	if OUT=$(run_script); then
		fail "$harness requires its exact destination in the manifest" "expected a non-zero exit"
	elif grep -q "has no matching harness package" <<<"$OUT" && ! grep -qF "$private_label" "$STUB_RUN_LOG"; then
		pass "$harness requires its exact destination in the manifest"
	else
		fail "$harness requires its exact destination in the manifest" "$OUT"
	fi

	printf '\n%s\t%s\t%s\t%s\n' "$private_label" "$private_repo" "sha256:private" "tag-private" >>"$WORK/bazel-bin/bazel/images/digests/manifest.txt"
	mkdir -p "$WORK/bazel/images/push"
	cat >"$WORK/bazel/images/push/private_harness_package.py" <<'STUB'
import os
import sys

assert sys.argv[1] == os.environ["EXPECTED_PRIVATE_REPO"]
sys.exit("private visibility was refused")
STUB
	if OUT=$(EXPECTED_PRIVATE_REPO="$private_repo" run_script); then
		fail "private refusal stops the $harness upload" "expected a non-zero exit"
	elif grep -q "private visibility was refused" <<<"$OUT" && ! grep -qF "$private_label" "$STUB_RUN_LOG"; then
		pass "private refusal stops the $harness upload"
	else
		fail "private refusal stops the $harness upload" "$OUT"
	fi
	if [ "$harness" = "reviewer/harness" ]; then
		cat >"$WORK/bazel/images/push/private_harness_package.py" <<'STUB'
import os
import sys

if "--existing-only" in sys.argv and os.getenv("POST_PUSH_PUBLIC"):
    sys.exit("published package is public")
STUB
		if OUT=$(STUB_REVIEWER_DIGEST=sha256:wrong run_script); then
			fail "reject mismatched reviewer digest" "$OUT"
		elif ! grep -q "differs from its build manifest" <<<"$OUT"; then
			fail "missing reviewer digest diagnostic" "$OUT"
		fi
		if OUT=$(POST_PUSH_PUBLIC=1 run_script); then
			fail "reject public reviewer package after upload" "$OUT"
		elif ! grep -q "published package is public" <<<"$OUT"; then
			fail "missing reviewer privacy diagnostic" "$OUT"
		fi
		if OUT=$(run_script) && grep -qF "Verified private reviewer harness $private_repo@sha256:private" <<<"$OUT"; then
			pass "record verified reviewer package and digest"
		else
			fail "record verified reviewer package and digest" "$OUT"
		fi
	fi
	teardown
done

echo ""
if [ "$FAILURES" -ne 0 ]; then
	echo "$FAILURES test(s) failed"
	exit 1
fi
echo "All push-changed.sh tests passed"
