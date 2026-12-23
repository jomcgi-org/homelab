#!/usr/bin/env bash
# Tests for chart-version.sh and published-version.sh.
#
# Both read the git history, so each case makes a real throwaway repository.
set -o errexit -o nounset -o pipefail

HERE=""
for candidate in "${RUNFILES_DIR:-}/_main/bazel/helm" "${TEST_SRCDIR:-}/_main/bazel/helm" "${BASH_SOURCE[0]%/*}"; do
	if [[ -f "$candidate/chart-version.sh" ]]; then
		# Absolute, because each case runs the scripts in its own repository.
		HERE="$(cd "$candidate" && pwd)"
		break
	fi
done
if [[ -z "$HERE" ]]; then
	echo "ERROR: cannot locate chart-version.sh in runfiles" >&2
	exit 1
fi

TMP="${TEST_TMPDIR:-$(mktemp -d)}"
FAILURES=0

expect() {
	local what="$1" want="$2" got="$3"
	if [[ "$want" == "$got" ]]; then
		echo "ok: ${what}"
	else
		echo "FAIL: ${what}: want '${want}', got '${got}'" >&2
		FAILURES=$((FAILURES + 1))
	fi
}

commit() {
	local repo="$1" author="$2" message="$3"
	git -C "$repo" add -A
	git -C "$repo" -c user.name="$author" -c user.email=test@example.invalid \
		commit --quiet --allow-empty -m "$message"
}

# new_repo <name> <version>: a repository whose chart has a handwritten version.
new_repo() {
	REPO="$TMP/$1"
	mkdir -p "$REPO/projects/demo/chart"
	git -C "$REPO" init --quiet --initial-branch=main
	printf 'apiVersion: v2\nname: demo\nversion: %s\n' "$2" >"$REPO/projects/demo/chart/Chart.yaml"
	commit "$REPO" person "feat(demo): add the chart"
}

# write_back <source commit> <version> [content]: the commit of write-back-versions.sh.
write_back() {
	local chart="$REPO/projects/demo/chart/Chart.yaml" current
	current=$(sed -n 's/^version: //p' "$chart")
	if [[ "$(printf '%s\n%s\n' "$current" "$2" | sort -V | tail -1)" != "$current" ]]; then
		sed -i "s/^version:.*/version: $2/" "$chart"
	fi
	commit "$REPO" chart-version-bot "chore(charts): publish 1 chart version(s)

projects/demo/chart: ${current} -> $2

Chart-Source-Commit: $1
Chart-Publication-Complete: true
Chart-Published: projects/demo/chart $2
Chart-Content: projects/demo/chart ${3:-sha256:demo}
Chart-Published: projects/other/chart 7.0.0
Chart-Content: projects/other/chart sha256:other"
}

number() { (cd "$REPO" && bash "$HERE/chart-version.sh" "${1:-projects/demo/chart}" 2>"$TMP/log") || echo "exit $?"; }
published() {
	(
		cd "$REPO"
		# shellcheck source=bazel/helm/published-version.sh
		source "$HERE/published-version.sh"
		published_version "$1" "${2:-projects/demo/chart}" 2>"$TMP/log" || echo "exit $?"
	)
}
head_of() { git -C "$REPO" rev-parse "${1:-HEAD}"; }

# 1. Each commit takes one step from the handwritten version.
cases=0
after() {
	local what="$1" start="$2" want="$3" subject
	shift 3
	cases=$((cases + 1))
	new_repo "step$cases" "$start"
	for subject in "$@"; do
		commit "$REPO" person "$subject"
	done
	expect "$what" "$want" "$(number)"
}
after "no commit keeps the version" 0.1.0 0.1.0
after "each patch is a step" 0.1.8 0.1.11 "fix: one" "chore(demo): two" "docs: three"
after "a subject outside the convention is a patch" 0.881.30 0.881.31 "Point the site at the factory"
after "a type that starts with feat is a patch" 0.1.0 0.1.1 "feature: one"
after "a feature is a minor" 0.1.4 0.2.0 "feat: one"
after "each feature is a step" 0.1.0 0.3.1 "feat: one" "fix: two" "feat(demo): three" "fix: four"
after "a breaking change before 1.0 is a minor" 0.1.4 0.2.1 "fix(demo)!: one" "fix: two"
after "a breaking change from 1.0 is a major" 1.4.2 2.0.1 "feat!: one" "fix: two"
after "a feature from 1.0 is a minor" 1.4.2 1.5.0 "feat: one"

# 2. Publish runs overlap. Commit 1 to 4, and after each of the first three try
# every write-back that main can get then: none (0), or the one of any commit so
# far. The number of a commit must not depend on them.
SUBJECTS=("fix: one" "feat: two" "fix: three" "chore: four")
NUMBERS=(0.1.1 0.2.0 0.2.1 0.2.2)
CHOICES=({0,1}{0,1,2}{0,1,2,3})
want="" got=""
for choice in "${CHOICES[@]}"; do
	new_repo "overlap$choice" 0.1.0
	sources=()
	for index in 0 1 2 3; do
		commit "$REPO" person "${SUBJECTS[index]}"
		sources+=("$(head_of)")
		want+=" ${NUMBERS[index]}"
		got+=" $(number)"
		late="${choice:index:1}"
		if [[ "${late:-0}" -gt 0 ]]; then
			write_back "${sources[late - 1]}" "${NUMBERS[late - 1]}"
		fi
	done
done
expect "the number does not depend on the write-backs (${#CHOICES[@]} histories)" "$want" "$got"

# 3. What published_version reads from main.
new_repo published 0.1.0
first=$(head_of)
expect "a handwritten version has no digest" "0.1.0 $first -" "$(published HEAD)"
commit "$REPO" person "fix(demo): one"
source_commit=$(head_of)
commit "$REPO" person "docs: landed during the publish"
write_back "$source_commit" 0.1.1 sha256:one
expect "a receipt names the source and the digest" "0.1.1 $source_commit sha256:one" "$(published HEAD)"
expect "another ref has its own answer" "0.1.0 $first -" "$(published HEAD~1)"
later=$(head_of)
write_back "$later" 0.1.1 sha256:two
expect "a receipt that changes no version is not the release" "0.1.1 $source_commit sha256:one" "$(published HEAD)"
echo "description: a demo" >>"$REPO/projects/demo/chart/Chart.yaml"
commit "$REPO" person "docs(demo): describe the chart"
expect "another line of Chart.yaml is not a version" "0.1.1 $source_commit sha256:one" "$(published HEAD)"
expect "a chart that is not at the ref" "- - -" "$(published HEAD projects/missing/chart)"
expect "an unknown ref fails" "exit 1" "$(published origin/main)"
expect "a chart that is not there has no number" "exit 1" "$(number projects/missing/chart)"
sed -i 's/^version:.*/version: "0.4.0" # by hand/' "$REPO/projects/demo/chart/Chart.yaml"
commit "$REPO" person "fix(demo): jump to 0.4.0"
expect "a quoted version" "0.4.0 $(head_of) -" "$(published HEAD)"
sed -i 's/^version:.*/version: 0.4.0-rc1/' "$REPO/projects/demo/chart/Chart.yaml"
commit "$REPO" person "fix(demo): a version that is no release"
expect "a version that is no release fails" "exit 1" "$(published HEAD)"

# Older receipts have no digest.
new_repo no-content 0.1.0
commit "$REPO" person "fix(demo): one"
source_commit=$(head_of)
write_back "$source_commit" 0.1.1
git -C "$REPO" -c user.name=chart-version-bot -c user.email=test@example.invalid commit --quiet --amend \
	-m "$(git -C "$REPO" log -1 --format=%B | sed '/^Chart-Content:/d')"
expect "a receipt without a digest" "0.1.1 $source_commit -" "$(published HEAD)"

# 4. The history of a moved chart continues. A search that stops at the move
# starts from the move, and gives the next commit a number that is in use.
new_repo moved 0.1.0
commit "$REPO" person "fix(demo): one"
source_commit=$(head_of)
commit "$REPO" person "fix(demo): two"
write_back "$source_commit" 0.1.1
mkdir -p "$REPO/projects/new"
git -C "$REPO" mv projects/demo/chart projects/new/chart
commit "$REPO" person "refactor(demo): move the chart"
expect "a moved chart keeps its source" "0.1.1 $source_commit -" "$(published HEAD projects/new/chart)"
expect "a moved chart keeps its count" 0.1.3 "$(number projects/new/chart)"

# 5. In a shallow clone the search ends at the oldest commit of the clone. On
# 2026-08-10 that gave the current version, and main deployed nothing. A clone
# from a plain path ignores --depth, so use file://.
new_repo deep 0.1.0
commit "$REPO" person "fix(demo): one"
git clone --quiet --depth=1 "file://$REPO" "$TMP/shallow"
expect "the full clone has a number" 0.1.1 "$(number)"
REPO="$TMP/shallow"
expect "a shallow clone has no number" "exit 1" "$(number)"
expect "the error names the cause" 1 "$(grep -c "shallow repository" "$TMP/log")"

if [[ "$FAILURES" -gt 0 ]]; then
	echo "${FAILURES} test(s) failed"
	exit 1
fi
echo "All chart-version tests passed"
