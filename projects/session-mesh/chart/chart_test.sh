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

expect_failure() {
	local message=$1 output
	shift
	if output=$("$helm" template test "$chart" "$@" 2>&1) || [[ $output != *"$message"* ]]; then
		echo "Expected Helm to reject $* with '$message', got: $output" >&2
		exit 1
	fi
}

defaults=$("$helm" template test "$chart")
check_manifest "$defaults"
[[ $defaults == *'terminationGracePeriodSeconds: 60'* && $defaults == *'preStop:'* ]]
[[ $defaults == *'exec /opt/session_mesh/bin/session_mesh stop'* ]]
[[ $defaults == *'ERL_FLAGS="-proto_dist inet_tls -ssl_dist_optfile /tmp/ssl_dist.conf -epmd_port 4369"'* ]]
[[ $defaults == *'MESH_REPLY_KEYS_FILE'* && $defaults == *'secretName: "mesh-reply-keys"'* ]]
[[ $defaults == *'key: "keys.json"'* && $defaults == *'mountPath: /etc/mesh/reply, readOnly: true'* ]]
grep -A4 'name: RELEASE_COOKIE' <<<"$defaults" | grep -F 'name: "mesh-dist-tls"' >/dev/null
grep -A4 'name: RELEASE_COOKIE' <<<"$defaults" | grep -F 'key: "cookie"' >/dev/null
[[ $defaults != *'imagePullSecrets:'* ]]
[[ $defaults != *'_AUTH_TOKEN'* && $defaults != *'_TLS_CA_FILE'* ]]

split_cookie=$("$helm" template test "$chart" --show-only templates/statefulset.yaml \
	--set cluster.distributionTls.cookieSecretName=mesh-dist-cookie \
	--set cluster.distributionTls.cookieSecretKey=erlang-cookie \
	--set 'imagePullSecrets[0].name=registry-pull')
grep -A4 'name: RELEASE_COOKIE' <<<"$split_cookie" | grep -F 'name: "mesh-dist-cookie"' >/dev/null
grep -A4 'name: RELEASE_COOKIE' <<<"$split_cookie" | grep -F 'key: "erlang-cookie"' >/dev/null
grep -A2 'imagePullSecrets:' <<<"$split_cookie" | grep -F 'name: registry-pull' >/dev/null
expect_failure 'replyKeys.secretName is required' --set-string replyKeys.secretName=
grep -A3 'name: MESH_HOLDER_ID' <<<"$defaults" | grep -F 'fieldPath: metadata.name' >/dev/null
[[ $defaults != *'kind: ServiceMonitor'* ]]
[[ $defaults != *outbox* && $defaults == *'endpoint: null'* ]]
[[ $(grep -Ec 'image: "ghcr\.io/jomcgi-org/ate-mesh:[^"]+"' <<<"$defaults") == 2 ]]

# HTTP clients must never gain access to the BEAM ports.
policy=$("$helm" template test "$chart" --show-only templates/networkpolicy.yaml)
[[ $policy == *'session-mesh.io/client: "true"'* ]]
custom=$("$helm" template test "$chart" --show-only templates/networkpolicy.yaml \
	--set-string 'networkPolicy.httpClientSelector.matchLabels.session-mesh\.io/client=trusted')
[[ $custom == *'session-mesh.io/client: trusted'* ]]
if [[ -n ${YQ_BIN:-} ]]; then
	"$YQ_BIN" -e '
		(.spec.ingress | length) == 2 and
		(.spec.ingress[0].from | length) == 2 and
		.spec.ingress[0].from[0].podSelector.matchLabels."app.kubernetes.io/instance" == "test" and
		.spec.ingress[0].from[1].podSelector.matchLabels."session-mesh.io/client" == "true" and
		(.spec.ingress[0].ports | length) == 1 and .spec.ingress[0].ports[0].port == "http" and
		(.spec.ingress[1].from | length) == 1 and
		.spec.ingress[1].from[0].podSelector.matchLabels."app.kubernetes.io/name" == "session-mesh" and
		.spec.ingress[1].from[0].podSelector.matchLabels."app.kubernetes.io/instance" == "test" and
		(.spec.ingress[1].ports | length) == 2 and .spec.ingress[1].ports[0].port == "epmd" and .spec.ingress[1].ports[1].port == "distribution"
	' <<<"$policy" >/dev/null
fi

rds_error='requires both wedges.ingress.experimentalRds and wedges.ingress.localDevOnly'
expect_failure "$rds_error" --set wedges.ingress.mode=rds
expect_failure "$rds_error" --set wedges.ingress.mode=rds --set wedges.ingress.experimentalRds=true
expect_failure "$rds_error" --set wedges.ingress.mode=rds --set wedges.ingress.localDevOnly=true
rds=$("$helm" template test "$chart" --show-only templates/configmap.yaml \
	--set wedges.ingress.enabled=true --set wedges.ingress.mode=rds --set wedges.ingress.experimentalRds=true \
	--set wedges.ingress.localDevOnly=true --set wedges.ingress.sandboxDomain=apps.localhost)
[[ $rds == *'mode: "rds"'* && $rds == *'experimental_rds: true'* && $rds == *'local_dev_only: true'* ]]

expect_failure 'adapters.runtime.tlsSecretName is required' --set adapters.runtime.tlsMtls=true
adapters=$("$helm" template test "$chart" --show-only templates/statefulset.yaml \
	--set adapters.runtime.authSecretName=runtime-auth --set adapters.runtime.authSecretKey=bearer \
	--set adapters.runtime.tlsSecretName=runtime-certs --set adapters.runtime.tlsMtls=true \
	--set adapters.provisioner.authSecretName=provisioner-auth --set adapters.provisioner.tlsSecretName=provisioner-certs \
	--set adapters.meter.authSecretName=meter-auth --set adapters.meter.tlsSecretName=meter-certs)
for name in runtime provisioner meter; do
	prefix="MESH_$(tr '[:lower:]' '[:upper:]' <<<"$name")"
	path="/etc/mesh/adapters/$name-tls"
	grep -A4 "name: ${prefix}_AUTH_TOKEN" <<<"$adapters" | grep -F "name: \"$name-auth\"" >/dev/null
	grep -A1 "name: ${prefix}_TLS_CA_FILE" <<<"$adapters" | grep -F "value: $path/ca.crt" >/dev/null
	[[ $adapters == *"name: $name-tls, mountPath: $path, readOnly: true"* ]]
	grep -A2 "name: $name-tls$" <<<"$adapters" | grep -F "secretName: \"$name-certs\"" >/dev/null
done
grep -A4 'name: MESH_RUNTIME_AUTH_TOKEN' <<<"$adapters" | grep -F 'key: "bearer"' >/dev/null
[[ $(grep -Fc 'key: "token"' <<<"$adapters") == 2 ]]
[[ $(grep -Fc 'key: ca.crt, path: ca.crt' <<<"$adapters") == 3 ]]
[[ $(grep -Fc 'key: tls.crt, path: tls.crt' <<<"$adapters") == 1 ]]
[[ $(grep -Fc 'key: tls.key, path: tls.key' <<<"$adapters") == 1 ]]
[[ $(grep -Fc '_TLS_CERT_FILE' <<<"$adapters") == 1 && $(grep -Fc '_TLS_KEY_FILE' <<<"$adapters") == 1 ]]
grep -A1 'name: MESH_RUNTIME_TLS_CERT_FILE' <<<"$adapters" | grep -F 'value: /etc/mesh/adapters/runtime-tls/tls.crt' >/dev/null
grep -A1 'name: MESH_RUNTIME_TLS_KEY_FILE' <<<"$adapters" | grep -F 'value: /etc/mesh/adapters/runtime-tls/tls.key' >/dev/null

holders=$("$helm" template test "$chart" --show-only templates/statefulset.yaml \
	--set extensions.meter.enabled=true --set adapters.meter.projectedTokenAudience=session-mesh-meter \
	--set adapters.meter.authSecretName=unused-shared --set adapters.meter.tlsSecretName=meter-certs \
	--set chargeKeys.secretName=mesh-charge-keys)
grep -A3 'name: MESH_HOLDER_ID' <<<"$holders" | grep -F 'fieldPath: metadata.name' >/dev/null
grep -A1 'name: MESH_METER_AUTH_TOKEN_FILE' <<<"$holders" | grep -F 'value: /var/run/secrets/mesh-meter/token' >/dev/null
grep -A1 'name: MESH_CHARGE_KEYS_FILE' <<<"$holders" | grep -F 'value: /etc/mesh/charge/keys.json' >/dev/null
[[ $holders == *'name: charge-keys, mountPath: /etc/mesh/charge, readOnly: true'* ]]
grep -A2 'name: charge-keys$' <<<"$holders" | grep -F 'secretName: "mesh-charge-keys"' >/dev/null
[[ $defaults != *'MESH_CHARGE_KEYS_FILE'* && $defaults != *'name: charge-keys'* ]]
[[ $holders == *'name: meter-token, mountPath: /var/run/secrets/mesh-meter, readOnly: true'* ]]
grep -A6 'name: meter-token$' <<<"$holders" | grep -F 'audience: "session-mesh-meter"' >/dev/null
[[ $holders == *'MESH_METER_TLS_CA_FILE'* && $holders != *'unused-shared'* ]]
[[ $holders != *'meter-auth'* && $defaults != *'meter-token'* ]]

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

# Zero replicas need neither a budget nor a shared key.
zero=$("$helm" template test "$chart" --set replicaCount=0 --set-string replyKeys.secretName=)
[[ $zero == *'replicas: 0'* && $zero != *'kind: PodDisruptionBudget'* ]]
[[ $zero != *'MESH_REPLY_KEYS_FILE'* && $zero != *'name: reply-keys'* ]]

# Bazel supplies the cluster Application. Standalone users only need Helm.
if [[ -n ${APPLICATION_YAML:-} ]]; then
	rendered_app=$("$YQ_BIN" -e '(.spec.sources[0].helm.valuesObject // .spec.source.helm.valuesObject)' "$APPLICATION_YAML" |
		"$helm" template session-mesh "$chart" --namespace session-mesh -f - --set-string "image.digest=$digest")
	[[ $rendered_app != *'kind: ServiceMonitor'* ]]
	"$YQ_BIN" -e 'select(.kind == "ConfigMap") | .data."mesh.yaml" | from_yaml | (
		.wedges.ingress.enabled == false and
		.extensions.meter.enabled == false
	)' \
		<<<"$rendered_app" >/dev/null
	if grep -Eq '^kind: (Ingress|Gateway|HTTPRoute|GRPCRoute)$|^  (type: (NodePort|LoadBalancer)|externalIPs:)' <<<"$rendered_app"; then
		echo 'The deployed release must stay internal.' >&2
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
	--set-string replyKeys.secretName= --set extensions.meter.enabled=true --set extensions.meter.outbox.persistent=false)
[[ $local_dev == *'name: outbox'* && $local_dev != *volumeClaimTemplates:* && $local_dev != *inet_tls* ]]
[[ $local_dev != *'MESH_REPLY_KEYS_FILE'* && $local_dev != *'name: reply-keys'* ]]
