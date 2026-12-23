#!/usr/bin/env bash
set -euo pipefail

helm=${HELM_BIN:-helm}
chart=$(dirname "${CHART_YAML:-$0}")
"$helm" lint "$chart"

check_manifest() {
	local manifest=$1 required
	for required in 'runAsNonRoot: true' 'runAsUser: 65532' 'readOnlyRootFilesystem: true' \
		'ERL_CRASH_DUMP_BYTES' 'publishNotReadyAddresses: true' 'clusterIP: None' \
		'kind: PodDisruptionBudget' 'kind: NetworkPolicy' 'path: /readyz' 'path: /healthz' \
		'-proto_dist inet_tls' 'net_ticktime 10' 'DistTls.ssl_dist_opts' '-ssl_dist_optfile /tmp/ssl_dist.conf'; do
		if ! grep -Fq -- "$required" <<<"$manifest"; then
			echo "Missing $required" >&2
			exit 1
		fi
	done
	local cluster_suffix='.svc.''cluster.local'
	if grep -F "$cluster_suffix" <<<"$manifest"; then
		echo 'Use cluster-relative service names.' >&2
		exit 1
	fi
}

defaults=$("$helm" template test "$chart")
check_manifest "$defaults"
[[ $defaults == *'terminationGracePeriodSeconds: 60'* && $defaults == *'preStop:'* ]]
[[ $defaults == *'command: ["/opt/session_mesh/bin/session_mesh", "stop"]'* ]]
[[ $defaults != *'MESH_REPLY_KEYS_FILE'* && $defaults != *'name: reply-keys'* ]]
grep -A3 'name: MESH_HOLDER_ID' <<<"$defaults" | grep -F 'fieldPath: metadata.name' >/dev/null
[[ $defaults != *'kind: ServiceMonitor'* ]]
[[ $defaults != *outbox* && $defaults == *'endpoint: null'* ]]
[[ $(grep -Ec 'image: "ghcr\.io/jomcgi-org/ate-mesh:[^"]+"' <<<"$defaults") == 2 ]]

monitor=$("$helm" template test "$chart" --set metrics.serviceMonitor.enabled=true \
	--show-only templates/servicemonitor.yaml)
[[ $monitor == *'apiVersion: monitoring.coreos.com/v1'* && $monitor == *'kind: ServiceMonitor'* ]]
[[ $monitor == *'port: http'* && $monitor == *'path: "/metrics"'* ]]
if [[ -n ${YQ_BIN:-} ]]; then
	"$YQ_BIN" -e '
		.spec.selector.matchLabels."app.kubernetes.io/name" == "session-mesh" and
		.spec.selector.matchLabels."app.kubernetes.io/instance" == "test" and
		.spec.endpoints[0].port == "http" and .spec.endpoints[0].path == "/metrics" and
		.spec.endpoints[0].interval == "30s" and .spec.endpoints[0].scrapeTimeout == "10s"
	' <<<"$monitor" >/dev/null
fi

# The init container and the broker must use the same built image.
digest=$(printf 'sha256:%064d' 0)
pinned=$("$helm" template test "$chart" --set-string "image.digest=$digest" --set image.repository=example.org/mesh)
[[ $(grep -Fc "image: \"example.org/mesh@$digest\"" <<<"$pinned") == 2 ]]

# Scaling down alone must remove the budget, even with the default PDB settings.
zero=$("$helm" template test "$chart" --set replicaCount=0)
[[ $zero == *'replicas: 0'* && $zero != *'kind: PodDisruptionBudget'* ]]

# Bazel supplies the homelab Application. Standalone users only need Helm.
if [[ -n ${APPLICATION_YAML:-} ]]; then
	staged=$("$YQ_BIN" -e '.spec.source.helm.valuesObject' "$APPLICATION_YAML" |
		"$helm" template session-mesh "$chart" --namespace session-mesh -f - --set-string "image.digest=$digest")
	[[ $staged == *'replicas: 0'* && $staged == *'ingress: []'* ]]
	[[ $staged != *'kind: ServiceMonitor'* ]]
	[[ $staged != *'kind: PodDisruptionBudget'* && $staged != *mesh-dist-tls* && $staged != *inet_tls* ]]
	"$YQ_BIN" -e 'select(.kind == "ConfigMap") | .data."mesh.yaml" | from_yaml | .wedges.ingress.enabled == false' \
		<<<"$staged" >/dev/null
	if grep -Eq '^kind: (Ingress|Gateway|HTTPRoute|GRPCRoute)$|^  (type: (NodePort|LoadBalancer)|externalIPs:)' <<<"$staged"; then
		echo 'The staged release must stay internal.' >&2
		exit 1
	fi
fi

full=$("$helm" template test "$chart" --set wedges.ingress.enabled=true \
	--set wedges.ingress.authHost=login.example.org --set wedges.ingress.proxyPort=4111 \
	--set replyKeys.secretName=regional-keys --set replyKeys.secretKey=current.json \
	--set extensions.rateLease.enabled=true --set extensions.acp.enabled=true \
	--set extensions.room.enabled=true --set extensions.servicePool.enabled=true \
	--set extensions.meter.enabled=true)
check_manifest "$full"
[[ $full == *'auth_host: "login.example.org"'* && $full == *'proxy_port: 4111'* ]]
[[ $full == *'MESH_REPLY_KEYS_FILE'* && $full == *'value: /etc/mesh/reply/keys.json'* ]]
[[ $full == *'mountPath: /etc/mesh/reply, readOnly: true'* && $full == *'secretName: "regional-keys"'* ]]
[[ $full == *'key: "current.json"'* && $full == *'path: keys.json'* ]]
[[ $full == *volumeClaimTemplates:* && $full == *MESH_METER_DATA_DIR* ]]
[[ $(grep -c '^ *enabled: true$' <<<"$full") == 7 ]]

local_dev=$("$helm" template test "$chart" --set cluster.distributionTls.enabled=false \
	--set extensions.meter.enabled=true --set extensions.meter.outbox.persistent=false)
[[ $local_dev == *'name: outbox'* && $local_dev != *volumeClaimTemplates:* && $local_dev != *inet_tls* ]]
