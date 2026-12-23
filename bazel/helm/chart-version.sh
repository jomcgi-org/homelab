#!/usr/bin/env bash
# chart-version.sh: compute the version number of a chart release from HEAD.
#
# Usage: chart-version.sh <chart dir>
#
# The number starts from the version that Chart.yaml names. Each later commit
# takes one step:
#
#   breaking change (`type!:`), from 1.0   next major
#   breaking change before 1.0, or `feat`  next minor
#   any other subject                      next patch
#
# So the number depends on the commit alone, and a later commit always has a
# higher number. Main needs both, because the publish runs of two merges
# overlap: two releases must never share a number, and the write-back keeps the
# highest number, which must belong to the newest commit.
#
# "Later" means after the commit that the current version was built from. Other
# commits can land while that publish runs. They come before the write-back and
# are not in the release, so they still count.
#
# This script does not decide whether a chart needs a release. push.sh.tpl
# compares the content for that.
#
# The write-back commits do not count, because no run publishes from them.
set -o errexit -o nounset -o pipefail

CHART_DIR="${1:?Usage: chart-version.sh <chart dir>}"
# shellcheck source=bazel/helm/published-version.sh
source "${BASH_SOURCE[0]%/*}/published-version.sh"

PUBLISHED=$(published_version HEAD "$CHART_DIR")
read -r VERSION SOURCE_COMMIT _ <<<"$PUBLISHED"
if [[ "$VERSION" == - ]]; then
	echo "ERROR: Chart.yaml not found at ${CHART_DIR}/Chart.yaml" >&2
	exit 1
fi

COMMITS=$(git log --reverse --format='%an%x09%s' "${SOURCE_COMMIT}..HEAD")
IFS=. read -r MAJOR MINOR PATCH <<<"$VERSION"
BREAKING='^[a-z]+(\([^)]*\))?!:'
FEATURE='^feat(\([^)]*\))?:'
while IFS=$'\t' read -r author subject; do
	if [[ -z "$author" || "$author" == chart-version-bot ]]; then
		continue
	elif [[ "$subject" =~ $BREAKING && "$MAJOR" -ge 1 ]]; then
		MAJOR=$((MAJOR + 1)) MINOR=0 PATCH=0
	elif [[ "$subject" =~ $BREAKING || "$subject" =~ $FEATURE ]]; then
		MINOR=$((MINOR + 1)) PATCH=0
	else
		PATCH=$((PATCH + 1))
	fi
done <<<"$COMMITS"
echo "${MAJOR}.${MINOR}.${PATCH}"
