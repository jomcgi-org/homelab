#!/usr/bin/env bash
# Build and test the factory argocd-server in a clean upstream checkout.
set -euo pipefail

platform_dir="$(cd "$(dirname "$0")" && pwd)"
source_commit=d0b5dfda404d4c0d5f364c0bb7561dad023a7f00
factory_commit="$(git -C "$platform_dir" rev-parse HEAD)"
tag="ghcr.io/jomcgi-org/homelab/argocd-factory:v3.3.18-factory-${factory_commit:0:12}"
checkout="$(mktemp -d)"
trap 'rm -rf "$checkout"' EXIT
git -C "$checkout" init -q
git -C "$checkout" fetch --depth=1 https://github.com/argoproj/argo-cd.git "$source_commit"
git -C "$checkout" checkout --detach FETCH_HEAD
git -C "$checkout" apply "$platform_dir/healer-termination.patch"
docker buildx build --platform linux/amd64 --target factory-server --load \
	--build-arg GIT_TAG=v3.3.18 --build-arg "GIT_COMMIT=$source_commit" \
	--label "org.opencontainers.image.revision=$factory_commit" \
	--label org.opencontainers.image.source=https://github.com/jomcgi-org/homelab \
	--tag "$tag" "$checkout"
printf 'Built and tested %s\n' "$tag"
