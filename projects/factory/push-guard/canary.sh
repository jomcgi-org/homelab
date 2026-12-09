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
git fetch -q --depth=1 origin refs/heads/main
probe_id=${FACTORY_PUSH_PROBE_ID:-$(cat /proc/sys/kernel/random/uuid)}
[[ $probe_id =~ ^[a-f0-9-]{32,36}$ ]]
ref=refs/heads/factory/canary-$probe_id
tip=$(git -c user.name=canary -c user.email=canary@localhost commit-tree \
	'FETCH_HEAD^{tree}' -p FETCH_HEAD -m "test(factory): verify guarded push")
git push --force-with-lease="$ref:" origin "$tip:$ref"
observed=$(git ls-remote --exit-code --refs origin "$ref")
[[ $observed == "$tip"$'\t'"$ref" ]]
# Allow the connector to independently observe this exact ref before cleanup.
if [[ -n ${FACTORY_PUSH_PROBE_ID:-} ]]; then
	sleep 45
fi
git push --force-with-lease="$ref:$tip" origin ":$ref"
# A successful lookup with empty output confirms deletion on the read path.
remaining=$(git ls-remote --refs origin "$ref")
if [[ -n $remaining ]]; then
	echo "Temporary ref $ref still exists on GitHub after deletion" >&2
	exit 1
fi
echo "Verified guarded push of $tip to $ref on GitHub"
