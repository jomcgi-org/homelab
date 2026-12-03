#!/usr/bin/env bash
# Hash the deployed release, normalizing the label changed by chart publishing.
set -euo pipefail
deploy=$(cd "$(dirname "$0")" && pwd)
case "${1:-}" in
--write | --check) ;;
*) exit 2 ;;
esac
mode=$1
shift
digest=$("$@" template factory "$deploy/../chart" -n kagent -f "$deploy/values.yaml" |
	sed -E 's|(helm\.sh/chart: factory-)[^[:space:]]+|\1VERSION|g' |
	sha256sum)
digest=${digest%% *}
if [[ $mode == --write ]]; then
	printf '%s\n' "$digest" >"$deploy/render.sha256"
else
	printf '%s\n' "$digest" | diff -u "$deploy/render.sha256" -
fi
