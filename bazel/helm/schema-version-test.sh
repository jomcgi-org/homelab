#!/usr/bin/env bash
set -euo pipefail

schema=$(sed -nE 's/^KUBERNETES_VERSION="([0-9]+\.[0-9]+\.[0-9]+)"$/\1/p' "$1")
archive=$(sed -nE 's/^[[:blank:]]*strip_prefix = "kubernetes-json-schema-[0-9a-f]+\/v([0-9.]+)-standalone-strict",/\1/p' "$2")
cluster_minor=$(sed -nE 's/^K3S_VERSION="v([0-9]+\.[0-9]+)\.[0-9]+\+k3s[0-9]+"$/\1/p' "$3")
if [[ -z "$schema" || "$schema" != "$archive" || "${schema%.*}" != "$cluster_minor" ]]; then
	echo "Kubernetes schema $schema, archive $archive, and k3s minor $cluster_minor must agree" >&2
	exit 1
fi
