#!/usr/bin/env bash
# Create the Agent Substrate key material that Git must not hold. Run once from
# an operator machine after bootstrap-gitops.sh, and again to rebuild a lost
# cluster. It keeps every generated Secret that already exists; a rerun only
# rewrites actor-id-ca-certs from the current pool.
#
# `kubectl ate install` generates these on first install; the rest of what it
# installs is declared in projects/home-cluster/platform/substrate/. Until this runs, that
# Application's pods wait in ContainerCreating for the Secrets they mount.
#
#   podcertificate-controller-system/{service-dns,pod-identity,postgres}-ca-pool
#       the podcertificate controller's three signing CAs
#   ate-system/actor-id-ca-pool, actor-id-ca-certs (every root in it, no keys)
#       the actor identity CA, and the trust bundle the egress gateway reads
#   ate-system/actor-id-jwt-pool    the actor JWT signing keys
#   ate-system/egress-mitm-ca-pool  the egress gateway's interception CA
#   ate-system/snapshot-store-credentials
#       the access key of the in-cluster S3 snapshot store
#
# The Secret names and formats are the ones the kagent-dev fork's charts mount
# and its `kubectl ate install` creates (cmd/kubectl-ate/internal/install/
# bootstrap.go); the egress gateway mounts egress-mitm-ca-pool's tls.crt and
# tls.key, and ate-controller publishes its root as the egress-mitm.ate.dev
# trust bundle that actors project.
#
# The CAs are valid for one year, as ate-setup makes them. Substrate 1.0 has
# no CA rotation command (`kubectl ate admin` rotates only JWT keys), so the
# local rehearsal and operator procedure are in substrate-ca-rotation.md.
#
# Inputs:
#   KUBECONFIG   the factory cluster (default ~/.kube/factory.yaml)
# Needs kubectl, curl, jq, tar and openssl on a linux-x86_64 host.
set -euo pipefail

export KUBECONFIG="${KUBECONFIG:-$HOME/.kube/factory.yaml}"

# kubectl-ate from the jomcgi-org/substrate fork: the v1.0.1 release cannot
# make ECDSAP384 pools. .github/workflows/substrate-fork-images.yml publishes
# it as a ko image; the binary is /ko-app/kubectl-ate in the image's last
# layer. Keep FORK_COMMIT in step with FORK_COMMIT in
# projects/home-cluster/platform/substrate/render-upstream.sh.
FORK_COMMIT="8aafbf76824720abb3de915653df15b35ea620ce"
KUBECTL_ATE_IMAGE="jomcgi-org/homelab/substrate-fork/kubectl-ate"
KUBECTL_ATE_DIGEST="sha256:cd2154730b74d0fa77d2d69639d3c6e5cf0d074e55a0503131db7c24c5989830"
KUBECTL_ATE_SHA256="560819fb3a4da1b59f897ac229c1b952433624fc85386d1bfca55cdcff7c71df"
# The image is linux/amd64 only.
platform="$(uname -s | tr '[:upper:]' '[:lower:]')-$(uname -m)"
if [[ "${platform}" != "linux-x86_64" ]]; then
	echo "kubectl-ate is pinned for linux-x86_64 only; run this from such a host (this is ${platform})" >&2
	exit 1
fi

PODCERT_NS="podcertificate-controller-system"
ATE_NS="ate-system"

context="$(kubectl config current-context)"
echo "Bootstrapping Agent Substrate secrets on context ${context}"

tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT
# Anonymous pull from ghcr.io: the manifest by digest, then its last layer.
echo "kubectl-ate from fork ${FORK_COMMIT:0:12} (${KUBECTL_ATE_DIGEST})"
registry="https://ghcr.io/v2/${KUBECTL_ATE_IMAGE}"
token="$(curl -fsS "https://ghcr.io/token?scope=repository:${KUBECTL_ATE_IMAGE}:pull" | jq -r .token)"
curl -fsSL -o "${tmp}/manifest.json" -H "Authorization: Bearer ${token}" \
	-H "Accept: application/vnd.oci.image.manifest.v1+json" \
	"${registry}/manifests/${KUBECTL_ATE_DIGEST}"
echo "${KUBECTL_ATE_DIGEST#sha256:}  ${tmp}/manifest.json" | sha256sum -c --quiet
layer="$(jq -r '.layers[-1].digest' "${tmp}/manifest.json")"
curl -fsSL -o "${tmp}/layer.tar.gz" -H "Authorization: Bearer ${token}" "${registry}/blobs/${layer}"
echo "${layer#sha256:}  ${tmp}/layer.tar.gz" | sha256sum -c --quiet
tar -xzf "${tmp}/layer.tar.gz" -C "${tmp}" /ko-app/kubectl-ate
mv "${tmp}/ko-app/kubectl-ate" "${tmp}/kubectl-ate"
echo "${KUBECTL_ATE_SHA256}  ${tmp}/kubectl-ate" | sha256sum -c --quiet
chmod +x "${tmp}/kubectl-ate"
ate() { "${tmp}/kubectl-ate" "$@"; }

exists() { kubectl -n "$1" get secret "$2" >/dev/null 2>&1; }

# The substrate Application creates both namespaces too; whichever runs first
# makes them, and ArgoCD adopts them.
for ns in "${PODCERT_NS}" "${ATE_NS}"; do
	kubectl create namespace "${ns}" --dry-run=client -o yaml | kubectl apply --server-side --force-conflicts -f - # ratchet-allow: kubectl-mutate (one-time bootstrap of generated keys Git must not hold)
done

ca_pool() { # namespace name key-type
	if exists "$1" "$2"; then
		echo "kept ${1}/${2}"
	else
		ate admin make-ca-pool --secret-namespace "$1" --name "$2" --ca-id 1 --key-type "$3"
	fi
}
# Every CA is ECDSA P-384 (HOME-1426, after the NSA advisory of 2026-12-01).
# External relying parties trust the actor identity root, and they accept
# P-384 as widely as P-256. This only makes a missing pool; a live pool moves
# to P-384 by rotation (README.md, "P-384 CA pools and leaf keys (HOME-1426)").
ca_pool "${PODCERT_NS}" service-dns-ca-pool ECDSAP384
ca_pool "${PODCERT_NS}" pod-identity-ca-pool ECDSAP384
ca_pool "${PODCERT_NS}" postgres-ca-pool ECDSAP384
ca_pool "${ATE_NS}" actor-id-ca-pool ECDSAP384
ca_pool "${ATE_NS}" egress-mitm-ca-pool ECDSAP384

# RS256 per the CNSA 2.0 interim floor (RSA-3072 or P-384, HOME-1424).
# kubectl-ate makes RS256 keys at a fixed 4096 bits and has no ES384, so this
# is the supported choice above the floor. This only makes a missing pool; a
# live pool changes algorithm by rotation (add-jwt-key --alg RS256, wait for
# the key set, activate-jwt-key, then remove-jwt-key after an hour). See the
# Substrate guide docs/guides/actor-jwt-key-rotation.md.
if exists "${ATE_NS}" actor-id-jwt-pool; then
	echo "kept ${ATE_NS}/actor-id-jwt-pool"
else
	ate admin make-jwt-pool --secret-namespace "${ATE_NS}" --name actor-id-jwt-pool --alg RS256
fi

# The actor identity roots without their keys: every CA in the pool, as
# ate-setup's CreateActorIDCACertsSecret writes them (kube/capool.go), so a pool
# mid-rotation publishes both roots. Rewritten on every run.
kubectl -n "${ATE_NS}" get secret actor-id-ca-pool -o jsonpath='{.data.pool}' | base64 -d >"${tmp}/pool.json"
: >"${tmp}/ca.crt"
while read -r der; do
	base64 -d <<<"${der}" | openssl x509 -inform DER -outform PEM >>"${tmp}/ca.crt"
done < <(jq -r '.CAs[].RootCertificateDER' "${tmp}/pool.json")
if [[ ! -s "${tmp}/ca.crt" ]]; then
	echo "${ATE_NS}/actor-id-ca-pool holds no root certificate" >&2
	exit 1
fi
kubectl -n "${ATE_NS}" create secret generic actor-id-ca-certs --from-file=ca.crt="${tmp}/ca.crt" --dry-run=client -o yaml | kubectl apply --server-side --force-conflicts -f - # ratchet-allow: kubectl-mutate (one-time bootstrap of generated keys Git must not hold)

if exists "${ATE_NS}" snapshot-store-credentials; then
	echo "kept ${ATE_NS}/snapshot-store-credentials"
else
	# Through a file in the private temp directory, so the key never appears in
	# a process's arguments.
	(
		umask 077
		printf 'AWS_ACCESS_KEY_ID=substrate-%s\nAWS_SECRET_ACCESS_KEY=%s\n' \
			"$(openssl rand -hex 8)" "$(openssl rand -hex 32)" >"${tmp}/snapshot-store.env"
	)
	kubectl -n "${ATE_NS}" create secret generic snapshot-store-credentials --from-env-file="${tmp}/snapshot-store.env" # ratchet-allow: kubectl-mutate (one-time bootstrap of generated keys Git must not hold)
fi

echo "Agent Substrate secrets are in place; ArgoCD's substrate Application can start."
