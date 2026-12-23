#!/usr/bin/env bash
# push-changed.sh: publish only the images whose content is not already in the
# registry, then publish the charts. Replaces
# `bazel run //bazel/images:push_all --config=ci --stamp` on main.
#
# WHY. `bazel run` materialises every command's runfiles on the runner BEFORE
# the first command executes, so the push_all multirun drags all ~24 dual-arch
# images out of CAS even when every action is a cache hit. PR #4586 fixed that
# for PR branches by switching them to `bazel build`; main kept `bazel run`
# because main is where images actually publish. Measured on 2026-08-10 the
# `deploy` runner was 488 GB/day of BuildBuddy download, 29.6% of everything
# this repo moves and its single largest source.
#
# HOW. Image digests are content-stable: --stamp feeds oci_push's remote_tags,
# never the image itself, which is the same property release-digest.py relies
# on. So an image whose manifest digest is already in the
# registry has nothing to publish. The only thing a push would add is one more
# build-timestamped tag over identical bytes, and nothing reads those tags:
# every chart here deploys `repository@digest`.
#
# THAT LAST SENTENCE IS A LOAD-BEARING INVARIANT, NOT AN OBSERVATION, and it was
# false for eight months. A chart rendering `repository:tag` pins the very tag
# this script decided not to create, which is an ImagePullBackOff on the next
# content-identical commit. monolith-public deployed that way and wedged for
# ~11h on 2026-08-11 while this script printed "0 image(s) to push" and the
# action stayed green. Fixed in PR #4680 (homelab-library) and #4681
# (oci-model-cache and a dashboard sidecar). Before relying on the skip again,
# check that no chart template renders a bare tag over an image we push:
#
#   grep -rn 'image.repository }}:{{' projects/*/chart/templates projects/*/*/chart/templates
#
# Legitimate hits are upstream images this never pushes. A `repo:tag@digest`
# render is also fine, because the digest still decides.
#
# FAIL CLOSED. An image is pushed whenever we cannot prove it is unnecessary:
# no manifest entry, a blank repository or digest, or any registry lookup that
# does not clearly answer "already present". The failure we are protecting
# against is a skipped push leaving a chart pinned to a digest that does not
# exist, which is an ImagePullBackOff, so the tie always goes to pushing.

set -o errexit -o nounset -o pipefail

WORKSPACE="${BUILD_WORKSPACE_DIRECTORY:-$(git rev-parse --show-toplevel)}"
cd "$WORKSPACE"

BAZEL="${BAZEL:-bazel}"
BAZEL_CONFIG="${BAZEL_CONFIG:-ci}"
BAZEL_ARGS=("--config=${BAZEL_CONFIG}" --stamp)
RUN_ID="${PUBLISH_RUN_ID:-${BUILDBUDDY_INVOCATION_ID:-$(git rev-parse --verify 'HEAD^{commit}')}}"
VERIFY_PUBLISHED_IMAGES="${VERIFY_PUBLISHED_IMAGES:-$WORKSPACE/bazel/helm/verify-published-images.sh}"

# Records are same-run evidence. A runner snapshot can retain them after a
# failed publish, so begin from an empty, exact workspace-local path. Every
# successful new or reused chart recreates its record below.
rm -rf "$WORKSPACE/.chart-version-records"

# Extract the `.push` labels listed in one multirun target of the generated
# bazel/images/BUILD. Used only to cross-check the manifest's coverage, so it
# reads the same file the manifest was generated from.
_multirun_labels() {
	awk -v want="$1" '
		$0 ~ "name = \"" want "\"," { inside = 1; next }
		inside && /^\)/ { inside = 0 }
		inside && match($0, /"\/\/[^"]*"/) {
			label = substr($0, RSTART + 1, RLENGTH - 2)
			if (label ~ /\.push$/) print label
		}
	' bazel/images/BUILD | LC_ALL=C sort -u
}

# Split exactly four tab-separated fields without Bash collapsing adjacent tab
# characters. Tabs are IFS whitespace, so `read -r label repo digest tag` moves
# a tag into `digest` when the digest field is blank, defeating the fail-closed
# path this script promises. The manifest fields cannot themselves contain a
# tab. Results are returned in the named globals used by both loops below.
_parse_image_row() {
	local row="$1" rest
	label="${row%%$'\t'*}"
	rest="${row#*$'\t'}"
	repository="${rest%%$'\t'*}"
	rest="${rest#*$'\t'}"
	digest="${rest%%$'\t'*}"
	if [[ "$rest" == *$'\t'* ]]; then
		tag="${rest#*$'\t'}"
	else
		tag=""
	fi
}

echo "==> Building every image (layers stay in CAS, nothing is staged here)"
"$BAZEL" build //bazel/images:push_all "${BAZEL_ARGS[@]}"

# --remote_download_outputs=toplevel overrides the --remote_download_minimal
# that --config=ci sets, for this one build only. The manifest is four short
# strings per image, so materialising it costs nothing and is the whole point:
# it is the cheap half of the data the expensive runfiles would have carried.
echo "==> Materialising the image digest manifest"
"$BAZEL" build //bazel/images/digests:manifest "${BAZEL_ARGS[@]}" \
	--remote_download_outputs=toplevel

# Read output paths from the bazel-bin convenience symlink, NOT from
# `bazel info bazel-bin --config=ci`, which fails to resolve
# @@buildbuddy_toolchain on the workflow runners. Same trap as
# bazel/helm/ci-diff-manifests.sh.
BAZEL_BIN="$WORKSPACE/bazel-bin"
MANIFEST="$BAZEL_BIN/bazel/images/digests/manifest.txt"

if [ ! -s "$MANIFEST" ]; then
	echo "ERROR: $MANIFEST is missing or empty; refusing to guess what to push." >&2
	exit 1
fi

# "${BAZEL_ARGS[@]}", not a bare --config=ci, even though crane is a prebuilt
# binary that --stamp cannot affect. Bazel discards the whole analysis cache
# whenever --stamp flips, so building this one target unstamped between two
# stamped ones cost TWO re-analyses per deploy: observed 2026-08-11 at 05:26:02
# and again at 05:26:16, the second re-configuring 19,282 targets in 21s. Keep
# every bazel command in this script on the same value.
#
# The chart multirun carries Helm in each target's runfiles, but the final
# artifact assertion executes after that multirun and therefore resolves helm
# and yq explicitly. This also makes missing runtime tooling fail before any
# publication begins.
echo "==> Building crane, helm and yq"
"$BAZEL" build @multitool//tools/crane @multitool//tools/helm @multitool//tools/yq "${BAZEL_ARGS[@]}"
_tool() {
	local path
	# `|| true` because a find that cannot read the tree would otherwise abort
	# with no explanation, instead of the message below.
	path=$(find -L "$BAZEL_BIN/external" -path "*/tools/$1/$1" -type f -perm /111 -print -quit 2>/dev/null || true)
	if [ -z "$path" ]; then
		echo "ERROR: $1 not found under $BAZEL_BIN/external" >&2
		return 1
	fi
	printf '%s\n' "$path"
}
CRANE="${CRANE:-$(_tool crane)}"
HELM="${HELM:-$(_tool helm)}"
YQ="${YQ:-$(_tool yq)}"
if [ ! -f "$VERIFY_PUBLISHED_IMAGES" ]; then
	echo "ERROR: published image verifier not found at $VERIFY_PUBLISHED_IMAGES" >&2
	exit 1
fi

echo ""
echo "==> Deciding which images need a push"

COVERED=$(mktemp)
TO_PUSH=$(mktemp)
IMAGE_RESULTS=$(mktemp)
CHART_TARGETS=$(mktemp)
REGISTRY_DIGESTS=$(mktemp)
trap 'rm -f "$COVERED" "$TO_PUSH" "$IMAGE_RESULTS" "$CHART_TARGETS" "$REGISTRY_DIGESTS"' EXIT

_multirun_labels push_charts >"$CHART_TARGETS"

_verify_published_reviewer() {
	[ "$label" = "//projects/factory/reviewer/harness:image.push" ] || return 0
	if [ "$repository" != "ghcr.io/jomcgi/homelab/projects/factory/reviewer/harness" ] ||
		[ -z "$digest" ] || [ "$observed" != "$digest" ]; then
		echo "ERROR: published reviewer package or digest differs from its build manifest" >&2
		return 1
	fi
	python3 "$WORKSPACE/bazel/images/push/private_harness_package.py" "$repository" "$CRANE" --existing-only
	echo "Verified private reviewer harness $repository@$observed"
}

# Ask the registry about all images first, eight at a time. One lookup takes
# about 0.7 s, so 41 of them in the loop below took 27 s of every publish. A
# lookup without an answer writes no row, and the loop then pushes the image.
awk -F'\t' '$2 != "" && $3 != "" { print $2 "@" $3 }' "$MANIFEST" |
	xargs -r -n 1 -P 8 bash -c '
		if digest=$("$1" digest "$2" 2>/dev/null); then
			printf "%s\t%s\n" "$2" "$digest"
		fi
	' _ "$CRANE" >"$REGISTRY_DIGESTS" || true

SKIPPED=0
# `|| [ -n "$label" ]` so a manifest whose last line has no trailing newline
# still gets its last image compared. Without it `read` returns non-zero at EOF
# and the final image drops out of the comparison silently. The coverage check
# below would still push it, so this was never a correctness hole, but it made
# the last image in the manifest permanently un-skippable.
while IFS= read -r image_row || [ -n "${image_row:-}" ]; do
	_parse_image_row "$image_row"
	[ -n "${label:-}" ] || continue
	echo "$label" >>"$COVERED"

	# `crane digest` returns the registry's top-level manifest identity. For a
	# multi-platform image this is the index digest, matching both OciImageInfo
	# and the chart pin. Keep the observed value as provenance for skipped
	# images instead of copying the desired manifest row into the result.
	observed=""
	if [ -n "${repository:-}" ] && [ -n "${digest:-}" ]; then
		observed=$(awk -F'\t' -v ref="${repository}@${digest}" '$1 == ref { print $2; exit }' "$REGISTRY_DIGESTS")
	fi
	if [ -n "$digest" ] && [ "$observed" = "$digest" ]; then
		_verify_published_reviewer
		echo "  skip  $label  ($digest already published)"
		printf '%s\t%s\t%s\t%s\t%s\n' \
			"$RUN_ID" "skipped" "$label" "$repository" "$observed" >>"$IMAGE_RESULTS"
		SKIPPED=$((SKIPPED + 1))
		continue
	fi

	echo "  push  $label"
	printf '%s\t%s\t%s\t%s\n' "$label" "${repository:-}" "${digest:-}" "${tag:-}" >>"$TO_PUSH"
done <"$MANIFEST"

# Coverage cross-check. The manifest and push_all are generated from the same
# list, so they can only disagree if one was hand-edited or the generator did
# not re-run. main's format stage would catch that, but it runs AFTER this
# script (deliberately: a formatter hiccup must not block a deploy), so an
# uncovered image is pushed here rather than silently never published.
#
# Set subtraction with `grep -Fxv -f`, NOT `comm`. comm requires its inputs
# sorted in comm's OWN collation, and these are sorted LC_ALL=C while the runner
# locale is not: under en_GB.UTF-8 comm silently mis-merged and reported a chart
# target present in BOTH lists as an uncovered image. Fixed-string matching has no
# ordering requirement and no locale sensitivity.
UNCOVERED=$(_multirun_labels push_all |
	grep -Fxv -f <(_multirun_labels push_charts) |
	grep -Fxv -f "$COVERED" || true)
if [ -n "$UNCOVERED" ]; then
	echo "  WARNING: these images are in push_all but not in the digest manifest;" >&2
	echo "           pushing them unconditionally. Run './bazel/images/generate-push-all.sh' to regenerate." >&2
	while IFS= read -r label; do
		[ -n "$label" ] || continue
		echo "  push  $label  (not in manifest)"
		printf '%s\t\t\t\n' "$label" >>"$TO_PUSH"
	done <<<"$UNCOVERED"
fi

PUSH_COUNT=$(grep -c . "$TO_PUSH" || true)
echo ""
echo "==> $PUSH_COUNT image(s) to push, $SKIPPED already published"

# --build_runfile_links, and NOT a download-mode override. preset.bazelrc sets
# `common --nobuild_runfile_links` repo-wide, and its own comment says a binary
# that is going to be EXECUTED has to ask for the tree back. apko_push.sh.tpl
# resolves everything through rlocation, and with no tree rlocation falls back
# to RUNFILES_MANIFEST_FILE, which is where this breaks.
#
# 57c2dd16c reached for --remote_download_outputs=all instead and changed
# nothing: BuildBuddy recorded the flag on the argv and bazel exited SUCCESS
# while the push still died on the same jq line. Building the tree is what
# materialises the layout, because bazel needs real files to symlink; measured
# on a runner, --build_runfile_links ALONE is sufficient and the download
# override is pure BuildBuddy egress for no benefit. Do not add it back.
#
# WHY CHARTS PUBLISHED FINE THROUGHOUT. push.sh.tpl has the identical runfiles
# preamble and the identical rlocation calls, and chart pushes never broke. The
# difference is what each resolves: CHART_TGZ is a regular FILE and IMAGE_DIR is
# a DIRECTORY. A runfiles manifest maps individual files, so a .tgz lookup
# succeeds and a tree artifact, which has no entry of its own, does not. That
# asymmetry is why the failure reads as an image-only problem and why the
# deploy could keep writing chart versions back while publishing no images.
#
# Verified on a real BuildBuddy Linux runner before landing, via
# `bazel run ... --run_under` to list the tree without invoking crane:
#
#   PROBE_LAYOUT_NODL=blobs  index.json  oci-layout
#
# The flag stays on this line rather than in BAZEL_ARGS: this is the only
# command in the deploy that executes a bazel-built binary, and the skip
# decision above bounds it to the images whose content actually changed,
# normally one or two rather than all 24.
#
# The branch had never executed until 2026-08-11 (#4685). Every deploy for weeks
# found all 24 images content-identical and took the skip path, so the first
# commit that really needed a push turned main's deploy red.
# Read every selected push's actual runfiles before any registry write. A
# successful image build can leave an unreadable layer on a restored runner.
# The wrapper inspects the generated script's image path but never executes it.
# Only images already selected for publication are materialised here.
#
# Layered images (oci_push over oci_image tars) are different again. The layout
# tree holds each layer blob as a symlink back to the tar that produced it. The
# push of build //bazel/images:push_all above already evaluated those tar
# actions and left their outputs remote, and with --noexperimental_check_output_files
# (bazel/remote.bazelrc) a later build never re-dirties them, so neither a
# runfile nor a top-level request downloads the file. The symlink dangles and
# crane would fail on it. --experimental_check_output_files is not a
# configuration option, so it keeps the analysis cache while letting bazel see
# the missing files and fetch them. Multi-arch indexes return no runfiles, so
# their tars are built as top-level targets as well. 2026-11-11: main stopped
# publishing for a day on the claude runtime's bazel/tools/image/prettier.tar.
CHECK_OUTPUTS=(--experimental_check_output_files)
_materialise_layers() {
	local base="${1%.push}" layers
	if ! layers=$("$BAZEL" query "labels(tars, deps($base, 3))"); then
		echo "  WARNING: could not list layer tars for $1; the layout check decides" >&2
		return 0
	fi
	[ -n "$layers" ] || return 0
	# shellcheck disable=SC2086 # one label per word
	"$BAZEL" build "${BAZEL_ARGS[@]}" "${CHECK_OUTPUTS[@]}" --remote_download_toplevel $layers
}

while IFS= read -r image_row || [ -n "${image_row:-}" ]; do
	_parse_image_row "$image_row"
	[ -n "$label" ] || continue
	echo "==> Checking push layout $label"
	_materialise_layers "$label"
	"$BAZEL" run "$label" "${BAZEL_ARGS[@]}" "${CHECK_OUTPUTS[@]}" --build_runfile_links \
		--run_under="python3 $WORKSPACE/bazel/tools/ci/oci_push_layout.py --push-script"
done <"$TO_PUSH"

while IFS= read -r image_row || [ -n "${image_row:-}" ]; do
	_parse_image_row "$image_row"
	[ -n "$label" ] || continue
	echo ""
	echo "==> push $label"
	case "$label" in
	//projects/factory/harness/claude:image.push | //projects/factory/harness/codex:image.push | //projects/factory/reviewer/harness:image.push)
		expected="ghcr.io/jomcgi/homelab/${label#//}"
		if [ "$repository" != "${expected%:image.push}" ]; then
			echo "ERROR: $label has no matching harness package in the digest manifest" >&2
			exit 1
		fi
		;;
	esac
	case "$repository" in
	ghcr.io/jomcgi/homelab/projects/factory/harness/claude | ghcr.io/jomcgi/homelab/projects/factory/harness/codex | ghcr.io/jomcgi/homelab/projects/factory/reviewer/harness)
		python3 "$WORKSPACE/bazel/images/push/private_harness_package.py" "$repository" "$CRANE"
		;;
	esac
	"$BAZEL" run "$label" "${BAZEL_ARGS[@]}" "${CHECK_OUTPUTS[@]}" --build_runfile_links

	# Resolve the stamped tag written by this successful push. Unlike the
	# manifest row, this is an independent registry result attributable to this
	# source commit. Missing tag or registry evidence is left absent so the
	# chart-scoped verifier can fail precisely when the image is expected.
	observed=""
	if [ -n "${repository:-}" ] && [ -n "${tag:-}" ]; then
		observed=$("$CRANE" digest "${repository}:${tag}" 2>/dev/null || true)
		if [ -n "$observed" ]; then
			printf '%s\t%s\t%s\t%s\t%s\n' \
				"$RUN_ID" "pushed" "$label" "$repository" "$observed" >>"$IMAGE_RESULTS"
		fi
	fi
	_verify_published_reviewer
done <"$TO_PUSH"

# Charts LAST, and in their own multirun. Ordering is load-bearing now in a way
# it could not be before: push_all ran everything concurrently (jobs = 0), so a
# chart could publish while the images whose digests it pins were still
# uploading. That race is what 819a36cc2 had to design around. Running the
# images to completion first makes the pinned digest present by construction.
echo ""
echo "==> Publishing charts"

# push.sh.tpl compares each chart with the version that main names. Another run
# can write a version while this one pushes images, so read main again.
# write-back-versions.sh compares once more, so an old view is no danger.
git fetch --quiet origin main || echo "WARNING: could not fetch main; comparing with the main of this checkout" >&2

# "${CHECK_OUTPUTS[@]}" for the same reason as the image pushes above. A chart
# with no images (factory) has no stamp-dependent input, so its .package action
# is a LOCAL action cache hit carried over from the unstamped test invocation,
# whose output was left remote. Without the output check Bazel never notices
# the runfile is missing, rlocation returns "" and push.sh.tpl dies in tar
# (main deploy, 2026-11-14). Charts with images re-run their package action on
# every stamped invocation, which is why only factory broke.
"$BAZEL" run //bazel/images:push_charts "${BAZEL_ARGS[@]}" "${CHECK_OUTPUTS[@]}"

# Pull every final chart artifact named by this run, including an
# already-published version reused by push.sh.tpl, and join its pins to the
# independent image results above. This is artifact consistency only; rollout
# and live cluster state remain outside this workflow.
echo ""
echo "==> Verifying published chart image manifests"
HELM="$HELM" YQ="$YQ" bash "$VERIFY_PUBLISHED_IMAGES" \
	"$RUN_ID" "$IMAGE_RESULTS" "$WORKSPACE/.chart-version-records" \
	"$CHART_TARGETS" "$BAZEL_BIN"

# The developer tools image is the one image a human pulls by TAG, not by
# digest: bootstrap.sh reads `repo:tag` from .tools-version and `crane export`s
# it. Every push carries only the stamped build tag, so that floating tag
# never moved once the branch-name tag was dropped from remote_tags, and a fresh
# checkout bootstrapped a fossil missing bb, buildifier, shellcheck and eslint.
# Point the tag at whatever this run found published, whether it pushed the
# image or skipped it as already present, so a retag also repairs a tag that is
# stale today. No chart deploys off this tag, so moving it cannot change what
# runs in the cluster, and for the same reason it must not be able to stop a
# deploy: this runs after the charts and their verifier, and a registry error
# here is a loud WARNING rather than a failed publish.
#
# Last main run wins, not newest commit: a re-run of an older deploy moves the
# tag back to that commit's image until the next main publish moves it on.
TOOLS_VERSION_FILE="${TOOLS_VERSION_FILE:-$WORKSPACE/.tools-version}"
if [ -f "$TOOLS_VERSION_FILE" ]; then
	tools_ref=$(head -1 "$TOOLS_VERSION_FILE" | tr -d '[:space:]')
	tools_repo="${tools_ref%:*}"
	tools_tag="${tools_ref##*:}"
	echo ""
	echo "==> Floating tools image tag $tools_ref"
	tools_digest=$(awk -F'\t' -v repo="$tools_repo" '$4 == repo { print $5 }' "$IMAGE_RESULTS" | head -1)
	if [ "$tools_repo" = "$tools_ref" ]; then
		echo "  WARNING: $TOOLS_VERSION_FILE names no tag; nothing to move" >&2
	elif [ -z "$tools_digest" ]; then
		echo "  WARNING: no published digest recorded for $tools_repo this run; $tools_ref not moved" >&2
	else
		current=$("$CRANE" digest "$tools_ref" 2>/dev/null || true)
		if [ "$current" = "$tools_digest" ]; then
			echo "  skip  already at $tools_digest"
		elif "$CRANE" tag "${tools_repo}@${tools_digest}" "$tools_tag"; then
			echo "  moved ${current:-<unset>} -> $tools_digest"
		else
			echo "  WARNING: could not point $tools_ref at $tools_digest; fresh bootstraps stay on ${current:-<unset>} until the next main publish" >&2
		fi
	fi
fi
