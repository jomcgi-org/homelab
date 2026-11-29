#!/usr/bin/env bash
# Run on Alpine x86_64 with the repository toolchain.
set -euo pipefail
out=${1:?output directory}
mkdir -p "$out"
out=$(cd "$out" && pwd)
cd "$(dirname "$0")"
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
root=$stage/root
mkdir -p "$root"
printf '%s\n' https://dl-cdn.alpinelinux.org/alpine/v3.22/{main,community} >"$stage/repos"
apk --root "$root" --initdb --no-cache --no-scripts --no-commit-hooks \
	--keys-dir /etc/apk/keys --repositories-file "$stage/repos" \
	--arch x86_64 add --no-chown nodejs=22.23.5-r0 busybox ca-certificates-bundle
ln -sf busybox "$root/bin/sh"
pnpm --filter fork-code-runner install --frozen-lockfile
pnpm --filter fork-code-runner deploy --offline --frozen-lockfile --prod --legacy "$root/runner"
tar -C "$root" -cf "$stage/layer.tar" .
repo=ghcr.io/jomcgi-org/homelab/substrate-fork/code-runner
python3 image.py "$stage/layer.tar" "$out/image.tar" "$repo"
digest=$(crane digest --tarball "$out/image.tar")
sed "s|IMAGE_REF|$repo@$digest|" template.yaml.in >"$out/template.yaml"
