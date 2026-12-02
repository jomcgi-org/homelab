#!/usr/bin/env bash
set -euo pipefail

helm=$1
chart=$(dirname "$2")
values=$3
operator_filter=$4
operator_manifest=$5
crd_filter=$6
crd_manifest=$7
render=$(mktemp "${TEST_TMPDIR:-/tmp}/render.XXXXXX")
trap 'rm -f "$render"' EXIT
"$helm" template external-secrets "$chart" --namespace external-secrets \
	--kube-version 1.37.2 --include-crds --skip-tests -f "$values" >"$render"
awk -f "$operator_filter" "$render" | diff -- "$operator_manifest" -
awk -f "$crd_filter" "$render" | diff -- "$crd_manifest" -
