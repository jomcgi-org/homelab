#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
chart=../../chart
[[ $(kubectl config current-context) == kind-edge-oidc ]]
projects=../../../../..
fixture_namespaces=(edge t3 factory-landing argocd factory factory-discord grafana garage)
for ns in "${fixture_namespaces[@]}"; do kubectl create namespace "$ns"; done

# Use the CRDs and controller shipped with the edge chart.
kubectl apply -f "$projects/home-cluster/platform/priority/priority-class.yaml"
helm template crds "$chart"/charts/gateway-crds-helm-*.tgz --set crds.gatewayAPI.enabled=true --set crds.envoyGateway.enabled=true | kubectl apply --server-side -f -
# Exercise the production RoleBindings against the API server's authorizer.
sessions=("$projects/home-cluster/platform/kube-access/resources/sessions.yaml" session-namespace-probe.yaml)
# A grant in a new namespace brings its own setup through metadata.namespace.
session_namespaces=$(
	python3 - "${sessions[@]}" <<'PYTHON'
import sys

import yaml

namespaces = set()
for path in sys.argv[1:]:
    with open(path) as manifest:
        namespaces.update((doc or {}).get("metadata", {}).get("namespace") for doc in yaml.safe_load_all(manifest))
for namespace in sorted(namespaces - {None, "kube-system"}):
    print(namespace)
PYTHON
)
while IFS= read -r ns; do
	[[ -n "$ns" ]] || continue
	existing=$(kubectl get namespace "$ns" --ignore-not-found -o name)
	if [[ -z "$existing" ]]; then kubectl create namespace "$ns"; fi
done <<<"$session_namespaces"
# Applying the probe fails if discovery skipped its fixture-only namespace.
for manifest in "${sessions[@]}"; do kubectl apply -f "$manifest"; done
bash "$projects/home-cluster/platform/kube-access/check-session-access.sh" \
	--as=oidc-test-session --as-group=authentik:factory-kube-sessions
node_session=(--as=system:serviceaccount:kube-system:factory-node1-sessions)
for verb in get create; do
	kubectl auth can-i "${node_session[@]}" -n jomcgi-site-dev "$verb" pods/site-preview-0 --subresource=portforward --quiet
done
for denied in "-n jomcgi-site-dev create pods/other --subresource=portforward" \
	"-n jomcgi-site-prod create pods/site-preview-0 --subresource=portforward" \
	"-n jomcgi-site-dev create pods/site-preview-0 --subresource=exec"; do
	# shellcheck disable=SC2086 # Each fixture word is a separate kubectl argument.
	kubectl auth can-i "${node_session[@]}" $denied --quiet && exit 1
done
kubectl auth can-i --as=oidc-test-session --as-group=authentik:factory-kube-sessions \
	-n jomcgi-site-dev create pods/site-preview-0 --subresource=portforward --quiet && exit 1
# The storyboard's usage ingest takes uploads from the node session only.
remote_session=(--as=oidc-test-session --as-group=authentik:factory-kube-sessions)
for verb in get create; do
	kubectl auth can-i "${node_session[@]}" -n factory "$verb" pods/storyboard-usage-ingest-0 --subresource=portforward --quiet
	kubectl auth can-i "${remote_session[@]}" -n factory "$verb" pods/storyboard-usage-ingest-0 --subresource=portforward --quiet && exit 1
done
for denied in "create pods/storyboard-usage-ingest-1 --subresource=portforward" \
	"create pods/storyboard-usage-ingest-0 --subresource=exec" \
	"get secrets/factory-storyboard-storyboard-t3-usage-ingest-s3" \
	"get secrets/factory-storyboard-storyboard-t3-usage-s3" \
	"get secrets/factory-storyboard-storyboard-state-s3"; do
	# shellcheck disable=SC2086 # Each fixture word is a separate kubectl argument.
	kubectl auth can-i "${node_session[@]}" -n factory $denied --quiet && exit 1
done
# The CI attester takes `ci attest` from the node session only.
for verb in get create; do
	kubectl auth can-i "${node_session[@]}" -n factory "$verb" pods/factory-ci-attester-0 --subresource=portforward --quiet
	kubectl auth can-i "${remote_session[@]}" -n factory "$verb" pods/factory-ci-attester-0 --subresource=portforward --quiet && exit 1
	kubectl auth can-i "${node_session[@]}" -n factory "$verb" pods/factory-ci-attester-0 --subresource=exec --quiet && exit 1
done
# Node sessions reach NativeLink through the read-only forwarder only.
for verb in get create; do
	kubectl auth can-i "${node_session[@]}" -n nativelink "$verb" pods/nativelink-session-forward-0 --subresource=portforward --quiet
	kubectl auth can-i "${remote_session[@]}" -n nativelink "$verb" pods/nativelink-session-forward-0 --subresource=portforward --quiet && exit 1
	kubectl auth can-i "${node_session[@]}" -n nativelink "$verb" pods/nativelink-other --subresource=portforward --quiet && exit 1
done
# Node sessions reach the Bazel session server, and not the scaleset controller.
for verb in get create; do
	kubectl auth can-i "${node_session[@]}" -n ate-system "$verb" pods/bazel-scaleset-ate-ci-runner-remote-0 --subresource=portforward --quiet
	kubectl auth can-i "${remote_session[@]}" -n ate-system "$verb" pods/bazel-scaleset-ate-ci-runner-remote-0 --subresource=portforward --quiet && exit 1
	kubectl auth can-i "${node_session[@]}" -n ate-system "$verb" pods/bazel-scaleset-ate-ci-runner-other --subresource=portforward --quiet && exit 1
done
kubectl auth can-i "${node_session[@]}" -n prometheus get services/prometheus:9090 --subresource=proxy --quiet
# A proxied POST authorizes as create. Alertmanager accepts writes, so it
# has no proxy grant.
for denied in "create services/prometheus:9090 --subresource=proxy" \
	"get services/alertmanager:9093 --subresource=proxy" \
	"get services/alertmanager --subresource=proxy" \
	"get services/alert-relay:8080 --subresource=proxy" \
	"create pods/prometheus-0 --subresource=portforward"; do
	# shellcheck disable=SC2086 # Each fixture word is a separate kubectl argument.
	kubectl auth can-i "${node_session[@]}" -n prometheus $denied --quiet && exit 1
done
kubectl auth can-i --as=oidc-test-session --as-group=authentik:factory-kube-sessions \
	-n prometheus get services/prometheus:9090 --subresource=proxy --quiet && exit 1

helm install edge "$chart"/charts/gateway-helm-*.tgz -n edge --skip-crds --wait \
	--set crds.enabled=false --set deployment.priorityClassName=factory-platform \
	--set config.envoyGateway.provider.type=Kubernetes \
	--set config.envoyGateway.provider.kubernetes.deploy.type=GatewayNamespace

tmp=$(mktemp -d)
cleanup() {
	local result=$?
	if ((result != 0)); then
		kubectl get gateways,httproutes,securitypolicies,pods -A -o wide || true
		if [[ -f "$tmp/forward.log" ]]; then cat "$tmp/forward.log"; fi
	fi
	rm -rf "$tmp"
}
trap cleanup EXIT
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=issuer.edge.svc.cluster.local' \
	-addext 'subjectAltName=DNS:issuer.edge.svc.cluster.local' -keyout "$tmp/key.pem" -out "$tmp/ca.pem" 2>/dev/null
kubectl -n edge create secret tls factory-auth-internal-tls --cert="$tmp/ca.pem" --key="$tmp/key.pem"
kubectl -n edge create configmap factory-auth-internal-ca --from-file=ca.crt="$tmp/ca.pem"
openssl rand -hex 32 >"$tmp/client-secret"
for ns in "${fixture_namespaces[@]}"; do
	kubectl -n "$ns" create secret generic fixture --from-file=issuer.py --from-file="$tmp/key.pem" \
		--from-file="$tmp/ca.pem" --from-file="$tmp/client-secret"
	kubectl -n "$ns" apply -f fixture.yaml
	kubectl -n "$ns" rollout status deploy/fixture
done
kubectl -n edge expose deployment fixture --name issuer --port 80 --target-port 8080
kubectl -n t3 expose deployment fixture --name t3-relay --port 8080
kubectl -n t3 apply -f "$projects/home-cluster/platform/t3/resources/reference-grant.yaml"
# Garage's website endpoint for artifact.jomcgi.dev; the echo backend
# answers every path.
kubectl -n garage expose deployment fixture --name garage-web --port 3902 --target-port 8080
kubectl -n garage apply -f "$projects/home-cluster/platform/garage/resources/reference-grant.yaml"
# A real one-node Garage S3 API for signed share links (route
# artifact-share): a read-write key uploads, a read-only key signs.
kubectl -n garage create configmap garage-config --from-file=garage.toml
kubectl -n garage apply -f garage.yaml
kubectl -n garage rollout status deploy/garage --timeout=180s
garage() { kubectl -n garage exec deploy/garage -- /garage -c /etc/garage/garage.toml "$@"; }
node=$(garage node id -q | cut -d@ -f1)
garage layout assign -z kind -c 1G "$node"
garage layout apply --version 1
garage bucket create bosun-artifacts
export SHARE_RW_ID=GK000000000000000000000001
export SHARE_RW_SECRET
IFS= read -r SHARE_RW_SECRET < <(openssl rand -hex 32)
export SHARE_RO_ID=GK000000000000000000000002
export SHARE_RO_SECRET
IFS= read -r SHARE_RO_SECRET < <(openssl rand -hex 32)
garage key import --yes -n rw "$SHARE_RW_ID" "$SHARE_RW_SECRET"
garage key import --yes -n share "$SHARE_RO_ID" "$SHARE_RO_SECRET"
garage bucket allow --read --write bosun-artifacts --key rw
garage bucket allow --read bosun-artifacts --key share

# Use the production HTTPRoutes with fixture services at their backend ports.
kubectl -n factory-landing expose deployment fixture --name factory-landing --port 8080
kubectl -n argocd expose deployment fixture --name argocd-server --port 80 --target-port 8080
kubectl -n factory expose deployment fixture --name factory-itsaplan-web --port 3001 --target-port 8080
kubectl -n factory expose deployment fixture --name factory-itsaplan-api --port 3000 --target-port 8080
kubectl -n factory expose deployment fixture --name factory-broker --port 8081 --target-port 8080
kubectl -n grafana expose deployment fixture --name grafana --port 3000 --target-port 8080
kubectl -n grafana expose deployment fixture --name runbooks --port 8080
kubectl -n factory-discord expose deployment fixture --name bosun-hindsight-view --port 8080
kubectl -n factory-discord expose deployment fixture --name bosun-gallery --port 8080
cat <<'YAML' | kubectl -n factory-discord apply -f -
apiVersion: gateway.networking.k8s.io/v1beta1
kind: ReferenceGrant
metadata:
  name: edge-bosun-hindsight-view
  namespace: factory-discord
spec:
  from:
    - group: gateway.networking.k8s.io
      kind: HTTPRoute
      namespace: edge
  to:
    - group: ""
      kind: Service
      name: bosun-hindsight-view
    - group: ""
      kind: Service
      name: bosun-gallery
YAML
# Only the route is installed; satisfy the landing chart's packaging-time image check.
helm template factory-landing "$projects/factory-landing/chart" -n factory-landing --set-string "image.digest=sha256:$(printf '%064d' 0)" -s templates/httproute.yaml | kubectl -n factory-landing apply -f -
helm template argocd "$projects/home-cluster/platform/argocd/chart" -n argocd -f "$projects/home-cluster/platform/argocd/chart/values-factory.yaml" -s charts/argo-cd/templates/argocd-server/httproute.yaml | kubectl apply -f -
helm template factory "$projects/factory/chart" -n factory -f "$projects/factory/deploy/values.yaml" -s templates/itsaplan-route.yaml | kubectl apply -f -
# The factory chart names the production issuer, and issuer.py names the fixture
# issuer. kind has no Cilium CRDs.
issuer=$(sed -n 's|^ISSUER = "https://\([^/]*\)/.*|\1|p' issuer.py)
helm template factory "$projects/factory/chart" -n factory -f "$projects/factory/deploy/values.yaml" -s templates/codex-admin-route.yaml |
	sed "s/factory-auth\.jomcgi\.dev/$issuer/" |
	python3 -c 'import sys, yaml; print(yaml.safe_dump_all(d for d in yaml.safe_load_all(sys.stdin) if d["kind"] != "CiliumNetworkPolicy"))' |
	kubectl apply -f -
kubectl apply -f "$projects/home-cluster/platform/grafana/resources/route.yaml"
kubectl apply -f "$projects/home-cluster/platform/grafana/resources/runbooks-route.yaml"

templates=()
for template in gateway security-policy authentik-route backend-tls-policy t3-route artifact-route hindsight-route gallery-route oidc-client-secret oidc-sentinel; do
	templates+=(-s "templates/$template.yaml")
done
templates+=(--set authentik.service.name=issuer --set authentik.service.namespace=edge --set authentik.service.port=80)
# Exercise the production auth-internal HTTPS listener and BackendTLSPolicy path
# against the fixture issuer Service.
helm template edge "$chart" -n edge --set authentik.hostname=issuer.edge.svc.cluster.local "${templates[@]}" >"$tmp/edge.yaml"
kubectl apply -f "$tmp/edge.yaml"
kubectl -n edge wait gateway/edge --for=condition=Programmed --timeout=180s
kubectl -n edge rollout status deployment -l gateway.envoyproxy.io/owning-gateway-name=edge
# Read the token counter from the same proxy that handles the callback.
proxy=$(kubectl -n edge get deployment -l gateway.envoyproxy.io/owning-gateway-name=edge -o name)
kubectl -n edge port-forward "$proxy" 18080:10080 19001:19001 >"$tmp/forward.log" 2>&1 &
kubectl -n garage port-forward svc/garage 13900:3900 >"$tmp/garage-forward.log" 2>&1 &
for _ in {1..30}; do
	if curl -fsS -o /dev/null --aws-sigv4 aws:amz:garage:s3 --user "$SHARE_RW_ID:$SHARE_RW_SECRET" \
		-X PUT -H 'Content-Type: text/html; charset=utf-8' --data-binary '<h1>shared</h1>' \
		http://127.0.0.1:13900/bosun-artifacts/1501965852042330302/1501965852042330999/report.html; then
		break
	fi
	sleep 1
done
python3 session.py "$tmp/client-secret"

# Admission evaluates the production socket guards against the API server.
kubectl -n t3 create serviceaccount t3-relay
kubectl create namespace t3-ate
kubectl -n t3-ate create serviceaccount t3-ate-bridge
kubectl apply -f "$projects/home-cluster/platform/edge-admission/resources/policies.yaml"
cat >"$tmp/socket-probe.yaml" <<'YAML'
apiVersion: v1
kind: Pod
metadata:
  name: socket-probe
  ownerReferences:
    - apiVersion: apps/v1
      kind: ReplicaSet
      name: t3-relay-test
      uid: 11111111-1111-1111-1111-111111111111
      controller: true
spec:
  serviceAccountName: t3-relay
  containers:
    - name: probe
      image: busybox
      volumeMounts:
        - name: socket
          mountPath: /socket
          readOnly: true
  volumes:
    - name: socket
      hostPath:
        path: /run/t3-cluster
        type: Directory
YAML
denied=false
for _ in {1..15}; do
	if output=$(kubectl -n t3 create --dry-run=server -f "$tmp/socket-probe.yaml" 2>&1); then
		sleep 1
	elif [[ "$output" == *'Only the t3 relay may mount'* ]]; then
		denied=true
		break
	else
		printf '%s\n' "$output" >&2
		exit 1
	fi
done
[[ "$denied" == true ]]
kubectl -n t3 create --dry-run=server -f "$tmp/socket-probe.yaml" \
	--as=system:serviceaccount:kube-system:replicaset-controller
for mount in / /run /var/run /var/run/t3-cluster/t3.sock; do
	if output=$(sed "s|path: /run/t3-cluster|path: $mount|" "$tmp/socket-probe.yaml" |
		kubectl -n t3 create --dry-run=server -f - \
			--as=system:serviceaccount:kube-system:replicaset-controller 2>&1); then
		echo "unexpected hostPath admission: $mount" >&2
		exit 1
	fi
	if [[ "$mount" == /var/run/t3-cluster/t3.sock ]]; then
		[[ "$output" == *'Only the t3 relay may mount'* ]]
	else
		[[ "$output" == *'Only the t3 relay may mount'* || "$output" == *'Only the t3-ate bridge may mount'* ]]
	fi
done

# Admission evaluates the production t3-ate socket guard against the API server.
cat >"$tmp/t3-ate-socket-probe.yaml" <<'YAML'
apiVersion: v1
kind: Pod
metadata:
  name: t3-ate-socket-probe
  ownerReferences:
    - apiVersion: apps/v1
      kind: ReplicaSet
      name: t3-ate-bridge-test
      uid: 22222222-2222-2222-2222-222222222222
      controller: true
spec:
  serviceAccountName: t3-ate-bridge
  containers:
    - name: probe
      image: busybox
      volumeMounts:
        - name: socket
          mountPath: /socket
  volumes:
    - name: socket
      hostPath:
        path: /run/t3-ate-bridge
        type: Directory
YAML
denied=false
for _ in {1..15}; do
	if output=$(kubectl -n t3-ate create --dry-run=server -f "$tmp/t3-ate-socket-probe.yaml" 2>&1); then
		sleep 1
	elif [[ "$output" == *'Only the t3-ate bridge may mount'* ]]; then
		denied=true
		break
	else
		printf '%s\n' "$output" >&2
		exit 1
	fi
done
[[ "$denied" == true ]]
kubectl -n t3-ate create --dry-run=server -f "$tmp/t3-ate-socket-probe.yaml" \
	--as=system:serviceaccount:kube-system:replicaset-controller
for mount in / /run /var/run /run/t3-ate-client /var/run/t3-ate-bridge/bridge.sock; do
	if output=$(sed "s|path: /run/t3-ate-bridge|path: $mount|" "$tmp/t3-ate-socket-probe.yaml" |
		kubectl -n t3-ate create --dry-run=server -f - \
			--as=system:serviceaccount:kube-system:replicaset-controller 2>&1); then
		echo "unexpected t3-ate hostPath admission: $mount" >&2
		exit 1
	fi
	if [[ "$mount" == /run/t3-ate-client || "$mount" == /var/run/t3-ate-bridge/bridge.sock ]]; then
		[[ "$output" == *'Only the t3-ate bridge may mount'* ]]
	else
		[[ "$output" == *'Only the t3-ate bridge may mount'* || "$output" == *'Only the t3 relay may mount'* ]]
	fi
done

# Admission admits only the Scotland route's rate-limit patches, exactly.
probe_patch() {
	cat <<YAML
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: EnvoyPatchPolicy
metadata:
  name: ${2:-scotland-connector-rate-limit-capacity}
  namespace: edge
spec:
  targetRef:
    group: gateway.networking.k8s.io
    kind: Gateway
    name: edge
  type: JSONPatch
  jsonPatches:
    - type: type.googleapis.com/envoy.config.route.v3.RouteConfiguration
      name: edge/edge/http
      operation:
$1
YAML
}
expect_patch_denied() {
	local denied=false output
	for _ in {1..15}; do
		if output=$(probe_patch "$1" "${2:-}" | kubectl -n edge create --dry-run=server -f - 2>&1); then
			sleep 1
		elif [[ "$output" == *"the Scotland route's rate-limit"* ]]; then
			denied=true
			break
		else
			printf '%s\n' "$output" >&2
			exit 1
		fi
	done
	[[ "$denied" == true ]]
}
# A listener filter removal.
expect_patch_denied '        op: remove
        path: /virtual_hosts/0/routes/0'
# A header-injecting local_ratelimit config on another route (after auth).
expect_patch_denied '        op: add
        jsonPath: "..routes[?(@.name=~\"^httproute/edge/t3\")]"
        path: typed_per_filter_config/envoy.filters.http.local_ratelimit
        value:
          "@type": type.googleapis.com/envoy.extensions.filters.http.local_ratelimit.v3.LocalRateLimit
          stat_prefix: probe
          request_headers_to_add_when_not_enforced:
            - header: {key: authorization, value: Bearer probe}'
# The allowed substring inside a jsonPath filter literal.
expect_patch_denied "        op: add
        jsonPath: \"..routes[?(@.name==\\\"typed_per_filter_config['envoy.filters.http.local_ratelimit']\\\")]\"
        path: actions/-
        value: {}"
# The Scotland selector with another value.
expect_patch_denied '        op: add
        jsonPath: "..routes[?(@.name=~\"^httproute/edge/scotland-connector/\")]"
        path: typed_per_filter_config/envoy.filters.http.local_ratelimit/max_dynamic_descriptors
        value: 0'
# An allowed patch under another name: only the one named policy may exist,
# so a second policy cannot append copies of the Scotland patches.
expect_patch_denied '        op: add
        jsonPath: "..routes[?(@.name=~\"^httproute/edge/scotland-connector/\")]"
        path: typed_per_filter_config/envoy.filters.http.local_ratelimit/max_dynamic_descriptors
        value: 10000' second-patch-policy
# Once the policy denies (above), the real Scotland patch must still pass.
kubectl -n edge create --dry-run=server \
	-f "$projects/scotland-connector/factory/resources/rate-limit-patch.yaml"
