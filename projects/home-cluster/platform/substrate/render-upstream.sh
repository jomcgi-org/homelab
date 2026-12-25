#!/usr/bin/env bash
# Copy Agent Substrate's install manifests at the pinned release into
# resources/upstream/, with every image pinned by digest.
#
# Upstream (agent-substrate/substrate) publishes no Helm chart. Its installer,
# ate-setup, applies manifests/ate-install from the release checkout and fills
# in the settings of the cluster. ArgoCD applies the same files here: this
# script copies them unchanged apart from the image lines, and the kustomize
# patches and files in resources/ hold every setting of this cluster. The two
# gateways (resources/atenet-router.yaml and resources/atenet-egress.yaml) are
# not copied: this cluster owns them, because the release's gateways have no
# networkAuthorization rule for the callers of the router.
# This cluster also owns resources/ate-otel-config.yaml. Skip the upstream
# file because it only sets the GKE collector endpoint.
# Generated key material comes from projects/home-cluster/bootstrap-substrate.sh.
#
# Fork overlay (gVisor sandbox fork). The ateapi, atecontroller and atelet
# images and the WorkerPool CRD come from the jomcgi-org/substrate fork at
# FORK_COMMIT, a rebase onto the release. The fork changes no other manifest,
# so every other object and image stays at VERSION. The images are the ones the
# manual workflow .github/workflows/substrate-fork-images.yml published. The
# overlay is not optional: every run renders the fork images. To return to the
# release, revert the change or edit this script.
#
# Rerun after changing VERSION, COMMIT, FORK_COMMIT or a digest; review the
# diff of upstream/. Needs git and crane.
set -euo pipefail

# Keep VERSION in step with the Agent Substrate row of
# projects/home-cluster/README.md, and FORK_COMMIT with FORK_COMMIT in
# projects/home-cluster/bootstrap-substrate.sh (its fork kubectl-ate).
VERSION="1.1.0"
COMMIT="16a64bfcacc70d0c151d3a4be810fe87632f34a5"
REPO="https://github.com/agent-substrate/substrate.git"
IMAGES="ghcr.io/agent-substrate/substrate"
# The release image of each command the manifests name as ko://.
declare -A RELEASE_DIGEST=(
	["ate-idp-server"]="sha256:5f97994eebd1aff72339589a0b968897bdd94da0273a495f13a5de8dcfcfdc6b"
	["kubernetes-secrets"]="sha256:00b12294089a5b0c660f64f4a4ea4ff771209658449ff2f58143fb61a63f6d6f"
	["objectstore-plugin"]="sha256:de4d9899e9db92e00c54d20df5af0e0dddff19ffc617ce5ba7355346b395cc23"
	["podcertcontroller"]="sha256:01871f613942b12b8a91a5887b10f00fa04e2c2dbefdc0a280458523b81d9573"
)

FORK_REPO="https://github.com/jomcgi-org/substrate.git"
FORK_COMMIT="d2077e5332da5ec542503976c20f052690d3a1b6"
FORK_IMAGES="ghcr.io/jomcgi-org/homelab/substrate-fork"
FORK_TAG="fork-${FORK_COMMIT:0:12}"
declare -A FORK_DIGEST=(
	["ateapi"]="sha256:6900a4ca5fba1363b7e4483d371ef0db3a12b3d6907f5bd34f41dd352a51d1e6"
	["atecontroller"]="sha256:77caa0a1451b905c797822ffd6f701cbf148c1d2a0777458b987345f85474b35"
	["atelet"]="sha256:81231357715c1074d42ae7b516aee114ce993880013404016691f7649b0b6e08"
)

# Source paths in the release. ate-controller.yaml holds the ate-system
# Namespace too, so ate-system-namespace.yaml would declare it twice.
MANIFESTS=(
	manifests/ate-install/generated/ate.dev_sandboxconfigs.yaml
	manifests/ate-install/generated/role.yaml
	manifests/ate-install/pod-certificate-controller.yaml
	manifests/ate-install/ate-api-server.yaml
	manifests/ate-install/ate-controller.yaml
	manifests/ate-install/ate-idp-server.yaml
	manifests/ate-install/atelet.yaml
	manifests/ate-install/ate-system-networkpolicies.yaml
	manifests/ate-install/sandboxconfig-gvisor.yaml
	manifests/ate-install/sandboxconfig-validation.yaml
	manifests/ate-install/postgres/postgres.yaml
	manifests/egress-credential-injection/k8s-credential-provider.yaml
)
CRD="manifests/ate-install/generated/ate.dev_workerpools.yaml"

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
OUT="${HERE}/resources/upstream"

tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT

checkout() { # repo ref commit dir
	git init --quiet "$4"
	git -C "$4" fetch --quiet --depth 1 "$1" "$2"
	git -C "$4" -c advice.detachedHead=false checkout --quiet FETCH_HEAD
	if [[ "$(git -C "$4" rev-parse HEAD)" != "$3" ]]; then
		echo "$1 $2 is not commit $3" >&2
		exit 1
	fi
}

copy() { # comment-marker source-dir source-path destination provenance
	{
		echo "$1 Copied by render-upstream.sh from $5"
		echo "$1 $3. Do not edit."
		cat "$2/$3"
	} >"${OUT}/$4"
}

checkout "${REPO}" "refs/tags/v${VERSION}" "${COMMIT}" "${tmp}/src"
checkout "${FORK_REPO}" "${FORK_COMMIT}" "${FORK_COMMIT}" "${tmp}/fork"

# Every fork manifest but the WorkerPool CRD must equal the release's, or the
# copies below would leave a fork change out.
for path in "${MANIFESTS[@]}" pkg/postgressetup/setup.sql; do
	if ! cmp -s "${tmp}/src/${path}" "${tmp}/fork/${path}"; then
		echo "the fork changes ${path}, which this script takes from the release" >&2
		exit 1
	fi
done

rm -rf "${OUT}"
mkdir -p "${OUT}"
release="agent-substrate/substrate v${VERSION} (${COMMIT})"
for path in "${MANIFESTS[@]}"; do
	copy "#" "${tmp}/src" "${path}" "$(basename "${path}")" "${release}"
done
copy "--" "${tmp}/src" pkg/postgressetup/setup.sql postgres-setup.sql "${release}"
copy "#" "${tmp}/fork" "${CRD}" "$(basename "${CRD}")" "the fork, ${FORK_REPO%.git} ${FORK_COMMIT}"

pin() { # command image tag digest
	local got
	got="$(crane digest "$2:$3")"
	if [[ "${got}" != "$4" ]]; then
		echo "$2:$3 is ${got}, not $4" >&2
		exit 1
	fi
	if ! grep -rqE "image: ko://go\.ate\.dev/substrate/cmd/$1\$" "${OUT}"; then
		echo "no manifest runs $1" >&2
		exit 1
	fi
	grep -rlE "image: ko://go\.ate\.dev/substrate/cmd/$1\$" "${OUT}" |
		xargs sed -i -E "s#image: ko://go\.ate\.dev/substrate/cmd/$1\$#image: $2:$3@$4#"
}
for name in "${!RELEASE_DIGEST[@]}"; do
	command="${name}"
	[[ "${name}" != kubernetes-secrets ]] || command="credential-provider/kubernetes-secrets"
	pin "${command}" "${IMAGES}/${name}" "v${VERSION}" "${RELEASE_DIGEST[${name}]}"
done
for name in "${!FORK_DIGEST[@]}"; do
	pin "${name}" "${FORK_IMAGES}/${name}" "${FORK_TAG}" "${FORK_DIGEST[${name}]}"
done

if grep -rn "ko://" "${OUT}"; then
	echo "an image above has no release or fork build" >&2
	exit 1
fi
if grep -rnE "^[ -]*image: " "${OUT}" | grep -vE "@sha256:[0-9a-f]{64}\"?\$"; then
	echo "an image above is not pinned by digest" >&2
	exit 1
fi

echo "copied $(find "${OUT}" -name '*.yaml' | wc -l) manifests and postgres-setup.sql into ${OUT}"
