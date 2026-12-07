#!/usr/bin/env bash
set -euo pipefail
script=$(cd "$(dirname "$0")" && pwd)/merge-preview.sh
yaml=$(dirname "$script")/../../../buildbuddy.yaml
tmp=$(mktemp -d)
fixture=${tmp##*/}
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
git init -q -b main
git config user.email example@example.org
git config user.name Test
git commit -qm base --allow-empty
git switch -qc head
git commit -qm change --allow-empty
git switch -q main
git commit -qm advance --allow-empty
git merge -q --no-ff head -m preview
preview=$(git rev-parse HEAD)
export preview
git update-ref refs/pull/7/merge "$preview"
git switch -q head
git branch factory/HOME-7 head
git config --add "url.$tmp.insteadOf" https://github.com/jomcgi-org/homelab.git
git config --add "url.$tmp.insteadOf" "https://x-access-token:$fixture@github.com/jomcgi-org/homelab.git"
# Observe the replay ref while the head failure is held for the producer.
cat >curl <<'MOCK'
#!/usr/bin/env bash
set -eu
[[ ${!#} == "https://api.github.com/repos/jomcgi-org/homelab/commits/$preview/statuses?per_page=100" ]]
test "$(git rev-parse "refs/heads/factory-merge-preview/7-$preview")" = "$preview"
touch observed
echo '[{"context":"pr-checks","creator":{"login":"buildbuddy-io[bot]"},"state":"success"}]'
MOCK
# A broken handoff must fail the test immediately.
printf '#!/bin/sh\nexit 1\n' >./sleep
chmod +x curl sleep
export PATH="$tmp:$PATH" GIT_PR_NUMBER=7 GIT_BRANCH=factory/HOME-7 GHCR_TOKEN="$fixture"
grep -Fq '          - "factory-merge-preview/*"' "$yaml"
"$script"
test -f observed
if git show-ref --verify --quiet "refs/heads/factory-merge-preview/7-$preview"; then
	exit 1
fi
rm observed
git commit -qm fork --allow-empty
"$script"
test ! -f observed
