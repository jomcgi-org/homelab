#!/usr/bin/env bash
# Run from the Homelab checkout. ko uses the publisher's existing registry login.
set -euo pipefail
case "${1:-}" in
--publish) publish=true ;;
"") publish=false ;;
*)
	echo "usage: bash build.sh [--publish]" >&2
	exit 2
	;;
esac
overlay_dir=$(cd "$(dirname "$0")" && pwd)
homelab_ref=$(git -C "$overlay_dir" rev-parse HEAD)
substrate_ref=8aafbf76824720abb3de915653df15b35ea620ce
build_dir=$(mktemp -d)
trap 'rm -rf "$build_dir"' EXIT
git -C "$build_dir" init -q
git -C "$build_dir" fetch --quiet --depth=1 https://github.com/jomcgi-org/substrate "$substrate_ref"
git -C "$build_dir" checkout --quiet --detach FETCH_HEAD
cd "$build_dir"
bash "$overlay_dir/install.sh"
go test ./cmd/atecontroller/internal/workersync
ko=$(cd hack/tools/ko && go tool -n ko)
export KO_DOCKER_REPO=ghcr.io/jomcgi-org/homelab/substrate-fork
export KO_DEFAULTPLATFORMS=linux/amd64
"$ko" build --base-import-paths --push="$publish" \
	--tags="fork-${substrate_ref:0:12}-retire-${homelab_ref:0:12}" \
	--image-label="org.opencontainers.image.revision=$homelab_ref" \
	--image-label="org.opencontainers.image.source=https://github.com/jomcgi-org/homelab" \
	./cmd/atecontroller
