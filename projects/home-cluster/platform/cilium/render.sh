#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
archive=${1:-}
if [[ -z "$archive" ]]; then
	archive="$work/chart.tgz"
	wget -qO "$archive" https://helm.cilium.io/cilium-1.20.4.tgz
fi
echo "505abff8385811df1a949776fc42e9f10697989a332acc86d6e8933efcb855ed  $archive" | sha256sum -c - >&2
"${HELM:-helm}" template cilium "$archive" --namespace kube-system --kube-version 1.37.2 \
	--include-crds -f values.yaml >"$work/render.yaml"
echo "6699fb536c662002a0ce74fcfa0bffccdf2c0900cf730cfd099ef0ceee3c05f4  $work/render.yaml" | sha256sum -c - >&2
cat "$work/render.yaml"
