#!/usr/bin/env bash
# Tests for a chart release on main: push.sh.tpl and then write-back-versions.sh.
#
# They run the real scripts against a real git remote. Only two parts are
# stand-ins: Helm keeps its registry in a directory, and `publish` below makes
# the package that Bazel makes. The template substitutions are plain strings, so
# the code under test is what `bazel run` executes.
set -o errexit -o nounset -o pipefail

HERE=""
for candidate in "${RUNFILES_DIR:-}/_main/bazel/helm" "${TEST_SRCDIR:-}/_main/bazel/helm" "${BASH_SOURCE[0]%/*}"; do
	if [[ -f "$candidate/push.sh.tpl" ]]; then
		HERE="$(cd "$candidate" && pwd)"
		break
	fi
done
if [[ -z "$HERE" ]]; then
	echo "ERROR: cannot locate push.sh.tpl in runfiles" >&2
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
		sed 's/^/    /' "$TMP/log" >&2
		FAILURES=$((FAILURES + 1))
	fi
}

STUBS="$TMP/stubs"
mkdir -p "$STUBS/bazel_tools/tools/bash/runfiles"
# The substitutions below are absolute paths, so every location is its own.
cat >"$STUBS/bazel_tools/tools/bash/runfiles/runfiles.bash" <<'RUNFILES'
rlocation() { echo "$1"; }
RUNFILES
cat >"$STUBS/helm" <<'HELM'
#!/usr/bin/env bash
set -euo pipefail
echo "$*" >>"$REGISTRY/calls"
case "$1" in
show)
	[[ "$2" == chart && "$4" == --version ]]
	if [[ -f "$REGISTRY/error" ]]; then
		cat "$REGISTRY/error" >&2
		[[ ! -f "$REGISTRY/once" ]] || rm "$REGISTRY/error"
		exit 1
	fi
	if [[ ! -f "$REGISTRY/${3##*/}-$5.tgz" ]]; then
		echo "Error: ${3#oci://}:$5: not found" >&2
		exit 1
	fi
	;;
pull)
	[[ "$3" == --version && "$5" == --destination ]]
	cp "$REGISTRY/${2##*/}-$4.tgz" "$6/"
	;;
package)
	[[ "$3" == --destination ]]
	version=$(awk '/^version:/ { print $2 }' "$2/Chart.yaml")
	tar -czf "$4/${2##*/}-$version.tgz" -C "${2%/*}" "${2##*/}"
	;;
push)
	if [[ -e "$REGISTRY/${2##*/}" ]]; then
		echo "${2##*/} changed in place" >"$REGISTRY/reused"
		exit 97
	fi
	cp "$2" "$REGISTRY/"
	;;
*) exit 98 ;;
esac
HELM
# Registry errors are tried again after a wait. The test does not wait.
echo '#!/bin/sh' >"$STUBS/sleep"

# What push-changed.sh does for the chart. It runs in the checkout of the run.
cat >"$STUBS/publish" <<'PUBLISH'
#!/usr/bin/env bash
set -euo pipefail
rm -rf .chart-version-records "$PWD.work"
git fetch --quiet origin main

# Two builds of one image have the same digest and different timestamp tags.
echo build >>"$STUBS/builds"
seconds=$((1798000000 + $(wc -l <"$STUBS/builds")))
mkdir "$PWD.work"
cp -R projects/demo/chart "$PWD.work/demo"
cat >>"$PWD.work/demo/values.yaml" <<YAML
image:
  repository: ghcr.io/example/demo
  tag: $(TZ=UTC0 printf '%(%Y.%m.%d.%H.%M.%S)T' "$seconds")-$(git rev-parse --short=9 HEAD)
  digest: "sha256:$(sha256sum <projects/demo/image.txt | cut -c1-64)"
YAML
case "${PACKAGE:-}" in
missing) ;;
broken) echo "no archive" >"$PWD.tgz" ;;
*) tar -czf "$PWD.tgz" -C "$PWD.work" demo ;;
esac

sed \
	-e "s|{{HELM}}|$STUBS/helm|" \
	-e "s|{{CHART_TGZ}}|$PWD.tgz|" \
	-e "s|{{REPOSITORY}}|oci://example.invalid/charts|" \
	-e "s|{{CHART_VERSION_SH}}|$HERE/chart-version.sh|" \
	-e "s|{{PUBLISHED_VERSION_SH}}|$HERE/published-version.sh|" \
	-e "s|{{RELEASE_DIGEST}}|$HERE/release-digest.py|" \
	-e "s|{{CHART_DIR}}|projects/demo/chart|" \
	"$HERE/push.sh.tpl" >"$PWD.push.sh"
RUNFILES_DIR="$STUBS" BUILD_WORKSPACE_DIRECTORY="$PWD" bash "$PWD.push.sh"
PUBLISH
chmod +x "$STUBS/helm" "$STUBS/sleep" "$STUBS/publish"
export HERE STUBS PATH="$STUBS:$PATH"
# The write-back can publish its checkout again.
export WRITE_BACK_PUBLISH="$STUBS/publish"

# The commit of a person. The write-back sets its own name in the checkout.
person_commits() {
	git -C "$1" add -A
	git -C "$1" -c user.name=person -c user.email=person@example.invalid commit --quiet --allow-empty -m "$2"
}

# One chart at 0.1.0 with content A, and an empty registry.
mkdir -p "$TMP/seed-registry" "$TMP/seed.git/projects/demo/chart/templates" "$TMP/seed.git/projects/demo/deploy"
(
	cd "$TMP/seed.git"
	git init --quiet --initial-branch=main
	cd projects/demo
	cat >chart/Chart.yaml <<-'YAML'
		apiVersion: v2
		name: demo
		version: 0.1.0
		annotations:
		  example.org/existing: keep
		  homelab.jomcgi.dev/source-commit: stale
	YAML
	echo 'replicas: 2' >chart/values.yaml
	echo 'A' >chart/templates/app.yaml
	echo 'first build' >image.txt
	echo 'size: 1' >deploy/values.yaml
	cat >deploy/application.yaml <<-'YAML'
		spec:
		  sources:
		    - chart: demo
		      targetRevision: 0.1.0
		    - targetRevision: HEAD
		      ref: values
	YAML
)
person_commits "$TMP/seed.git" "feat(demo): add the chart"

# new_main <name> [<other name>]: a remote and a registry like the other ones.
new_main() {
	CASE="$1" ORIGIN="$TMP/$1.git" AUTHOR="$TMP/$1-author"
	export REGISTRY="$TMP/$1-registry"
	cp -R "$TMP/${2:-seed}-registry" "$REGISTRY"
	git clone --quiet --bare "$TMP/${2:-seed}.git" "$ORIGIN"
	git clone --quiet "$ORIGIN" "$AUTHOR"
	: >"$TMP/log"
}

# land <file> <text> [subject]: merge one commit that writes projects/demo/<file>.
land() {
	git -C "$AUTHOR" pull --quiet
	echo "$2" >"$AUTHOR/projects/demo/$1"
	person_commits "$AUTHOR" "${3:-fix(demo): change $1}"
	git -C "$AUTHOR" push --quiet
}

# start <run>: the checkout of a publish run for the newest commit of main.
start() {
	git clone --quiet "$ORIGIN" "$TMP/$CASE-$1"
}

# publish <run> and write_back <run>: the two steps of a run. Each one prints its
# exit status.
step() {
	local checkout="$TMP/$CASE-$1" rc=0
	shift
	(cd "$checkout" && "$@") >"$TMP/log" 2>&1 || rc=$?
	echo "$rc"
}
publish() { step "$1" "$STUBS/publish"; }
write_back() { step "$1" bash "$HERE/write-back-versions.sh" .chart-version-records --record-publication; }
release() {
	start "$1"
	expect "$CASE: run $1 publishes" 0 "$(publish "$1")"
	expect "$CASE: run $1 writes back" 0 "$(write_back "$1")"
}

# The version that main names, for the chart and for its Application.
on_main() {
	git -C "$ORIGIN" show main:projects/demo/chart/Chart.yaml | awk '/^version:/ { print $2 }'
	git -C "$ORIGIN" show main:projects/demo/deploy/application.yaml | awk '/targetRevision: [0-9]/ { print $2 }'
}
versions() { on_main | paste -sd ' '; }
# A file of the package that main names.
deployed() { tar -xzOf "$REGISTRY/demo-$(on_main | head -1).tgz" "demo/${1:-templates/app.yaml}"; }
uploads() { find "$REGISTRY" -name '*.tgz' | wc -l; }
recorded() { awk '{ print $2 }' "$TMP/$CASE-$1/.chart-version-records/demo" 2>/dev/null || echo none; }
# The newest commit whose run is complete.
completed() { git -C "$ORIGIN" rev-parse refs/published/charts; }
# Whether each write-back has a version that main did not have before it, and the
# digest of the package that it names.
true_receipts() (
	cd "$AUTHOR"
	git pull --quiet
	for sha in $(git log --author=chart-version-bot --format=%H); do
		if git diff --quiet "$sha~1" "$sha" -- projects/demo/chart/Chart.yaml; then echo empty; fi
	done
	git log --grep='^Chart-Published:' --format='%(trailers:key=Chart-Published,valueonly,separator=) %(trailers:key=Chart-Content,valueonly,separator=)' |
		while read -r chart version _ digest; do
			[[ "$digest" == "$(python3 "$HERE/release-digest.py" "$REGISTRY/demo-$version.tgz" "$chart")" ]] && echo yes || echo no
		done | sort -u
)
said() { grep -Fq "$1" "$TMP/log" && echo yes || echo no; }

# 1. The first release keeps the version that its author wrote. The next merges
# show what is a release and what is not.
new_main content
release first
expect "the first release has the first version" "0.1.0 0.1.0" "$(versions)"
expect "the package names its version and the commit it was built from" "\
apiVersion: v2
name: demo
version: 0.1.0
annotations:
  homelab.jomcgi.dev/source-commit: \"$(completed)\"
  example.org/existing: keep" "$(deployed Chart.yaml)"

land chart/templates/app.yaml B
release template
expect "a changed template is a release" "0.1.1 0.1.1" "$(versions)"
expect "main deploys the new template" B "$(deployed)"
start bot
expect "a run for the write-back passes" 0 "$(publish bot)"
expect "a run for the write-back releases nothing" none "$(recorded bot)"

land notes.md "The chart does not use this file."
: >"$REGISTRY/calls"
release notes
expect "an unchanged chart keeps its version" "0.1.1 0.1.1" "$(versions)"
expect "an unchanged chart asks the registry nothing" "" "$(cat "$REGISTRY/calls")"
expect "an unchanged chart is complete without a write-back" "$(git -C "$ORIGIN" rev-parse main)" "$(completed)"

land image.txt "second build"
release image
expect "a changed image is a release" "0.1.3 0.1.3" "$(versions)"
expect "main deploys the new image" "$(echo "second build" | sha256sum | cut -c1-64)" \
	"$(deployed values.yaml | sed -n 's/^  digest: "sha256:\(.*\)"$/\1/p')"
land deploy/values.yaml "size: 2"
release values
expect "a changed deploy value is a release" "0.1.4 0.1.4" "$(versions)"
land deploy/BUILD "# A target of this package"
release build
expect "a changed BUILD file is no release" "0.1.4 0.1.4" "$(versions)"

# 2. A person lowers the pin of the Application to go back to an older release.
# That is no new content, so main keeps the lower pin until the next release.
git -C "$AUTHOR" pull --quiet
sed -i 's/targetRevision: 0.1.4/targetRevision: 0.1.1/' "$AUTHOR/projects/demo/deploy/application.yaml"
land notes.md "Version 0.1.4 is bad." "revert(demo): go back to 0.1.1"
release lowered
expect "a lowered pin stays" "0.1.4 0.1.1" "$(versions)"
land chart/templates/app.yaml C "feat(demo): fix it"
release forward
expect "the next release moves the pin again" "0.2.0 0.2.0" "$(versions)"
land chart/Chart.yaml $'apiVersion: v2\nname: demo\nversion: 0.2.0'
release bare
expect "a chart without annotations gets the one of the commit" "\
apiVersion: v2
name: demo
version: 0.2.1
annotations:
  homelab.jomcgi.dev/source-commit: \"$(completed)\"" "$(deployed Chart.yaml)"

# 3. Two publish runs overlap, in every order (p: publish, w: write back). Main
# names 0.1.1 with content A. Commit 1 changes the content to B and has the
# number 0.1.2. Commit 2 has the number 0.1.3. It changes something else, or it
# reverts commit 1. Each line below has the version that main must name when both
# runs are done, and the number of packages in the registry then. The version
# always has the content of commit 2.
new_main base
release first
land notes.md "A person wrote version 0.1.0, so no receipt has its digest."
release second
expect "the second merge gives the content a digest" "0.1.1 0.1.1" "$(versions)"
number=0
while read -r second version packages order; do
	number=$((number + 1))
	new_main "order$number" base
	land chart/templates/app.yaml B
	start 1
	if [[ "$second" == other ]]; then
		content=B
		land notes.md "Commit 2 changes this file."
	else
		content=A
		land chart/templates/app.yaml A "revert(demo): change the template"
	fi
	start 2
	newest=$(git -C "$ORIGIN" rev-parse main)
	status=""
	for step in $order; do
		case "$step" in
		p*) status+=$(publish "${step#p}") ;;
		w*) status+=$(write_back "${step#w}") ;;
		esac
	done
	expect "$second, $order: both runs pass" 0000 "$status"
	expect "$second, $order: main names the right version" "$version $version" "$(versions)"
	expect "$second, $order: main deploys the content of commit 2" "$content" "$(deployed)"
	expect "$second, $order: packages" "$packages" "$(uploads)"
	expect "$second, $order: the receipts name packages with their content" yes "$(true_receipts)"
	expect "$second, $order: the newer run is complete" "$newest" "$(completed)"
	expect "$second, $order: no version changed in place" no "$([[ -e "$REGISTRY/reused" ]] && echo yes || echo no)"
done <<'ORDERS'
other 0.1.2 3 p1 w1 p2 w2
other 0.1.2 4 p1 p2 w1 w2
other 0.1.3 4 p1 p2 w2 w1
other 0.1.2 4 p2 p1 w1 w2
other 0.1.3 4 p2 p1 w2 w1
other 0.1.3 3 p2 w2 p1 w1
revert 0.1.3 4 p1 w1 p2 w2
revert 0.1.3 4 p1 p2 w1 w2
revert 0.1.1 3 p1 p2 w2 w1
revert 0.1.3 4 p2 p1 w1 w2
revert 0.1.1 3 p2 p1 w2 w1
revert 0.1.1 3 p2 w2 p1 w1
ORDERS

# 4. A refused write-back leaves a published version that main does not name.
# The run can start again: it finds its own release and does not push it twice.
new_main again
release zero
land chart/templates/app.yaml B
start one
expect "the release is published" 0 "$(publish one)"
expect "main does not name it yet" "0.1.0 0.1.0" "$(versions)"
expect "the second run passes" 0 "$(publish one)"
expect "the second run finds the release" yes "$(said "0.1.1 is already published with this content")"
expect "nothing is pushed twice" 2 "$(uploads)"
expect "the write-back names it" 0 "$(write_back one)"
expect "main is aligned" "0.1.1 0.1.1" "$(versions)"

# 5. A version with other content never changes in place.
new_main taken
release zero
land chart/templates/app.yaml B
start one
cp "$REGISTRY/demo-0.1.0.tgz" "$REGISTRY/demo-0.1.1.tgz"
expect "a taken number stops the run" 1 "$(publish one)"
expect "it names the cause" yes "$(said "demo 0.1.1 is published with other content")"
expect "it records nothing" none "$(recorded one)"
land notes.md "The next merge heals it."
release two
expect "the next merge publishes the content" "0.1.2 0.1.2 B" "$(versions) $(deployed)"

# 6. Failures before the registry. Under --remote_download_minimal a package can
# be missing on disk, and a shallow clone has no history to count.
new_main broken
start one
expect "a missing package stops the run" 1 "$(PACKAGE=missing publish one)"
expect "a missing package is named" yes "$(said "is not in the runfiles on disk")"
expect "a broken package stops the run" 1 "$(PACKAGE=broken publish one)"
expect "a broken package is named" yes "$(said "could not read the content of demo")"
land chart/templates/app.yaml B
git clone --quiet --depth=1 "file://$ORIGIN" "$TMP/broken-shallow"
expect "a shallow clone stops the run" 1 "$(publish shallow)"
expect "a shallow clone is named" yes "$(said "shallow repository")"
land chart/Chart.yaml $'name: demo\nversion: 0.2.0-rc1'
expect "a version on main that is no number stops the run" 1 "$(publish one)"
expect "a version on main that is no number is named" yes "$(said "could not read the version of demo on main")"
start prerelease
land chart/Chart.yaml $'name: demo\nversion: 0.2.0'
expect "a commit without a number stops the run" 1 "$(publish prerelease)"
expect "a commit without a number is named" yes "$(said "could not compute a version for demo")"
expect "they ask the registry nothing" no "$([[ -e "$REGISTRY/calls" ]] && echo yes || echo no)"
expect "they record nothing" "none none none" "$(recorded one) $(recorded shallow) $(recorded prerelease)"

# 7. Registry errors. Only a clear "not found" allows a push.
for name in transient persistent forbidden; do
	new_main "$name"
	start one
	error='503 Service Unavailable' attempts=4 want=1
	case "$name" in
	transient)
		touch "$REGISTRY/once"
		attempts=2 want=0
		;;
	forbidden) error='403 Forbidden' attempts=1 ;;
	esac
	echo "$error" >"$REGISTRY/error"
	expect "$name error: exit status" "$want" "$(publish one)"
	expect "$name error: lookups" "$attempts" "$(grep -c '^show' "$REGISTRY/calls")"
	expect "$name error: uploads" "$((1 - want))" "$(uploads || true)"
	if ((want)); then
		expect "$name error: is named" yes "$(said "ERROR: helm show failed: $error")"
	fi
done

if [[ "$FAILURES" -gt 0 ]]; then
	echo "${FAILURES} test(s) failed"
	exit 1
fi
echo "All push tests passed"
