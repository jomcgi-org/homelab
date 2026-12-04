#!/usr/bin/env bash
set -euo pipefail

dir=$(dirname "$0")
chart=$1
helm=$2
render=$(mktemp)
trap 'rm -f "$render"' EXIT
version=()
if [[ $# -eq 3 ]]; then version=(--version "$3"); fi
"$helm" template cilium "$chart" "${version[@]}" -n kube-system -f "$dir/values.yaml" >"$render"
# Compare every container and init container, including both certgen hooks.
diff -u <(sed 's|^quay.io/|ghcr.io/jomcgi/homelab/upstream-images/|' "$dir/images.lock" | sort) \
	<(awk '$1 == "image:" {gsub(/"/, "", $2); print $2}' "$render" | sort -u)
