#!/usr/bin/env bash
# Exercise the installed launcher from a different, dirty PR worktree.
set -euo pipefail
scripts=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin" "$tmp/pr"
cd "$tmp/pr"
git init -q
echo committed >page
git add page
git -c user.name=test -c user.email=test@example.org commit -qm fixture
echo uncommitted >page
cat >"$tmp/bin/docker" <<'STUB'
#!/usr/bin/env bash
set -eu
# Only the committed archive reaches the build process.
tar -xO page
STUB
cat >"$tmp/bin/ssh" <<'STUB'
#!/usr/bin/env bash
set -eu
[[ ${*: -1} == "build 42 $EXPECTED_SHA" ]]
echo c2ln
STUB
cat >"$tmp/bin/kubectl" <<'STUB'
#!/usr/bin/env bash
echo 'Forwarding from 127.0.0.1:48123 -> 8787'
exec sleep 20
STUB
cat >"$tmp/bin/curl" <<'STUB'
#!/usr/bin/env bash
set -eu
[[ ${*: -1} == "http://127.0.0.1:48123/42/$EXPECTED_SHA" ]]
[[ "$*" == *"X-Preview-Signature: c2ln"* ]]
[[ "$*" == *"--data-binary @bundle.json"* ]]
[[ $(cat bundle.json) == committed ]]
STUB
chmod +x "$tmp/bin/"*
export EXPECTED_SHA
EXPECTED_SHA=$(git rev-parse HEAD)
PATH="$tmp/bin:$PATH" PREVIEW_BUILD_IMAGE="build@sha256:$(printf '%064d' 0)" bash "$scripts/upload.sh" 42
