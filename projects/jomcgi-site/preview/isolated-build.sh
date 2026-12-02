#!/usr/bin/env bash
set -euo pipefail
[[ $PREVIEW_BUILD_IMAGE =~ @sha256:[0-9a-f]{64}$ ]]
scripts=$(cd "$(dirname "$0")" && pwd)
exec docker run --platform linux/amd64 --network site-preview-build --rm -i --read-only --user 65532:65532 \
	--cap-drop ALL --security-opt no-new-privileges --pids-limit 512 \
	--memory 4g --cpus 2 --tmpfs /tmp:rw,size=1g --tmpfs /work:rw,mode=1777,size=3g \
	-e HOME=/tmp -v "$scripts/build.sh:/build.sh:ro" \
	"$PREVIEW_BUILD_IMAGE" bash /build.sh
