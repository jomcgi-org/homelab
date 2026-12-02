#!/usr/bin/env bash
set -euo pipefail

helm=$1
archive=$2
shared_values=$3
factory_values=$4
operator_filter=$5
operator_manifest=$6
crd_filter=$7
crd_manifest=$8
render=$(mktemp "${TEST_TMPDIR:-/tmp}/render.XXXXXX")
trap 'rm -f "$render"' EXIT
"$helm" template cnpg "$archive" --namespace cnpg-system --kube-version 1.37.2 \
	--include-crds --skip-tests -f "$shared_values" -f "$factory_values" >"$render"
awk -f "$operator_filter" "$render" | diff -- "$operator_manifest" -
awk -f "$crd_filter" "$render" | diff -- "$crd_manifest" -
