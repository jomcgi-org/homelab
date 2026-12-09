#!/usr/bin/env bash
# Run inside the candidate homelab coder with its deployed Git configuration.
set -euo pipefail

repo=https://github.com/jomcgi-org/homelab.git
receiver_origin=${1:?supply the receiver HTTPS origin from the candidate EgressPolicy}
[[ $receiver_origin =~ ^https://[a-zA-Z0-9.-]+$ && $receiver_origin != https://github.com ]]
receiver=$receiver_origin/jomcgi-org/homelab.git
if [[ $# -ge 2 && ${FACTORY_PUSH_CANDIDATE:-} != "$2" ]]; then
	echo "Run the write probe in the staged candidate workspace" >&2
	exit 1
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
git init -q "$tmp"
cd "$tmp"
git remote add origin "$repo"
[[ $(git remote get-url --push origin) == "$receiver" ]]
[[ $(git remote get-url origin) == "$repo" ]]
parent=${FACTORY_PUSH_PARENT:-refs/heads/main}
if [[ -n ${FACTORY_PUSH_PARENT:-} ]]; then
	[[ $parent =~ ^[0-9a-f]{40}$ ]]
fi
git fetch -q --depth=1 origin "$parent"
probe_id=${FACTORY_PUSH_PROBE_ID:-$(cat /proc/sys/kernel/random/uuid)}
[[ $probe_id =~ ^[a-f0-9-]{32,36}$ ]]
ref=refs/heads/factory/canary-$probe_id
message="test(factory): verify guarded push"
if [[ -n ${FACTORY_PUSH_PARENT:-} ]]; then
	message+=" $probe_id"
	export GIT_AUTHOR_DATE="1700000000 +0000" GIT_COMMITTER_DATE="1700000000 +0000"
	export GIT_AUTHOR_NAME=canary GIT_COMMITTER_NAME=canary GIT_AUTHOR_EMAIL=canary@localhost GIT_COMMITTER_EMAIL=canary@localhost
fi
tip=$(git -c user.name=canary -c user.email=canary@localhost commit-tree \
	'FETCH_HEAD^{tree}' -p FETCH_HEAD -m "$message")
phase=${FACTORY_PUSH_PHASE:-full}
case "$phase" in
full) ;;
publish | cleanup) [[ -n ${FACTORY_PUSH_PARENT:-} && -n ${FACTORY_PUSH_PROBE_ID:-} ]] ;;
*) exit 1 ;;
esac
if [[ $phase != cleanup ]]; then
	git push --force-with-lease="$ref:" origin "$tip:$ref"
	observed=$(git ls-remote --exit-code --refs origin "$ref")
	[[ $observed == "$tip"$'\t'"$ref" ]]
	if [[ $phase == publish ]]; then
		echo "Published $tip to $ref on GitHub"
		exit 0
	fi
fi
# Recovery can repeat cleanup after the first deletion reached GitHub.
if [[ $phase == cleanup ]]; then
	current=$(git ls-remote --refs origin "$ref")
	if [[ -n $current ]]; then
		[[ $current == "$tip"$'\t'"$ref" ]]
		git push --force-with-lease="$ref:$tip" origin ":$ref"
	fi
else
	git push --force-with-lease="$ref:$tip" origin ":$ref"
fi
# A successful lookup with empty output confirms deletion on the read path.
remaining=$(git ls-remote --refs origin "$ref")
if [[ -n $remaining ]]; then
	echo "Temporary ref $ref still exists on GitHub after deletion" >&2
	exit 1
fi
echo "Verified guarded push of $tip to $ref on GitHub"
