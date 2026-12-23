#!/usr/bin/env bash
# Run the shared policies on the Cilium version of the factory. The Python tests
# read the text of a policy. This test asks the agent what a pod can look up and
# reach. It needs a GitHub runner, because kind cannot start on the BuildBuddy
# kernel.
set -euo pipefail
cd "$(dirname "$0")"
cilium=../../../cilium
cluster=network-policy
tmp=$(mktemp -d)
export KUBECONFIG="$tmp/kubeconfig"

cleanup() {
	local result=$?
	if ((result != 0)); then
		kubectl get pods,cnp,ccnp -A -o wide || true
		kubectl -n kube-system logs ds/cilium -c cilium-agent --tail=50 || true
	fi
	docker rm -f outside || true
	kind delete cluster --name "$cluster" || true
	rm -rf "$tmp"
}
trap cleanup EXIT

kind create cluster --name "$cluster" --config - <<'YAML'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
networking:
  disableDefaultCNI: true
  kubeProxyMode: none
YAML

# The values of the factory. The flags replace what one kind node does not have:
# the API address and the NIC, a second node for the operator and for WireGuard,
# and the certificates of Hubble.
read -r url sum < <(jq -r '"\(.source) \(.sha256)"' "$cilium/chart-mirror.json")
curl -fsSL "$url" -o "$tmp/cilium.tgz"
echo "$sum  $tmp/cilium.tgz" | sha256sum --check
helm install cilium "$tmp/cilium.tgz" -n kube-system \
	-f "$cilium/values.yaml" -f "$cilium/images-active.yaml" \
	--set k8sServiceHost="$cluster-control-plane" --set k8sServicePort=6443 \
	--set devices=eth0 --set operator.replicas=1 --set encryption.enabled=false \
	--set hubble.relay.enabled=false --set hubble.tls.enabled=false
kubectl -n kube-system rollout status ds/cilium --timeout=300s

# One host outside the cluster. CoreDNS answers its name, so no check depends on
# the internet.
image=$(sed -n 's/^ *image: //p' probe.yaml)
docker run -d --quiet --name outside --network kind "$image" netexec --http-port=8080
outside=$(docker inspect -f '{{.NetworkSettings.Networks.kind.IPAddress}}' outside)
cat >"$tmp/Corefile" <<EOF
.:53 {
	errors
	health
	ready
	kubernetes cluster.local
	hosts {
		$outside outside.example
		fallthrough
	}
}
EOF
kubectl -n kube-system create configmap coredns --from-file="$tmp/Corefile" \
	--dry-run=client -o yaml | kubectl replace -f -
kubectl -n kube-system rollout restart deploy/coredns
kubectl -n kube-system rollout status deploy/coredns --timeout=180s

# `plain` has no policy of its own. grants.yaml holds the policies of the others.
for ns in plain granted peer argocd onepassword; do kubectl create namespace "$ns"; done
for ns in plain granted peer; do kubectl -n "$ns" apply -f probe.yaml; done
kubectl wait pod -l app=probe -A --for=condition=Ready --timeout=180s

# `dns` prints the code of the answer. `tcp` prints "open", or the reason of
# agnhost: DNS for a lookup that failed and TIMEOUT for a packet that got lost.
ask() {
	case "$2" in
	dns) kubectl -n "$1" exec probe -- dig +time=2 +tries=1 +noall +comments "$3" |
		sed -n 's/.*status: \([A-Z]*\).*/\1/p' ;;
	tcp) kubectl -n "$1" exec probe -- /agnhost connect --timeout=3s "$3" 2>&1 && echo open ;;
	esac
}

zone=svc.cluster.local
failed=0
# A row needs the same right answer twice, so that one slow answer does not count as
# a closed way. The other tries give the agent time to load a policy.
expect() {
	local got right=0
	for _ in {1..10}; do
		got=$(ask "$1" "$2" "$3") || true
		if [[ "$got" != "$4"* ]]; then
			right=0
			sleep 2
		elif ((++right == 2)); then
			echo "ok: $1 $2 $3 $4"
			return
		fi
	done
	echo "FAILED: $1 $2 $3 does not give $4 twice in a row. The last answer is '$got'."
	failed=1
}

# These ways are open without a policy, so a policy closes them below.
expect plain tcp kubernetes.default:443 open
expect plain tcp probe.peer:8080 open
expect plain tcp outside.example:8080 open

kubectl kustomize ../../resources | kubectl apply --server-side -f - -f grants.yaml
kubectl wait cnp,ccnp --all -A --for=condition=Valid --timeout=60s

# A pod without a policy of its own can look up names and reach nothing. The closed
# ways come first: they show that the agent enforces the policies.
expect plain tcp probe.peer:8080 TIMEOUT
expect plain tcp kubernetes.default:443 TIMEOUT
expect plain tcp outside.example:8080 TIMEOUT
expect plain dns "kubernetes.default.$zone" NOERROR
expect plain dns outside.example NOERROR

# A policy opens what it names, and only if both ends agree.
expect granted tcp probe.plain:8080 TIMEOUT
expect granted tcp kubernetes.default:443 TIMEOUT
expect peer tcp probe.granted:8080 TIMEOUT
expect granted tcp probe.peer:8080 open
expect granted tcp outside.example:8080 open

exit "$failed"
