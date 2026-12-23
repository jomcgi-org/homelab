#!/usr/bin/env bash
# Hand the factory cluster to ArgoCD. Run once from an operator machine after
# nodes/bootstrap-nodes.sh, and again only to rebuild a lost cluster.
#
# The only imperative steps on the cluster are here: the Cilium CNI, the two 1Password
# bootstrap Secrets that nothing in Git may hold, a first install of Connect
# and ArgoCD from this repository's charts and values, the ArgoCD project
# default, and the factory-root Application.
# Every later change, including to those two charts, goes through a PR and is
# synced by ArgoCD, which adopts what this script installed.
#
# With --secrets-only, the script writes the two 1Password Secrets and nothing
# else. Use it to restore or rotate them on a cluster that ArgoCD runs.
#
# Inputs:
#   KUBECONFIG            the factory cluster (default ~/.kube/factory.yaml)
#   OP_CREDENTIALS_FILE   the Connect server's 1password-credentials.json
#   OP_CONNECT_TOKEN      an access token for that Connect server
# Both 1Password inputs come from the factory Connect server created in the
# 1Password admin console with read access to the k8s-homelab vault.
set -euo pipefail

if [[ -n "$*" && "$*" != --secrets-only ]]; then
	echo "usage: $0 [--secrets-only]" >&2
	exit 2
fi

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
export KUBECONFIG="${KUBECONFIG:-$HOME/.kube/factory.yaml}"

# ArgoCD adopts all of this, so write it under ArgoCD's field manager. A field
# that a second manager owns stays on the cluster after Git drops it, and
# ArgoCD still reports Synced.
apply() { kubectl apply --server-side --force-conflicts --field-manager=argocd-controller -f -; }

: "${OP_CREDENTIALS_FILE:?set OP_CREDENTIALS_FILE to the Connect 1password-credentials.json}"
: "${OP_CONNECT_TOKEN:?set OP_CONNECT_TOKEN to a Connect access token}"
# Check the file before any change, so that a wrong path cannot empty a Secret.
# The message leaves the path out: it can be the credentials by mistake.
[[ -r "${OP_CREDENTIALS_FILE}" ]] || {
	echo "cannot read the file that OP_CREDENTIALS_FILE names" >&2
	exit 1
}
# The Connect chart stores the file base64-encoded (OP_SESSION).
credentials="$(base64 -w0 <"${OP_CREDENTIALS_FILE}")"
: "${credentials:?OP_CREDENTIALS_FILE is empty}"

# The value comes on stdin: as an argument, it would be in the process list.
secret() {
	kubectl -n onepassword create secret generic "$1" --from-file="$2=/dev/stdin" --dry-run=client -o yaml | apply
}
secrets() {
	printf '%s' "${credentials}" | secret op-credentials 1password-credentials.json
	printf '%s' "${OP_CONNECT_TOKEN}" | secret onepassword-token token
}

context="$(kubectl config current-context)"
if [[ "$*" == --secrets-only ]]; then
	secrets
	echo "Wrote both Secrets on ${context}; to use them: KUBECONFIG=${KUBECONFIG} kubectl -n onepassword rollout restart deploy"
	exit 0
fi

# The Applications set more fields than the renders below, so a run after the
# handover would remove those. factory-root comes last: a run that failed can
# start again.
crd="$(kubectl get crd applications.argoproj.io --ignore-not-found -o name)"
if [[ -n "${crd}" ]]; then
	applications="$(kubectl get applications.argoproj.io --all-namespaces -o name)"
	if [[ -n "${applications}" ]]; then
		echo "ArgoCD runs ${context}: change it with a pull request, or its 1Password Secrets with --secrets-only" >&2
		exit 1
	fi
fi

echo "Bootstrapping GitOps on context ${context} ($(kubectl get nodes --no-headers | wc -l) nodes)"

# 0. Cilium, the CNI. Nothing else can schedule until it runs.
CILIUM_VERSION="1.20.5" # keep in step with projects/home-cluster/platform/cilium/chart-mirror.json
helm template cilium cilium --repo https://helm.cilium.io --version "${CILIUM_VERSION}" \
	-n kube-system -f "${ROOT}/projects/home-cluster/platform/cilium/values.yaml" \
	-f "${ROOT}/projects/home-cluster/platform/cilium/images-active.yaml" | apply
kubectl -n kube-system rollout status ds/cilium --timeout=10m
kubectl wait --for=condition=Ready nodes --all --timeout=5m

# 1. 1Password Connect and operator, with the bootstrap Secrets they read.
kubectl create namespace onepassword --dry-run=client -o yaml | apply
secrets
helm template connect "${ROOT}/projects/home-cluster/platform/onepassword/chart" -n onepassword --include-crds \
	-f "${ROOT}/projects/home-cluster/platform/onepassword/chart/values.yaml" | apply
kubectl -n onepassword rollout status deploy/onepassword-connect --timeout=5m
kubectl wait --for=condition=Established crd/onepassworditems.onepassword.com --timeout=2m

# 2. ArgoCD, rendered from the same chart and values its Application uses. Its
# HTTPRoute needs the Gateway API CRDs. A Job of k3s installs those, and it can
# start only now that the nodes run pods.
kubectl wait --for=create crd/httproutes.gateway.networking.k8s.io --timeout=5m
kubectl wait --for=condition=Established crd/httproutes.gateway.networking.k8s.io --timeout=2m
kubectl create namespace argocd --dry-run=client -o yaml | apply
helm template argocd "${ROOT}/projects/home-cluster/platform/argocd/chart" -n argocd \
	-f "${ROOT}/projects/home-cluster/platform/argocd/chart/values.yaml" \
	-f "${ROOT}/projects/home-cluster/platform/argocd/chart/values-factory.yaml" | apply
# These two do the syncs. Do not wait for argocd-server: it needs
# ClusterTrustBundle/factory-auth-internal, which the edge Application makes.
kubectl -n argocd rollout status deploy/argocd-repo-server --timeout=5m
kubectl -n argocd rollout status statefulset/argocd-application-controller --timeout=5m

# 3. The parent Application and its project. ArgoCD syncs nothing without that
# project. argocd-server would make it, but starts only after the edge
# Application. From here ArgoCD owns the cluster.
apply <<'EOF'
apiVersion: argoproj.io/v1alpha1
kind: AppProject
metadata: {name: default, namespace: argocd}
spec:
  sourceRepos: ["*"]
  destinations: [{server: "*", namespace: "*"}]
  clusterResourceWhitelist: [{group: "*", kind: "*"}]
EOF
apply <"${ROOT}/projects/home-cluster/factory-root-application.yaml"
echo "factory-root applied; watch: kubectl -n argocd get applications -w"
