#!/usr/bin/env bash
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

wget -qO "$work/chart.tgz" https://github.com/external-secrets/external-secrets/releases/download/helm-chart-2.15.0/external-secrets-2.15.0.tgz
echo "ed94d41cc67e392ea45e370345eb491b0fdc21387f1aaaefcf8e2e6c85089e1d  $work/chart.tgz" | sha256sum -c - >&2
helm template external-secrets "$work/chart.tgz" --namespace external-secrets \
	--kube-version 1.37.2 --include-crds --skip-tests \
	-f projects/home-cluster/platform/external-secrets/values.yaml >"$work/render.yaml"
echo "511bf4270abf5a57b35d60a3fb12f06510c5fffad64ae3834fecc4eae3ae9835  $work/render.yaml" | sha256sum -c - >&2
cat "$work/render.yaml"
