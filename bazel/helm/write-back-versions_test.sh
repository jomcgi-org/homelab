#!/usr/bin/env bash
# Unit tests for write-back-versions.sh.
#
# The script commits the versions main just published back to main, monotonically
# and in one commit. The behaviour under test is git ref manipulation against a
# real remote, so these drive it against throwaway repositories: a bare repo
# standing in for origin, and a clone standing in for the CI workspace.
set -o errexit -o nounset -o pipefail

SCRIPT_REL="bazel/helm/write-back-versions.sh"
SCRIPT=""
for candidate in \
	"${RUNFILES_DIR:-}/_main/${SCRIPT_REL}" \
	"${TEST_SRCDIR:-}/_main/${SCRIPT_REL}" \
	"${BASH_SOURCE[0]%/*}/write-back-versions.sh"; do
	if [[ -f "$candidate" ]]; then
		SCRIPT="$candidate"
		break
	fi
done
if [[ -z "$SCRIPT" ]]; then
	echo "ERROR: cannot locate write-back-versions.sh in runfiles" >&2
	exit 1
fi
# Absolute: every case runs the script from inside a throwaway clone.
SCRIPT="$(cd "$(dirname "$SCRIPT")" && pwd)/$(basename "$SCRIPT")"

TMP="${TEST_TMPDIR:-$(mktemp -d)}"
FAILURES=0

expect() {
	local what="$1" want="$2" got="$3" why="$4"
	if [[ "$want" == "$got" ]]; then
		echo "ok: ${what} (${why})"
	else
		echo "FAIL: ${what}: want '${want}', got '${got}' (${why})" >&2
		FAILURES=$((FAILURES + 1))
	fi
}

# Build an origin (bare) plus a clone, with one chart at the given version.
# Echoes the clone path.
new_env() {
	local name="$1" version="$2"
	local origin="$TMP/${name}.git" seed="$TMP/${name}-seed" clone="$TMP/${name}"

	# --initial-branch is load-bearing on BOTH repos. Without it the branch name
	# comes from the ambient init.defaultBranch, which is `main` on a configured
	# dev machine and `master` in the CI sandbox. The bare repo's HEAD then
	# points at a ref that never gets created, the clone comes up with no
	# working tree at all ("remote HEAD refers to nonexistent ref"), and the
	# later cases push commits built on nothing.
	git init --quiet --bare --initial-branch=main "$origin"
	mkdir -p "$seed/projects/demo/chart" "$seed/projects/demo/deploy"
	git -C "$seed" init --quiet --initial-branch=main
	git -C "$seed" config user.email "t@e.com"
	git -C "$seed" config user.name "t"
	printf 'name: demo\nversion: %s\n' "$version" >"$seed/projects/demo/chart/Chart.yaml"
	# Multi-source, as every real deploy/application.yaml in this repo is: the
	# chart source pinned to a semver, and a $values source pinned to a GIT REF.
	# The git ref must survive the write-back untouched.
	cat >"$seed/projects/demo/deploy/application.yaml" <<-YAML
		spec:
		  sources:
		    - repoURL: oci://ghcr.io/jomcgi/homelab/charts
		      chart: demo
		      targetRevision: ${version}
		    - repoURL: https://github.com/jomcgi/homelab
		      targetRevision: HEAD
		      ref: values
	YAML
	git -C "$seed" add -A
	git -C "$seed" commit --quiet -m "chore: seed ${version}"
	git -C "$seed" push --quiet "$origin" main

	git clone --quiet "$origin" "$clone"
	git -C "$clone" config user.email "t@e.com"
	git -C "$clone" config user.name "t"
	echo "$clone"
}

digest_of() { printf 'sha256:%s' "$(printf '%s' "$1" | sha256sum | cut -c1-64)"; }

# record <dir> <chart> <chart dir> <version> [content]: what push.sh.tpl records.
# Each version has its own content if the case does not name one.
record() {
	local dir="$1" chart="$2" chart_dir="$3" version="$4"
	mkdir -p "$dir"
	printf '%s %s %s\n' "$chart_dir" "$version" "$(digest_of "${5:-$version}")" >"${dir}/${chart}"
}

# Read the version out of a file as it exists on origin/main. Uses the LAST
# field, because targetRevision is a list item ("- targetRevision: 0.1.3") and
# $2 there is the key, not the value.
version_on_main() {
	local clone="$1" path="$2"
	git -C "$clone" show "origin/main:${path}" 2>/dev/null |
		grep -E '^version:|targetRevision:' | head -1 | awk '{print $NF}'
}

# 1. No record directory at all: succeeds and does nothing. This is the "no
# chart changed in this merge" path, which is the common case.
clone=$(new_env norecords 0.1.0)
(cd "$clone" && bash "$SCRIPT" "$TMP/does-not-exist" >/dev/null 2>&1)
expect "missing record dir is a no-op" "0" "$?" "exit status"

# 2. A higher published version is written to BOTH files in one commit.
clone=$(new_env happy 0.1.0)
published_source=$(git -C "$clone" rev-parse HEAD)
record "$TMP/rec-happy" demo projects/demo/chart 0.1.3
(cd "$clone" && bash "$SCRIPT" "$TMP/rec-happy" >/dev/null 2>&1)
git -C "$clone" fetch --quiet origin main
expect "Chart.yaml written" "0.1.3" \
	"$(version_on_main "$clone" projects/demo/chart/Chart.yaml)" "published version"
expect "targetRevision written" "0.1.3" \
	"$(version_on_main "$clone" projects/demo/deploy/application.yaml)" "kept in step"
expect "publication source recorded" "$published_source" \
	"$(git -C "$clone" log -1 --format='%(trailers:key=Chart-Source-Commit,valueonly)' origin/main)" \
	"source commit can be correlated with the published versions"

# Main may advance while a publish is in flight. The new parent is not the
# source of the already-built charts, even though write-back must preserve it.
race_clone=$(new_env provenance-race 0.1.0)
race_source=$(git -C "$race_clone" rev-parse HEAD)
race_seed="$TMP/provenance-race-seed"
git -C "$race_seed" commit --quiet --allow-empty -m "fix: unrelated newer merge"
git -C "$race_seed" push --quiet "$TMP/provenance-race.git" main
race_parent=$(git -C "$race_seed" rev-parse HEAD)
record "$TMP/rec-provenance-race" demo projects/demo/chart 0.1.1
(cd "$race_clone" && bash "$SCRIPT" "$TMP/rec-provenance-race" >/dev/null 2>&1)
git -C "$race_clone" fetch --quiet origin main
expect "newer main preserved" "$race_parent" \
	"$(git -C "$race_clone" rev-parse origin/main^)" "write-back is based on current main"
expect "publication source survives newer main" "$race_source" \
	"$(git -C "$race_clone" log -1 --format='%(trailers:key=Chart-Source-Commit,valueonly)' origin/main)" \
	"provenance names the build checkout, not the write-back parent"

# The $values source's git ref must be untouched. A loose targetRevision match
# would rewrite it to a chart version and break the values source, taking the
# Application down with it.
expect "git ref survives" "1" \
	"$(git -C "$clone" show origin/main:projects/demo/deploy/application.yaml |
		grep -c 'targetRevision: HEAD')" "\$values ref not rewritten"

# 3. MONOTONIC. A slow publish for an older commit must not walk main backwards.
# Without this, targetRevision regresses and ArgoCD silently rolls production
# back to the older chart.
clone=$(new_env monotonic 0.2.0)
record "$TMP/rec-mono" demo projects/demo/chart 0.1.5
(cd "$clone" && bash "$SCRIPT" "$TMP/rec-mono" >/dev/null 2>&1)
git -C "$clone" fetch --quiet origin main
expect "refuses to lower" "0.2.0" \
	"$(version_on_main "$clone" projects/demo/chart/Chart.yaml)" "0.1.5 is older"

# Two publish runs overlap. Whichever run ends last, main must name the content
# of the newer commit, and content that main has must keep its version. Main
# starts at 0.1.1 with content A. The older run has 0.1.2, the newer run 0.1.3.
two_runs() {
	local run base
	base=$(new_env "$1" 0.1.0)
	finish "$base" 0.1.1 A >/dev/null
	mkdir -p "$TMP/$1-seed/projects/other/chart"
	printf 'name: other\nversion: 0.1.0\n' >"$TMP/$1-seed/projects/other/chart/Chart.yaml"
	git -C "$TMP/$1-seed" add -A
	for run in older newer; do
		git -C "$TMP/$1-seed" pull --quiet "$TMP/$1.git" main
		git -C "$TMP/$1-seed" commit --quiet --allow-empty -m "fix: $run merge"
		git -C "$TMP/$1-seed" push --quiet "$TMP/$1.git" main
		git clone --quiet "$TMP/$1.git" "$TMP/$1-$run"
	done
	OLDER="$TMP/$1-older" NEWER="$TMP/$1-newer"
}
# finish <checkout> <version> <content>: prints the version that main names then.
finish() {
	record "$1.records" demo projects/demo/chart "$2" "$3"
	(cd "$1" && bash "$SCRIPT" "$1.records" --record-publication >"$TMP/log" 2>&1) || echo "exit $?"
	git -C "$1" fetch --quiet origin main
	version_on_main "$1" projects/demo/chart/Chart.yaml
}

two_runs newer-same
expect "newer run without a change" 0.1.1 "$(finish "$NEWER" 0.1.1 A)" "it kept the version"
expect "older change after it" 0.1.1 "$(finish "$OLDER" 0.1.2 B)" "main must not get older content"
expect "receipt keeps the older version" "projects/demo/chart 0.1.2" \
	"$(git -C "$OLDER" log -1 --format='%(trailers:key=Chart-Published,valueonly,separator=)' origin/main)" \
	"each complete run has a receipt"

two_runs newer-change
expect "newer change" 0.1.3 "$(finish "$NEWER" 0.1.3 C)" "new content"
expect "older change after the newer one" 0.1.3 "$(finish "$OLDER" 0.1.2 B)" "main must not get older content"

two_runs in-order
expect "older change" 0.1.2 "$(finish "$OLDER" 0.1.2 B)" "new content"
expect "newer change after it" 0.1.3 "$(finish "$NEWER" 0.1.3 C)" "new content"

two_runs in-order-same
expect "older change first" 0.1.2 "$(finish "$OLDER" 0.1.2 B)" "new content"
expect "newer run with the same content" 0.1.2 "$(finish "$NEWER" 0.1.3 B)" "a second version restarts workloads"

two_runs in-order-revert
expect "older change before a revert" 0.1.2 "$(finish "$OLDER" 0.1.2 B)" "new content"
expect "newer revert" 0.1.3 "$(finish "$NEWER" 0.1.3 A)" "main has other content now"

# The newer commit reverts the older one. Its run kept 0.1.1, and then the older
# run wrote 0.1.2. The newer run publishes again, from its own commit. What its
# first attempt changed for another chart does not stay.
two_runs kept
cat >"$TMP/publish" <<PUBLISH
#!/usr/bin/env bash
git log -1 --format='%D: %s' >>"$TMP/published"
cp "$TMP/again/"* "$TMP/kept-newer.records" 2>/dev/null || true
PUBLISH
chmod +x "$TMP/publish"
export WRITE_BACK_PUBLISH="$TMP/publish"
record "$TMP/kept-newer.records" other projects/other/chart 0.1.3
record "$TMP/again" demo projects/demo/chart 0.1.3 A
record "$TMP/again" other projects/other/chart 0.1.0
expect "older change before the revert" 0.1.2 "$(finish "$OLDER" 0.1.2 B)" "new content"
expect "revert that kept its version" 0.1.3 "$(finish "$NEWER" 0.1.1 A)" "it publishes again"
expect "second publish" "HEAD -> main: fix: newer merge" "$(cat "$TMP/published")" "once, from the source commit"
expect "receipt of the second publish" "projects/demo/chart 0.1.3 projects/other/chart 0.1.0" \
	"$(git -C "$NEWER" log -1 --format='%(trailers:key=Chart-Published,valueonly,separator= )' origin/main)" \
	"the records of the first one are obsolete"
expect "other chart" 0.1.0 "$(version_on_main "$NEWER" projects/other/chart/Chart.yaml)" "first attempt leaves nothing"

# A second publish that does not help ends after the last attempt.
two_runs kept-again
rm -r "$TMP/again" "$TMP/published"
expect "older change before the next revert" 0.1.2 "$(finish "$OLDER" 0.1.2 B)" "new content"
expect "dry run of that revert" 0.1.2 "$(WRITE_BACK_DRY_RUN=1 finish "$NEWER" 0.1.1 A)" "it changes nothing"
expect "publishes of the dry run" no "$([[ -e "$TMP/published" ]] && echo yes || echo no)" "it publishes nothing"
expect "revert that cannot publish" "exit 1 0.1.2" "$(finish "$NEWER" 0.1.1 A | paste -sd ' ')" "fails closed"
expect "attempts" 5 "$(wc -l <"$TMP/published")" "no endless loop"
unset WRITE_BACK_PUBLISH

# The other run can also finish between the fetch and the push of this run. The
# hook does that: git runs it after it read the refs of the remote. The push is
# then refused, and the next attempt must decide again.
lose_race() {
	local loser="$1" winner="$2" version="$3" content="$4"
	record "$winner.records" demo projects/demo/chart "$version" "$content"
	cat >"$loser/.git/hooks/pre-push" <<-HOOK
		#!/usr/bin/env bash
		rm "\$0"
		unset \$(git rev-parse --local-env-vars)
		cd "$winner" && bash "$SCRIPT" "$winner.records" --record-publication
	HOOK
	chmod +x "$loser/.git/hooks/pre-push"
}
two_runs race-older
lose_race "$OLDER" "$NEWER" 0.1.1 A
expect "older change loses the race" 0.1.1 "$(finish "$OLDER" 0.1.2 B)" "main must not get older content"
expect "refused push" 1 "$(grep -c "another publish landed first" "$TMP/log")" "the hook ran"
two_runs race-newer
lose_race "$NEWER" "$OLDER" 0.1.2 B
expect "newer revert loses the race" 0.1.3 "$(finish "$NEWER" 0.1.3 A)" "main has other content now"

# 4. Republishing the version main already carries makes no commit at all, so
# the write-back cannot loop against itself.
clone=$(new_env noop 0.4.0)
before=$(git -C "$clone" rev-parse origin/main)
record "$TMP/rec-noop" demo projects/demo/chart 0.4.0
(cd "$clone" && bash "$SCRIPT" "$TMP/rec-noop" >/dev/null 2>&1)
git -C "$clone" fetch --quiet origin main
expect "equal version is a no-op" "$before" \
	"$(git -C "$clone" rev-parse origin/main)" "main unmoved"

# 5. Several charts land as ONE commit, not one per chart. This is the whole
# reason the write-back is batched outside the `jobs = 0` multirun.
clone=$(new_env batch 0.1.0)
mkdir -p "$clone/projects/other/chart" "$clone/projects/other/deploy"
printf 'name: other\nversion: 0.1.0\n' >"$clone/projects/other/chart/Chart.yaml"
cat >"$clone/projects/other/deploy/application.yaml" <<-YAML
	spec:
	  sources:
	    - repoURL: oci://ghcr.io/jomcgi/homelab/charts
	      targetRevision: 0.1.0
	    - repoURL: https://github.com/jomcgi/homelab
	      targetRevision: HEAD
YAML
git -C "$clone" add -A
git -C "$clone" commit --quiet -m "chore: add second chart"
git -C "$clone" push --quiet origin HEAD:main
base=$(git -C "$clone" rev-parse origin/main)
record "$TMP/rec-batch" demo projects/demo/chart 0.1.1
record "$TMP/rec-batch" other projects/other/chart 0.1.2
(cd "$clone" && bash "$SCRIPT" "$TMP/rec-batch" >/dev/null 2>&1)
git -C "$clone" fetch --quiet origin main
expect "two charts, one commit" "1" \
	"$(git -C "$clone" rev-list --count "${base}..origin/main")" "single write-back commit"
expect "first chart written" "0.1.1" \
	"$(version_on_main "$clone" projects/demo/chart/Chart.yaml)" "batched"
expect "second chart written" "0.1.2" \
	"$(version_on_main "$clone" projects/other/chart/Chart.yaml)" "batched"

# 6. The write-back commit is authored by the bot push.sh.tpl's loop guard looks
# for. If this drifts, main republishes forever.
expect "authored by the bot" "chart-version-bot" \
	"$(git -C "$clone" log -1 --format='%an' origin/main)" "loop guard depends on it"

# 7. A REPOSITORY RULE REFUSAL FAILS FAST instead of being retried as a race.
#
# On 2026-08-10 main's ruleset refused the write-back because the pushing
# identity could not bypass the required `pr-checks`. The loop reported it as
# "another publish landed first" and spent all five attempts on a condition that
# is identical every time. A pre-receive hook standing in for the ruleset lets
# this assert the two things that were wrong: the exit is immediate, and the
# reported cause is the real one.
clone=$(new_env ruleviolation 0.1.0)
origin="$TMP/ruleviolation.git"
mkdir -p "$origin/hooks"
cat >"$origin/hooks/pre-receive" <<'HOOK'
#!/usr/bin/env bash
echo "$(($(cat "$GIT_DIR/push-count" 2>/dev/null || echo 0) + 1))" >"$GIT_DIR/push-count"
echo "error: GH013: Repository rule violations found for refs/heads/main." >&2
echo "- Required status check \"pr-checks\" is expected." >&2
exit 1
HOOK
chmod +x "$origin/hooks/pre-receive"

record "$TMP/rec-rule" demo projects/demo/chart 0.1.4
set +e
rule_out=$(cd "$clone" && WRITE_BACK_TRIES=5 bash "$SCRIPT" "$TMP/rec-rule" 2>&1)
rule_rc=$?
set -e

expect "rule violation exits non-zero" "1" "$rule_rc" "retrying cannot fix it"
expect "pushed exactly once" "1" \
	"$(cat "$origin/push-count" 2>/dev/null || echo 0)" "no wasted retries"
if grep -q "another publish landed first" <<<"$rule_out"; then
	echo "FAIL: reported a rule violation as a lost race" >&2
	FAILURES=$((FAILURES + 1))
else
	echo "ok: reports the real cause (not a lost race)"
fi
if grep -q "repository rule" <<<"$rule_out"; then
	echo "ok: names the repository rule in the error"
else
	echo "FAIL: error does not name the repository rule" >&2
	FAILURES=$((FAILURES + 1))
fi

# Explicit publication completion is recorded even when no charts changed.
clone=$(new_env receipt-empty 0.1.0)
source=$(git -C "$clone" rev-parse HEAD)
(cd "$clone" && bash "$SCRIPT" "$TMP/rec-empty" --record-publication >/dev/null 2>&1)
git -C "$clone" fetch --quiet origin main
receipt=$(git -C "$clone" rev-parse origin/main)
expect "empty publication recorded" "true" \
	"$(git -C "$clone" log -1 --format='%(trailers:key=Chart-Publication-Complete,valueonly)' origin/main)" \
	"successful no-op is distinct from missing evidence"
expect "empty receipt preserves tree" "$(git -C "$clone" rev-parse "$source^{tree}")" \
	"$(git -C "$clone" rev-parse 'origin/main^{tree}')" "no artificial version bump"
expect "empty receipt names build" "$source" \
	"$(git -C "$clone" log -1 --format='%(trailers:key=Chart-Source-Commit,valueonly)' origin/main)" \
	"source identity survives the no-op path"
git -C "$clone" checkout --quiet --detach "$source"
(cd "$clone" && bash "$SCRIPT" "$TMP/rec-empty" --record-publication >/dev/null 2>&1)
git -C "$clone" fetch --quiet origin main
expect "publication replay is idempotent" "$receipt" \
	"$(git -C "$clone" rev-parse origin/main)" "a lost push response cannot create a second receipt"

# A newer publish may already have advanced main. The receipt still names the
# version THIS source published, and must never claim the concurrent version.
clone=$(new_env receipt-reused 0.2.0)
record "$TMP/rec-reused" demo projects/demo/chart 0.1.5
(cd "$clone" && bash "$SCRIPT" "$TMP/rec-reused" --record-publication >/dev/null 2>&1)
git -C "$clone" fetch --quiet origin main
expect "receipt keeps published version" "projects/demo/chart 0.1.5" \
	"$(git -C "$clone" log -1 --format='%(trailers:key=Chart-Published,valueonly)' origin/main)" \
	"unchanged files do not erase publication evidence"
expect "receipt cannot roll back main" "0.2.0" \
	"$(version_on_main "$clone" projects/demo/chart/Chart.yaml)" "monotonic write-back remains intact"

clone=$(new_env receipt-invalid 0.1.0)
source=$(git -C "$clone" rev-parse HEAD)
record "$TMP/rec-invalid" demo projects/demo/chart not-a-version
set +e
(cd "$clone" && bash "$SCRIPT" "$TMP/rec-invalid" --record-publication >/dev/null 2>&1)
invalid_rc=$?
set -e
expect "invalid receipt fails closed" "1" "$invalid_rc" "cannot attest malformed records"
git -C "$clone" fetch --quiet origin main
expect "invalid receipt leaves main untouched" "$source" \
	"$(git -C "$clone" rev-parse origin/main)" "no completion claim on failure"

clone=$(new_env receipt-multiline 0.1.0)
source=$(git -C "$clone" rev-parse HEAD)
record "$TMP/rec-multiline" demo projects/demo/chart 0.1.1
printf 'projects/demo/chart 0.1.2\n' >>"$TMP/rec-multiline/demo"
multiline_rc=0
(cd "$clone" && bash "$SCRIPT" "$TMP/rec-multiline" --record-publication >/dev/null 2>&1) || multiline_rc=$?
expect "multiline chart record fails closed" "1" "$multiline_rc" "every record contains exactly one chart and version"
git -C "$clone" fetch --quiet origin main
expect "multiline receipt leaves main untouched" "$source" \
	"$(git -C "$clone" rev-parse origin/main)" "no completion claim on failure"

# published-version.sh reads the digest of a release back from its receipt.
clone=$(new_env receipt-content 0.1.0)
record "$TMP/rec-content" demo projects/demo/chart 0.1.1 A
(cd "$clone" && bash "$SCRIPT" "$TMP/rec-content" --record-publication >/dev/null 2>&1)
git -C "$clone" fetch --quiet origin main
expect "receipt has the content" "projects/demo/chart $(digest_of A)" \
	"$(git -C "$clone" log -1 --format='%(trailers:key=Chart-Content,valueonly,separator=)' origin/main)" \
	"the next write-back compares with it"
for bad in "demo/chart 0.1.2" "demo/chart 0.1.2 sha256:0123" "demo/chart 0.1.2 $(digest_of A) more" \
	"gone/chart 0.1.2 $(digest_of A)"; do
	mkdir -p "$TMP/rec-content"
	echo "projects/$bad" >"$TMP/rec-content/demo"
	bad_rc=0
	(cd "$clone" && bash "$SCRIPT" "$TMP/rec-content" --record-publication >/dev/null 2>&1) || bad_rc=$?
	expect "record '$bad' fails closed" "1" "$bad_rc" "every record has a chart, a version and one digest"
done

clone=$(new_env receipt-duplicate 0.1.0)
source=$(git -C "$clone" rev-parse HEAD)
record "$TMP/rec-duplicate" demo projects/demo/chart 0.1.1
record "$TMP/rec-duplicate" duplicate projects/demo/chart 0.1.2
duplicate_rc=0
(cd "$clone" && bash "$SCRIPT" "$TMP/rec-duplicate" --record-publication >/dev/null 2>&1) || duplicate_rc=$?
expect "duplicate chart receipt fails closed" "1" "$duplicate_rc" "one source cannot attest two versions of a chart"
git -C "$clone" fetch --quiet origin main
expect "duplicate receipt leaves main untouched" "$source" \
	"$(git -C "$clone" rev-parse origin/main)" "no completion claim on failure"

if [[ "$FAILURES" -gt 0 ]]; then
	echo "${FAILURES} test(s) failed"
	exit 1
fi
echo "All write-back-versions tests passed"
