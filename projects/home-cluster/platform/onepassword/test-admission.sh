#!/usr/bin/env bash
# Exercise the installed policy without creating items or reading Secrets.
set -euo pipefail
check() {
	local namespace=$1 path=$2 expected=$3 response
	response=$(
		kubectl create --dry-run=server -f - 2>&1 <<YAML
apiVersion: onepassword.com/v1
kind: OnePasswordItem
metadata:
  generateName: admission-test-
  namespace: $namespace
spec:
  itemPath: $path
YAML
	) || {
		echo "$response" >&2
		return 1
	}
	local observed=listed
	if [[ $response == *"Warning:"*"OnePasswordItem itemPath is not assigned to this namespace"* ]]; then
		observed=unlisted
	fi
	[[ $observed == "$expected" ]]
}
check hikes vaults/k8s-homelab/items/ghcr-read-permissions listed
check hikes vaults/k8s-homelab/items/factory-gh-app unlisted
check ate-system vaults/k8s-homelab/items/ghcr-read-permissions listed

# Exercise the item requested by each workload using its manifest as the fixture.
fixture_root=.
if [[ -n ${TEST_SRCDIR:-} ]]; then
	fixture_root="$TEST_SRCDIR/$TEST_WORKSPACE"
fi
check_workload() {
	local path
	path=$(awk '$1 == "itemPath:" { print $2 }' "$fixture_root/$2")
	[[ -n $path && $path != *$'\n'* ]]
	check "$1" "$path" listed
}
check_workload capacity-forecast projects/capacity-forecast/chart/templates/worker.yaml
check factory synthetic-unassigned-item unlisted
check_workload factory projects/factory/chart/templates/semgrep-sync.yaml
broker_item_path=$(kubectl get onepassworditem factory-github-app -n factory -o jsonpath='{.spec.itemPath}')
check factory-credentials "${broker_item_path:?broker item path is missing}" listed
# Take the sibling factory item from the applied admission list.
sibling_item_path=$(
	kubectl get configmap onepassword-allowed-items -n argocd -o jsonpath='{.data.factory}' |
		grep -vxF "$broker_item_path" | head -n 1
) || true
check factory-credentials "${sibling_item_path:?sibling factory item path is missing}" unlisted
