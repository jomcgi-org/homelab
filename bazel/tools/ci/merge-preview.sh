#!/usr/bin/env bash
# Hold the original failure until BuildBuddy has reported on GitHub's exact
# merge commit. A failed probe never changes the head workflow's exit code.
set -eu
[[ ${GIT_PR_NUMBER:-} =~ ^[1-9][0-9]*$ ]] || exit 0
[[ ${GIT_BASE_BRANCH:-main} == main ]] || exit 0
[[ ${GIT_BRANCH:-} == factory/* ]] || exit 0
repo=jomcgi-org/homelab
# Only replay a factory head present in the trusted repository. A fork can
# use the same branch name and has a refs/pull/N/merge in the base repo.
origin="https://github.com/$repo.git"
git fetch -q "$origin" "refs/heads/$GIT_BRANCH"
[[ $(git rev-parse FETCH_HEAD) == "$(git rev-parse HEAD)" ]] || exit 0
git fetch -q "$origin" "refs/pull/$GIT_PR_NUMBER/merge"
preview=$(git rev-parse FETCH_HEAD)
[[ $(git rev-parse "$preview^2") == "$(git rev-parse HEAD)" ]] || exit 0
git merge-base --is-ancestor "$preview^1" HEAD && exit 0

ref="refs/heads/factory-merge-preview/$GIT_PR_NUMBER-$preview"
# Use the existing CI push credential only against the fixed repository.
remote="https://x-access-token:${GHCR_TOKEN}@github.com/$repo.git"
git push --quiet "$remote" "$preview:$ref" >/dev/null 2>&1 || exit 1
trap 'git push --quiet "$remote" ":$ref" >/dev/null 2>&1 || true' EXIT
for ((attempt = 0; attempt < 120; attempt++)); do
	state=$(curl -fsS --max-time 15 -H "Authorization: Bearer $GHCR_TOKEN" \
		"https://api.github.com/repos/$repo/commits/$preview/statuses?per_page=100" |
		python3 -c 'import json,sys
print(next((s["state"] for s in json.load(sys.stdin)
            if s["context"] == "pr-checks" and s["creator"]["login"] == "buildbuddy-io[bot]"), ""))') || state=""
	case "$state" in
	success | failure | error) exit 0 ;;
	esac
	sleep 30
done
