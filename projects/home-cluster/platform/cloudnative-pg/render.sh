#!/usr/bin/env bash
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

wget -qO "$work/chart.tgz" https://github.com/cloudnative-pg/charts/releases/download/cloudnative-pg-v0.30.0/cloudnative-pg-0.30.0.tgz
echo "993da831f6ef8dd38b8d22da88a4c21fc4d5a520c02a1ceee4cde4f593e77c3c  $work/chart.tgz" | sha256sum -c - >&2
helm template cnpg "$work/chart.tgz" --namespace cnpg-system \
	--kube-version 1.37.2 --include-crds --skip-tests \
	-f projects/home-cluster/platform/cloudnative-pg/deploy/values.yaml \
	-f projects/home-cluster/platform/cloudnative-pg/values.yaml >"$work/render.yaml"
echo "bc5610fc32931cd0ce69b74762637af09d6556cad9d321e8c2295d3eaa0bfc22  $work/render.yaml" | sha256sum -c - >&2
cat "$work/render.yaml"
