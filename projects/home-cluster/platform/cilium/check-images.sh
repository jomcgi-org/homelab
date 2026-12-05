#!/usr/bin/env bash
set -euo pipefail

dir=$(dirname "$0")
chart=$1
helm=$2
render=$(mktemp)
trap 'rm -f "$render"' EXIT
version=()
if [[ $# -eq 3 ]]; then version=(--version "$3"); fi
"$helm" template cilium "$chart" "${version[@]}" -n kube-system -f "$dir/values.yaml" -f "$dir/images-ghcr.yaml" >"$render"
# Reject malformed pins even if the lock is edited alongside the values.
awk '$1 == "image:" {gsub(/"/, "", $2); if ($2 !~ /^ghcr[.]io\/jomcgi\/homelab\/[^@]+@sha256:[0-9a-f]+$/ || length(substr($2, index($2, "@sha256:") + 8)) != 64) exit 1; seen++} END {if (!seen) exit 1}' "$render"
# Compare every container and init container, including both certgen hooks.
diff -u <(sed 's|^quay.io/|ghcr.io/jomcgi/homelab/upstream-images/|' "$dir/images.lock" | sort) \
	<(awk '$1 == "image:" {gsub(/"/, "", $2); print $2}' "$render" | sort -u)
