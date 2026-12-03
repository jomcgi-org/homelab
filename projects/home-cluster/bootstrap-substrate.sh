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
# Needs kubectl, curl, jq and openssl on a linux-x86_64 host.
set -euo pipefail

export KUBECONFIG="${KUBECONFIG:-$HOME/.kube/factory.yaml}"

# kubectl-ate from the Substrate release this cluster runs, the kagent-dev
# fork. Keep the version in step with VERSION in
# projects/home-cluster/platform/substrate/render-upstream.sh and the Agent
# Substrate row of projects/home-cluster/README.md.
SUBSTRATE_VERSION="v1.0.1"
KUBECTL_ATE_SHA256="455a3c465e9473575083cb54d5646eac0ba6f299f8e1b7e42077a3997c17afaa"
# Release assets are published for linux and darwin on amd64 and arm64; only
# linux-amd64's checksum is pinned here.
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
curl -fsSL -o "${tmp}/kubectl-ate" \
	"https://github.com/kagent-dev/substrate/releases/download/${SUBSTRATE_VERSION}/kubectl-ate-linux-amd64"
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
ca_pool "${PODCERT_NS}" service-dns-ca-pool ED25519
ca_pool "${PODCERT_NS}" pod-identity-ca-pool ED25519
ca_pool "${PODCERT_NS}" postgres-ca-pool ED25519
# External relying parties trust the actor identity root, so it is ECDSA P-256.
ca_pool "${ATE_NS}" actor-id-ca-pool ECDSAP256
ca_pool "${ATE_NS}" egress-mitm-ca-pool ECDSAP256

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
