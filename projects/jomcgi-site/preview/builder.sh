#!/usr/bin/env bash
# Install as the SSH forced command on the dedicated builder.
set -euo pipefail
[[ ${SSH_ORIGINAL_COMMAND:-} =~ ^build\ ([1-9][0-9]{0,9})\ ([0-9a-f]{40})$ ]]
pr=${BASH_REMATCH[1]}
sha=${BASH_REMATCH[2]}
[[ $PREVIEW_BUILD_IMAGE =~ @sha256:[0-9a-f]{64}$ ]]
scripts=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
git init -q src
git -C src fetch --quiet --depth=1 https://github.com/jomcgi-org/homelab.git "$sha"
[[ $(git -C src rev-parse FETCH_HEAD) == "$sha" ]]
# Only the archive crosses into the disposable container. The builder image
# supplies Node and pnpm. Its build script is mounted from the trusted install.
git -C src archive "$sha" | "$scripts/isolated-build.sh" >bundle
digest=$(sha256sum bundle)
printf 'jomcgi-site-preview-v1 %s %s %s' "$pr" "$sha" "${digest%% *}" >statement
openssl pkeyutl -sign -rawin -inkey "$PREVIEW_SIGNING_KEY" -in statement | openssl base64 -A
printf '\n'
