#!/usr/bin/env bash
# write-back-versions.sh: commit the versions main just published back to main.
#
# ADR platform/009 decision 1 makes the chart version an output of merging. The
# publish step (bazel/helm/push.sh.tpl) publishes each chart whose content
# changed, and records "<chart_dir> <version> <content digest>" to one file per
# chart in CHART_VERSION_RECORD_DIR. This reads those records and writes
# Chart.yaml `version:` and deploy/application.yaml `targetRevision:` back to
# main in ONE commit.
#
# Why this is a separate step and not part of the publish: push_all is a
# multirun with `jobs = 0`, so ~24 chart pushes run concurrently in a single
# workspace. Committing from inside one would race the others on the git index,
# and 24 concurrent pushes would race main's ref and mostly lose. Recording to
# per-chart files has no shared state at all, and the serial resource (main's
# ref) is then touched exactly once.
#
# MAIN MUST NAME THE CONTENT OF THE NEWEST PUBLISHED COMMIT, in whatever order
# the runs finish. BuildBuddy exempts the default branch from superseded-run
# cancellation, so two merges in quick succession run two of these. Each
# attempt starts from the newest main and follows these rules for a chart:
#
#   1. Main has the receipt of a newer commit: leave the version. That run
#      compared its content with main, so older content must not replace the
#      result.
#   2. Main names a version with the same content: leave it. A second version
#      restarts workloads for no change.
#   3. The recorded version is higher: write it. The number of a commit is
#      higher than the number of each earlier commit (chart-version.sh).
#   4. The recorded version is lower: publish again. This run kept a version,
#      because its content was the same. After that, a slower run for an older
#      commit released other content, which this commit reverts.
#
# Usage: write-back-versions.sh <record_dir> [--record-publication]
# With --record-publication, the caller asserts that all chart pushes succeeded.
# Record that completion even when no version file changes. Generated commits
# keep the existing subject prefix so CI does not recursively publish receipts.
# Env:
#   WRITE_BACK_TRIES  push attempts before giving up (default 5)
#   WRITE_BACK_DRY_RUN  if non-empty, print what would change and do not push
#   WRITE_BACK_PUBLISH  publishes the checkout again (default push-changed.sh)
set -o errexit -o nounset -o pipefail

RECORD_DIR="${1:?Usage: write-back-versions.sh <record_dir>}"
TRIES="${WRITE_BACK_TRIES:-5}"
DRY_RUN="${WRITE_BACK_DRY_RUN:-}"
PUBLISH="${WRITE_BACK_PUBLISH:-./bazel/images/push/push-changed.sh}"
RECORD_PUBLICATION=false
case "${2:-}" in
"") ;;
--record-publication) RECORD_PUBLICATION=true ;;
*)
	echo "Unknown publication option: ${2}" >&2
	exit 2
	;;
esac

if [[ ! -d "$RECORD_DIR" && "$RECORD_PUBLICATION" == false ]]; then
	echo "No record directory at ${RECORD_DIR}; nothing was published, nothing to write back."
	exit 0
fi

# Capture the publishing checkout before the retry loop moves it to newer main.
# The write-back parent can contain unrelated merges and is not build provenance.
# Rollout verification must pair this source commit with the chart versions in
# the commit body, then independently check publication and live deployment.
PUBLISHED_SOURCE_COMMIT=$(git rev-parse --verify 'HEAD^{commit}')

# Read what the publish step recorded. Run this in the publishing checkout.
read_records() {
	shopt -s nullglob
	RECORDS=("$RECORD_DIR"/*)
	shopt -u nullglob
	PUBLICATION_TRAILERS="Chart-Source-Commit: ${PUBLISHED_SOURCE_COMMIT}"
	if [[ "$RECORD_PUBLICATION" == true ]]; then
		PUBLICATION_TRAILERS=$(bash "${BASH_SOURCE[0]%/*}/publication-receipt.sh" "$RECORD_DIR" "$PUBLISHED_SOURCE_COMMIT")
	fi
}
read_records
if [[ "${#RECORDS[@]}" -eq 0 && "$RECORD_PUBLICATION" == false ]]; then
	echo "No published charts recorded; nothing to write back."
	exit 0
fi

# A targetRevision line pinning an OCI chart version, as opposed to a git ref.
# Anchored end to end so `targetRevision: HEAD` and `targetRevision: main` can
# never match.
SEMVER_TR_RE='^[[:space:]]*targetRevision:[[:space:]]*"?[0-9]+\.[0-9]+\.[0-9]+"?[[:space:]]*$'

# published_version, loaded now because the loop below replaces the checkout.
# shellcheck source=bazel/helm/published-version.sh
source "${BASH_SOURCE[0]%/*}/published-version.sh"

# True if main has the receipt of a commit that is newer than this source.
newer_commit_published() {
	local sources source
	sources=$(git log --format='%(trailers:key=Chart-Source-Commit,valueonly,separator=)' \
		"${PUBLISHED_SOURCE_COMMIT}..origin/main") || exit 1
	for source in $sources; do
		if git merge-base --is-ancestor "$PUBLISHED_SOURCE_COMMIT" "$source"; then
			return 0
		fi
	done
	return 1
}

# Numeric semver comparison. `sort -V` is not enough on its own: it happily
# reports equality-ish orderings for strings that are not versions at all, so
# the caller checks the parsed form first.
_is_semver() {
	[[ "$1" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]
}

# Print the greater of two semvers.
_max_version() {
	printf '%s\n%s\n' "$1" "$2" | sort -V | tail -1
}

# Locate the ArgoCD Application for a chart dir, using the two layout
# conventions in this repo: projects/<svc>/chart with a sibling deploy/, or a
# chart directory with application.yaml colocated.
_app_yaml_for() {
	local chart_dir="$1" candidate
	candidate="$(dirname "$chart_dir")/deploy/application.yaml"
	if [[ -f "$candidate" ]]; then
		echo "$candidate"
		return 0
	fi
	if [[ -f "${chart_dir}/application.yaml" ]]; then
		echo "${chart_dir}/application.yaml"
		return 0
	fi
	echo ""
}

git config user.name "chart-version-bot"
git config user.email "chart-version-bot@users.noreply.github.com"

attempt=1
while [[ "$attempt" -le "$TRIES" ]]; do
	# Re-read main every attempt. On a retry another run's write-back has landed,
	# and the monotonic check below has to see ITS versions, not the ones this
	# process read before losing the race.
	git fetch --quiet origin main
	git checkout --quiet -B write-back-main origin/main
	if [[ "$RECORD_PUBLICATION" == true ]] &&
		[[ -n "$(git log -1 --format=%H --all-match --fixed-strings \
			--grep="Chart-Source-Commit: ${PUBLISHED_SOURCE_COMMIT}" \
			--grep="Chart-Publication-Complete: true" origin/main)" ]]; then
		echo "Publication already recorded for ${PUBLISHED_SOURCE_COMMIT}."
		rm -rf "$RECORD_DIR"
		exit 0
	fi

	CHANGED=0
	REPLACED=""
	SUMMARY=()
	TO_WRITE=(${RECORDS[@]+"${RECORDS[@]}"})
	if newer_commit_published; then
		echo "Main has the receipt of a newer commit; not changing any version."
		TO_WRITE=()
	fi
	for record in ${TO_WRITE[@]+"${TO_WRITE[@]}"}; do
		read -r CHART_DIR VERSION CONTENT <"$record"
		[[ -z "${CHART_DIR:-}" || -z "${VERSION:-}" ]] && continue

		CHART_YAML="${CHART_DIR}/Chart.yaml"
		[[ -f "$CHART_YAML" ]] || continue

		ON_MAIN=$(grep '^version:' "$CHART_YAML" | head -1 | awk '{print $2}' | tr -d '"')
		if ! _is_semver "$VERSION" || ! _is_semver "$ON_MAIN"; then
			echo "WARNING: skipping ${CHART_DIR}: unparseable version (main '${ON_MAIN}', published '${VERSION}')." >&2
			continue
		fi

		MAIN_RELEASE=$(published_version origin/main "$CHART_DIR")
		MAIN_CONTENT="${MAIN_RELEASE##* }"
		if [[ "$MAIN_CONTENT" == "$CONTENT" ]]; then
			echo "main is at ${ON_MAIN} for ${CHART_DIR}, which has the same content; not writing ${VERSION}."
			continue
		fi

		# Monotonic: never lower a version. A concurrent run that published a
		# HIGHER version has already written it, and overwriting it here would
		# roll the deployed chart backwards. A version with a digest is from an
		# older commit then (rule 4). A person wrote the other versions.
		if [[ "$(_max_version "$ON_MAIN" "$VERSION")" != "$VERSION" ]] || [[ "$ON_MAIN" == "$VERSION" ]]; then
			echo "main is at ${ON_MAIN} for ${CHART_DIR}; not writing ${VERSION}."
			[[ "$MAIN_CONTENT" == - ]] || REPLACED="$CHART_DIR"
			continue
		fi

		sed "s/^version:.*/version: ${VERSION}/" "$CHART_YAML" >"${CHART_YAML}.tmp"
		mv "${CHART_YAML}.tmp" "$CHART_YAML"
		git add "$CHART_YAML"

		APP_YAML="$(_app_yaml_for "$CHART_DIR")"
		if [[ -n "$APP_YAML" ]]; then
			# Match ONLY a semver targetRevision. deploy/application.yaml is a
			# multi-source Application: the chart source is pinned to a version,
			# and the $values source is a GIT REF (`targetRevision: HEAD`).
			# A loose `grep targetRevision: | head -1` would eventually rewrite
			# that git ref into a chart version and break the values source, so
			# the pattern is anchored to a semver and the count is asserted.
			# Keep the earlier guard's precise semver matching here.
			TR_COUNT=$(grep -cE "$SEMVER_TR_RE" "$APP_YAML" || true)
			if [[ "$TR_COUNT" -ne 1 ]]; then
				echo "WARNING: ${APP_YAML} has ${TR_COUNT} semver targetRevision line(s), expected 1; leaving it alone." >&2
			else
				OLD_TR=$(grep -E "$SEMVER_TR_RE" "$APP_YAML" | head -1 | awk '{print $2}' | tr -d '"')
				if [[ "$OLD_TR" != "$VERSION" ]]; then
					sed "s/targetRevision: ${OLD_TR}\$/targetRevision: ${VERSION}/" "$APP_YAML" >"${APP_YAML}.tmp"
					mv "${APP_YAML}.tmp" "$APP_YAML"
					if ! grep -qF "targetRevision: ${VERSION}" "$APP_YAML"; then
						echo "ERROR: failed to rewrite targetRevision in ${APP_YAML} (unusual formatting?)." >&2
						exit 1
					fi
					git add "$APP_YAML"
				fi
			fi
		fi

		SUMMARY+=("${CHART_DIR}: ${ON_MAIN} -> ${VERSION}")
		CHANGED=$((CHANGED + 1))
	done

	if [[ -n "$REPLACED" && -z "$DRY_RUN" ]]; then
		echo "An older commit released other content of ${REPLACED} after this run kept its version. Publishing again (${attempt}/${TRIES})."
		git checkout --quiet --force -B main "$PUBLISHED_SOURCE_COMMIT"
		"$PUBLISH"
		read_records
		attempt=$((attempt + 1))
		continue
	fi

	if [[ "$CHANGED" -eq 0 && "$RECORD_PUBLICATION" == false ]]; then
		echo "Nothing to write back; main already carries every published version."
		rm -rf "$RECORD_DIR"
		exit 0
	fi

	printf 'Writing back %d chart version(s):\n' "$CHANGED"
	printf '  %s\n' ${SUMMARY[@]+"${SUMMARY[@]}"}

	if [[ -n "$DRY_RUN" ]]; then
		echo "WRITE_BACK_DRY_RUN set; not committing or pushing."
		exit 0
	fi

	# The commit touches ONLY Chart.yaml and application.yaml, never templates,
	# so the next publish rebuilds identical image digests and does nothing.
	# That, plus the chart-version-bot author check in push.sh.tpl, is the loop
	# guard.
	git commit --quiet --allow-empty -m "chore(charts): publish ${CHANGED} chart version(s)

$(printf '%s\n' ${SUMMARY[@]+"${SUMMARY[@]}"})

Written back by write-back-versions.sh (ADR platform/009 decision 1).

${PUBLICATION_TRAILERS}"

	# `|| PUSH_RC=$?` keeps errexit from aborting on the very failure this loop
	# exists to handle, and captures the message so the two causes below can be
	# told apart.
	PUSH_RC=0
	PUSH_ERR=$(git push --quiet origin HEAD:main 2>&1) || PUSH_RC=$?
	if [[ "$PUSH_RC" -eq 0 ]]; then
		echo "Write-back pushed on attempt ${attempt}."
		rm -rf "$RECORD_DIR"
		exit 0
	fi
	[[ -n "$PUSH_ERR" ]] && echo "$PUSH_ERR" >&2

	# Distinguish a LOSABLE RACE from a PERMANENT REFUSAL.
	#
	# Retrying is the right answer to the race this loop was written for:
	# another publish landed first, so the rebase at the top of the loop wins
	# the next attempt. A repository rule violation is not that. It is the same
	# answer every time, and calling it "another publish landed first" is how a
	# permission problem spent five attempts wearing a race's clothes on
	# 2026-08-10, burning the retries and reporting the wrong cause.
	if grep -qE 'GH013|Repository rule violations|protected branch|refusing to allow' <<<"$PUSH_ERR"; then
		{
			echo "ERROR: main refused the write-back on a repository rule, which retrying cannot fix."
			echo "The identity pushing this must be able to bypass the ruleset on refs/heads/main."
			echo "The charts ARE published; main's Chart.yaml just does not reference them yet."
		} >&2
		exit 1
	fi

	echo "Push rejected (another publish landed first); retrying (${attempt}/${TRIES})." >&2
	attempt=$((attempt + 1))
done

echo "ERROR: could not write chart versions back to main after ${TRIES} attempts." >&2
echo "The charts ARE published; main's Chart.yaml just does not reference them yet," >&2
echo "so ArgoCD will keep deploying the previous version until this is resolved." >&2
exit 1
