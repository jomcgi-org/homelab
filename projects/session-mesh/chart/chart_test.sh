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
wake=$("$helm" template test "$chart" --set wakeZones.worker.wakesPerHour=2 --set wakeZones.worker.parkedTtlS=3600)
[[ $wake == *'wakes_per_hour: 2'* && $wake == *'parked_ttl_s: 3600'* ]]
[[ $defaults == *'max_message_hops: 4'* && $defaults == *'wakes_per_hour: 6'* ]]
[[ $defaults != *'kind: Secret'* && $defaults != *'cert-manager.io/'* ]]
[[ $defaults == *'secretName: "mesh-dist-tls"'* ]]
[[ $defaults == *'      wake_timeout_ms: 15000'* && $defaults == *'      cold_wake_timeout_ms: 90000'* ]]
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

# A single replica can start with no cluster credentials.
single=$("$helm" template test "$chart" --set replicaCount=1)
[[ $single == *'replicas: 1'* && $single == *'kill -TERM 1'* ]]
grep -A1 'name: RELEASE_DISTRIBUTION' <<<"$single" | grep -F 'value: none' >/dev/null
for absent in 'initContainers:' 'name: tls' 'secretName:' 'secretKeyRef:' 'name: reply-keys' \
	'MESH_REPLY_KEYS_FILE' 'RELEASE_COOKIE' 'RELEASE_NODE' 'ERL_EPMD' 'inet_tls' \
	'epmd' 'name: distribution' 'port: distribution' 'kind: PodDisruptionBudget'; do
	[[ $single != *"$absent"* ]]
done
single_key=$("$helm" template test "$chart" --set replicaCount=1 --set replyKeys.secretName=single-keys)
[[ $single_key == *'secretName: "single-keys"'* && $single_key != *'RELEASE_COOKIE'* ]]
forced=$("$helm" template test "$chart" --set replicaCount=1 --set cluster.distributionTls.enabled=true)
[[ $forced == *'RELEASE_COOKIE'* && $forced == *'MESH_REPLY_KEYS_FILE'* && $forced != *'kind: PodDisruptionBudget'* ]]
expect_failure 'must be auto, true or false' --set cluster.distributionTls.enabled=invalid

auto=cluster.distributionTls.autoProvision
ha=$("$helm" template test "$chart" --set "$auto.enabled=true" \
	--set cluster.dataRegion=north --set cluster.distributionTls.trustDomain=example.org \
	--set cluster.distributionTls.secretName=regional-tls)
check_manifest "$ha"
[[ $(grep -c '^kind: Issuer$' <<<"$ha") == 2 && $(grep -c '^kind: Certificate$' <<<"$ha") == 2 ]]
[[ $ha == *'selfSigned: {}'* && $ha == *'isCA: true'* && $ha == *'usages: ["server auth", "client auth"]'* ]]
[[ $(grep -Fc 'secretName: "regional-tls"' <<<"$ha") == 2 ]]
[[ $(grep -Fc 'name: test-session-mesh-bootstrap' <<<"$ha") == 2 ]]
[[ $(grep -Fc 'secretName: test-session-mesh-dist-ca' <<<"$ha") == 2 ]]
[[ $ha == *'"spiffe://example.org/region/north/node"'* ]]
[[ $(grep -c '^kind: Secret$' <<<"$ha") == 1 && $ha == *'helm.sh/resource-policy: keep'* ]]
[[ $(grep -Fc 'name: "test-session-mesh-dist-cookie"' <<<"$ha") == 2 ]]
grep -Eq '^  "cookie": "[A-Za-z0-9+/]{86}=="$' <<<"$ha"
cert_only=$("$helm" template test "$chart" --set "$auto.certManager.enabled=true" \
	--set cluster.distributionTls.cookieSecretName=external-cookie)
[[ $cert_only == *'kind: Certificate'* && $cert_only != *'kind: Secret'* ]]
grep -A4 'name: RELEASE_COOKIE' <<<"$cert_only" | grep -F 'name: "external-cookie"' >/dev/null
cookie_only=$("$helm" template test "$chart" --set "$auto.cookie.enabled=true" \
	--set cluster.distributionTls.cookieSecretName=shared-cookie --set cluster.distributionTls.cookieSecretKey=session)
[[ $cookie_only != *'cert-manager.io/'* && $cookie_only == *'kind: Secret'* ]]
[[ $(grep -Fc 'name: "shared-cookie"' <<<"$cookie_only") == 2 ]]
[[ $cookie_only == *'key: "session"'* && $cookie_only == *'  "session": '* ]]
expect_failure 'distribution CA needs a dedicated Secret' --set "$auto.enabled=true" \
	--set cluster.distributionTls.secretName=test-session-mesh-dist-ca
expect_failure 'requires separate cookie and TLS Secrets' --set "$auto.enabled=true" \
	--set cluster.distributionTls.cookieSecretName=mesh-dist-tls
[[ $("$helm" template test "$chart" --set "$auto.enabled=true" --set replicaCount=1) == "$single" ]]

for frontend in acp room; do
	flag="extensions.$frontend"
	expect_failure "$flag.allowNonHaMultiReplica=true" --set "$flag.enabled=true"
	"$helm" template test "$chart" --set "$flag.enabled=true" --set replicaCount=1 >/dev/null
	"$helm" template test "$chart" --set "$flag.enabled=true" --set "$flag.allowNonHaMultiReplica=true" >/dev/null
done
expect_failure 'extensions.room.allowNonHaMultiReplica=true' --set extensions.acp.enabled=true \
	--set extensions.acp.allowNonHaMultiReplica=true --set extensions.room.enabled=true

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

expect_failure 'wedges.ingress.mode must be ext_authz' --set wedges.ingress.mode=unknown
[[ $defaults == *'mode: "ext_authz"'* ]]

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

# An older image rejects unknown keys, so an empty list must not render.
[[ $defaults != *charge_token_mint_zones* ]]
mint=$("$helm" template test "$chart" --show-only templates/configmap.yaml \
	--set extensions.meter.enabled=true --set 'extensions.meter.chargeTokenMintZones={broker_a,broker_b}')
[[ $mint == *'        charge_token_mint_zones: ["broker_a","broker_b"]'* ]]
[[ $defaults != *charge_handle_admit_zones* && $mint != *charge_handle_admit_zones* ]]
handles=$("$helm" template test "$chart" --show-only templates/configmap.yaml \
	--set extensions.meter.enabled=true --set 'extensions.meter.chargeHandleAdmitZones={edge_a,edge_b}')
[[ $handles == *'        charge_handle_admit_zones: ["edge_a","edge_b"]'* && $handles != *charge_token_mint_zones* ]]

[[ $defaults != *launch_zones* && $mint != *launch_zones* ]]
launch=$("$helm" template test "$chart" --show-only templates/configmap.yaml \
	--set wedges.ingress.enabled=true --set 'wedges.ingress.launchZones={apps_a,apps_b}')
[[ $(grep -Fxc '        launch_zones: ["apps_a","apps_b"]' <<<"$launch") == 1 ]]

# An older image refuses these keys, so the defaults must not render them.
[[ $defaults != *route_id_format* && $defaults != *named_routes* ]]
[[ $launch != *route_id_format* && $launch != *named_routes* ]]
empty=$("$helm" template test "$chart" --show-only templates/configmap.yaml \
	--set wedges.ingress.routeIdFormat= --set wedges.ingress.namedRoutes=null)
[[ $empty != *route_id_format* && $empty != *named_routes* ]]
route_postgres=(--set adapters.routeStore.backend=postgres --set adapters.routeStore.dsnSecretName=route-db)
named=$("$helm" template test "$chart" --show-only templates/configmap.yaml "${route_postgres[@]}" \
	--set wedges.ingress.enabled=true --set wedges.ingress.routeIdFormat=words \
	--set wedges.ingress.namedRoutes.enabled=true \
	--set 'wedges.ingress.namedRoutes.claimZones={apps_a,apps_b}' \
	--set 'wedges.ingress.namedRoutes.reservedAliases={billing-ui}')
[[ $(grep -Fxc '        route_id_format: "words"' <<<"$named") == 1 ]]
[[ $named == *$'        named_routes:\n          enabled: true\n          claim_zones: ["apps_a","apps_b"]\n          reserved_aliases: ["billing-ui"]\n'* ]]
unclaimed=$("$helm" template test "$chart" --show-only templates/configmap.yaml "${route_postgres[@]}" \
	--set wedges.ingress.enabled=true --set wedges.ingress.namedRoutes.enabled=true)
[[ $unclaimed == *$'        named_routes:\n          enabled: true\n'* ]]
[[ $unclaimed != *claim_zones* && $unclaimed != *reserved_aliases* && $unclaimed != *route_id_format* ]]
expect_failure 'wedges.ingress.routeIdFormat must be hex or words' \
	--set wedges.ingress.routeIdFormat=uuid
expect_failure 'claimZones and reservedAliases require namedRoutes.enabled' \
	--set 'wedges.ingress.namedRoutes.claimZones={apps_a}'
expect_failure 'claimZones and reservedAliases require namedRoutes.enabled' \
	--set 'wedges.ingress.namedRoutes.reservedAliases={billing-ui}'

# An older image refuses this key too.
[[ $defaults != *app_routes* && $named != *app_routes* ]]
no_apps=$("$helm" template test "$chart" --show-only templates/configmap.yaml \
	--set wedges.ingress.appRoutes=null)
[[ $no_apps != *app_routes* ]]
app_routes=("${route_postgres[@]}" --set wedges.ingress.enabled=true --set wedges.ingress.routeIdFormat=words
	--set adapters.provisioner.endpoint=provisioner:50051)
apps=$("$helm" template test "$chart" --show-only templates/configmap.yaml "${app_routes[@]}" \
	--set wedges.ingress.appRoutes.enabled=true \
	--set 'wedges.ingress.appRoutes.managedZones.bridge={apps_a,apps_b}')
[[ $apps == *$'        app_routes:\n          enabled: true\n          managed_zones: {"bridge":["apps_a","apps_b"]}\n'* ]]
unmanaged=$("$helm" template test "$chart" --show-only templates/configmap.yaml "${app_routes[@]}" \
	--set wedges.ingress.appRoutes.enabled=true)
[[ $unmanaged == *$'        app_routes:\n          enabled: true\n'* && $unmanaged != *managed_zones* ]]
expect_failure 'wedges.ingress.appRoutes.enabled must be a boolean' \
	"${app_routes[@]}" --set-string wedges.ingress.appRoutes.enabled=false
expect_failure 'appRoutes.managedZones requires appRoutes.enabled' \
	"${app_routes[@]}" --set 'wedges.ingress.appRoutes.managedZones.bridge={apps_a}'
expect_failure 'appRoutes.enabled requires wedges.ingress.routeIdFormat=words' \
	"${app_routes[@]}" --set wedges.ingress.routeIdFormat=hex --set wedges.ingress.appRoutes.enabled=true
expect_failure 'appRoutes.enabled requires adapters.provisioner.endpoint' \
	"${app_routes[@]}" --set adapters.provisioner.endpoint= --set wedges.ingress.appRoutes.enabled=true
expect_failure 'must map each caller zone to a list of zones' \
	"${app_routes[@]}" --set wedges.ingress.appRoutes.enabled=true \
	--set wedges.ingress.appRoutes.managedZones.bridge=apps_a
expect_failure 'managedZones must not contain human_operator' \
	"${app_routes[@]}" --set wedges.ingress.appRoutes.enabled=true \
	--set 'wedges.ingress.appRoutes.managedZones.bridge={apps_a,human_operator}'

# A quoted "false" must not enable the aliases.
expect_failure 'wedges.ingress.namedRoutes.enabled must be a boolean' \
	--set-string wedges.ingress.namedRoutes.enabled=false
expect_failure 'wedges.ingress.namedRoutes.enabled must be a boolean' \
	"${route_postgres[@]}" --set-string wedges.ingress.namedRoutes.enabled=true

# Word IDs and aliases need a store that decides between replicas and survives a restart.
[[ $defaults != *route_store* && $defaults != *routeStore* && $defaults != *MESH_ROUTE_STORE* ]]
[[ $named == *$'      route_store:\n        backend: "postgres"\n        dsn_env: "MESH_ROUTE_STORE_DSN"\n    limits:'* ]]
one=(--set replicaCount=1 --set podDisruptionBudget.enabled=false)
for feature in wedges.ingress.routeIdFormat=words wedges.ingress.namedRoutes.enabled=true; do
	for backend in runtime_derived disk; do
		expect_failure 'need adapters.routeStore.backend=postgres' \
			--set "$feature" --set adapters.routeStore.backend="$backend"
		expect_failure 'need adapters.routeStore.backend=postgres' --set wedges.ingress.localDevOnly=true \
			--set "$feature" --set adapters.routeStore.backend="$backend"
		# One replica with distribution can meet a peer.
		expect_failure 'need adapters.routeStore.backend=postgres' "${one[@]}" \
			--set cluster.distributionTls.enabled=true \
			--set "$feature" --set adapters.routeStore.backend="$backend"
	done
	expect_failure 'need adapters.routeStore.backend=disk or postgres' "${one[@]}" --set "$feature"
	expect_failure 'need adapters.routeStore.backend=disk or postgres' "${one[@]}" --set "$feature" \
		--set-string wedges.ingress.localDevOnly=false
	"$helm" template test "$chart" "${one[@]}" --set "$feature" --set wedges.ingress.localDevOnly=true >/dev/null
	"$helm" template test "$chart" "${one[@]}" --set "$feature" "${route_postgres[@]}" >/dev/null
	"$helm" template test "$chart" --set "$feature" "${route_postgres[@]}" >/dev/null
	route_disk=$("$helm" template test "$chart" "${one[@]}" --set "$feature" \
		--set adapters.routeStore.backend=disk --set adapters.routeStore.disk.size=2Gi)
	[[ $route_disk == *$'      route_store:\n        backend: "disk"\n        data_dir: "/var/lib/mesh/routes"\n'* ]]
	[[ $route_disk == *'{ name: routes, mountPath: /var/lib/mesh/routes }'* ]]
	[[ $route_disk == *$'  volumeClaimTemplates:\n    - metadata:\n        name: routes\n'*'storage: "2Gi"'* ]]
	[[ $route_disk != *MESH_ROUTE_STORE_DSN* && $route_disk != *'name: outbox'* ]]
done
expect_failure 'adapters.routeStore.backend must be runtime_derived, disk or postgres' \
	--set adapters.routeStore.backend=memory
expect_failure 'adapters.routeStore.dsnSecretName is required' --set adapters.routeStore.backend=postgres
route_db=$("$helm" template test "$chart" "${route_postgres[@]}" --set adapters.routeStore.dsnSecretKey=url \
	--show-only templates/statefulset.yaml)
grep -A4 'name: MESH_ROUTE_STORE_DSN' <<<"$route_db" | grep -F 'name: "route-db"' >/dev/null
grep -A4 'name: MESH_ROUTE_STORE_DSN' <<<"$route_db" | grep -F 'key: "url"' >/dev/null
[[ $route_db != *volumeClaimTemplates:* && $route_db != *routeStore* && $route_db != *ROUTESTORE* ]]

# The defaults keep the mailboxes in memory and name no store.
[[ $defaults != *mailbox_store* && $defaults != *mailboxStore* && $defaults != *MAILBOX* ]]
mailbox_postgres=(
	--set replyKeys.secretName=reply-keys --set adapters.mailboxStore.backend=postgres
	--set adapters.mailboxStore.dsnSecretName=mailbox-db
)
for backend in jetstream disk; do
	expect_failure 'adapters.mailboxStore.backend must be memory or postgres' \
		--set adapters.mailboxStore.backend="$backend"
done
expect_failure 'adapters.mailboxStore.dsnSecretName is required' \
	--set replyKeys.secretName=reply-keys --set adapters.mailboxStore.backend=postgres
expect_failure 'replyKeys.secretName is required when adapters.mailboxStore.backend is postgres' \
	"${mailbox_postgres[@]}" "${one[@]}" --set replyKeys.secretName=
mailbox_db=$("$helm" template test "$chart" "${mailbox_postgres[@]}" --set adapters.mailboxStore.dsnSecretKey=url)
[[ $mailbox_db == *$'      mailbox_store:\n        backend: "postgres"\n        dsn_env: "MESH_MAILBOX_STORE_DSN"\n    limits:'* ]]
grep -A4 'name: MESH_MAILBOX_STORE_DSN' <<<"$mailbox_db" | grep -F 'name: "mailbox-db"' >/dev/null
grep -A4 'name: MESH_MAILBOX_STORE_DSN' <<<"$mailbox_db" | grep -F 'key: "url"' >/dev/null
[[ $mailbox_db != *mailboxStore* && $mailbox_db != *MAILBOXSTORE* && $mailbox_db != *route_store* ]]
# The two stores have separate connection strings.
stores=$("$helm" template test "$chart" "${route_postgres[@]}" "${mailbox_postgres[@]}")
[[ $stores == *$'      route_store:\n'*$'      mailbox_store:\n'* ]]
grep -A4 'name: MESH_ROUTE_STORE_DSN' <<<"$stores" | grep -F 'name: "route-db"' >/dev/null
grep -A4 'name: MESH_MAILBOX_STORE_DSN' <<<"$stores" | grep -F 'name: "mailbox-db"' >/dev/null

both=$("$helm" template test "$chart" --show-only templates/statefulset.yaml \
	--set extensions.meter.enabled=true --set adapters.routeStore.backend=disk)
[[ $both == *'name: outbox'*'storage: "1Gi"'*'name: routes'*'storage: "1Gi"'* ]]
[[ $(grep -c 'volumeClaimTemplates:' <<<"$both") == 1 ]]

[[ $defaults != *caller_cache_ttl_ms* && $defaults != *endpoint_stale_while_revalidate_ms* ]]
cached=$("$helm" template test "$chart" --show-only templates/configmap.yaml \
	--set wedges.ingress.enabled=true --set wedges.ingress.callerCacheTtlMs=5000 \
	--set wedges.ingress.endpointStaleWhileRevalidateMs=23000)
[[ $(grep -Fxc '        caller_cache_ttl_ms: 5000' <<<"$cached") == 1 ]]
[[ $(grep -Fxc '        endpoint_stale_while_revalidate_ms: 23000' <<<"$cached") == 1 ]]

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
	[[ $rendered_app != *'kind: Secret'* && $rendered_app != *'cert-manager.io/'* ]]
	[[ $rendered_app == *'caller_cache_ttl_ms: 5000'* && $rendered_app == *'endpoint_stale_while_revalidate_ms: 23000'* ]]
	[[ $rendered_app == *'replicas: 3'* && $rendered_app == *'mode: "ext_authz"'* ]]
	[[ $rendered_app == *'secretName: "mesh-dist-tls"'* && $rendered_app == *'secretName: "mesh-reply-keys"'* ]]
	grep -A4 'name: RELEASE_COOKIE' <<<"$rendered_app" | grep -F 'name: "mesh-dist-cookie"' >/dev/null
	grep -A4 'name: MESH_ROUTE_STORE_DSN' <<<"$rendered_app" | grep -F 'name: "session-mesh-routes-db"' >/dev/null
	grep -A4 'name: MESH_MAILBOX_STORE_DSN' <<<"$rendered_app" | grep -F 'name: "session-mesh-mailboxes-db"' >/dev/null
	"$YQ_BIN" -e 'select(.kind == "ConfigMap") | .data."mesh.yaml" | from_yaml | (
		.wedges.ingress.enabled == true and
		.wedges.ingress.route_id_format == "words" and
		.wedges.ingress.named_routes.enabled == true and
		.adapters.route_store.backend == "postgres" and
		.adapters.route_store.dsn_env == "MESH_ROUTE_STORE_DSN" and
		.adapters.mailbox_store.backend == "postgres" and
		.adapters.mailbox_store.dsn_env == "MESH_MAILBOX_STORE_DSN" and
		.extensions.meter.enabled == true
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
	--set extensions.acp.allowNonHaMultiReplica=true --set extensions.room.allowNonHaMultiReplica=true \
	--set extensions.room.enabled=true --set extensions.servicePool.enabled=true \
	--set extensions.meter.enabled=true)
check_manifest "$full"
[[ $full == *'auth_host: "login.example.org"'* && $full == *'proxy_port: 4111'* ]]
[[ $full == *'MESH_REPLY_KEYS_FILE'* && $full == *'value: /etc/mesh/reply/keys.json'* ]]
[[ $full == *'mountPath: /etc/mesh/reply, readOnly: true'* && $full == *'secretName: "regional-keys"'* ]]
[[ $full == *'key: "current.json"'* && $full == *'path: keys.json'* ]]
[[ $full == *volumeClaimTemplates:* && $full == *MESH_METER_DATA_DIR* ]]
[[ $(grep -c '^ *enabled: true$' <<<"$full") == 7 ]]

# OIDC, its private CA and the Envoy sidecar are all off by default.
[[ $defaults == *'mesh_issuer: "mesh"'* && $defaults != *oidc* && $defaults != *MESH_OIDC* ]]
[[ $defaults != *clusterTrustBundle* && $defaults != *envoy* && $defaults != *'name: test-session-mesh-ingress'* ]]

oidc_values=(
	--set wedges.ingress.enabled=true --set wedges.ingress.meshIssuer=mesh-eu
	--set wedges.ingress.oidcAuthorizeUrl=https://idp.example.org/authorize
	--set wedges.ingress.oidcTokenUrl=https://idp.example.org/token
	--set wedges.ingress.oidcJwksUrl=https://idp.example.org/jwks
	--set wedges.ingress.oidcIssuer=https://idp.example.org/
	--set wedges.ingress.oidcClientId=mesh-client
)
oidc=$("$helm" template test "$chart" "${oidc_values[@]}" \
	--set wedges.ingress.oidcClientSecretName=oidc-client \
	--set wedges.ingress.oidcCaTrustBundleName=idp-ca)
for line in 'mesh_issuer: "mesh-eu"' \
	'oidc_authorize_url: "https://idp.example.org/authorize"' \
	'oidc_token_url: "https://idp.example.org/token"' \
	'oidc_jwks_url: "https://idp.example.org/jwks"' \
	'oidc_issuer: "https://idp.example.org/"' \
	'oidc_client_id: "mesh-client"' \
	'oidc_client_secret_env: "MESH_OIDC_CLIENT_SECRET"'; do
	[[ $(grep -Fc "        $line" <<<"$oidc") == 1 ]]
done
grep -A4 'name: MESH_OIDC_CLIENT_SECRET$' <<<"$oidc" | grep -F 'name: "oidc-client"' >/dev/null
grep -A4 'name: MESH_OIDC_CLIENT_SECRET$' <<<"$oidc" | grep -F 'key: "client-secret"' >/dev/null
grep -A1 'name: MESH_OIDC_CA_FILE' <<<"$oidc" | grep -F 'value: /etc/mesh/oidc-ca/ca.crt' >/dev/null
[[ $oidc == *'name: oidc-ca, mountPath: /etc/mesh/oidc-ca, readOnly: true'* ]]
grep -A5 'name: oidc-ca$' <<<"$oidc" | grep -A2 'clusterTrustBundle:' | grep -F 'name: "idp-ca"' >/dev/null
grep -A5 'name: oidc-ca$' <<<"$oidc" | grep -F 'path: ca.crt' >/dev/null
[[ $oidc != *envoy* ]]

# The configured variable name must reach both the config and the container.
oidc_env=$("$helm" template test "$chart" "${oidc_values[@]}" \
	--set wedges.ingress.oidcClientSecretEnv=IDP_SECRET --set wedges.ingress.oidcClientSecretName=oidc-client \
	--set wedges.ingress.oidcClientSecretKey=secret)
[[ $oidc_env == *'oidc_client_secret_env: "IDP_SECRET"'* && $oidc_env != *MESH_OIDC_CLIENT_SECRET* ]]
grep -A4 'name: IDP_SECRET$' <<<"$oidc_env" | grep -F 'key: "secret"' >/dev/null
expect_failure 'wedges.ingress.oidcTokenUrl is required when OIDC is configured' "${oidc_values[@]}" \
	--set-string wedges.ingress.oidcTokenUrl=

# An older image rejects unknown keys, so the upstream settings must not render by default.
[[ $defaults != *upstream_target_header* && $defaults != *upstream_tls* && $defaults != *upstream-c* ]]
[[ $defaults != *podCertificate* && $oidc != *upstream_t* && $oidc != *upstream-c* ]]
target=$("$helm" template test "$chart" --set wedges.ingress.enabled=true \
	--set wedges.ingress.upstreamTargetHeader=x-target-actor)
[[ $target == *'        upstream_target_header: "x-target-actor"'* && $target != *upstream_tls* ]]
[[ $target != *upstream-c* ]]

upstream_ca=(--set wedges.ingress.enabled=true --set wedges.ingress.upstreamTls.enabled=true)
upstream_signer=("${upstream_ca[@]}" --set wedges.ingress.upstreamTls.caTrustBundle.signerName=example.org/serving)
upstream=$("$helm" template test "$chart" "${upstream_signer[@]}" \
	--set wedges.ingress.upstreamTargetHeader=x-target-actor \
	--set wedges.ingress.upstreamTls.serverName=router.example.org \
	--set-string 'wedges.ingress.upstreamTls.caTrustBundle.labelSelector.matchLabels.example\.org/state=live' \
	--set wedges.ingress.upstreamTls.clientPodCertificate.enabled=true \
	--set wedges.ingress.upstreamTls.clientPodCertificate.signerName=example.org/identity)
upstream_secret=$("$helm" template test "$chart" "${upstream_ca[@]}" \
	--set wedges.ingress.upstreamTls.caSecretName=router-ca --set wedges.ingress.upstreamTls.caSecretKey=root.pem \
	--set wedges.ingress.upstreamTls.clientSecretName=router-client)
upstream_named=$("$helm" template test "$chart" "${upstream_ca[@]}" \
	--set wedges.ingress.upstreamTls.caTrustBundle.name=router-bundle)
upstream_all=$("$helm" template test "$chart" "${upstream_signer[@]}")
for line in 'upstream_target_header: "x-target-actor"' \
	'  ca_file: /var/run/mesh-upstream-ca/trust-bundle.pem' \
	'  cert_file: /var/run/mesh-upstream-cert/credential-bundle.pem' \
	'  server_name: "router.example.org"'; do
	[[ $(grep -Fxc "        $line" <<<"$upstream") == 1 ]]
done
[[ $upstream != *key_file* && $upstream_secret != *server_name* && $upstream_named != *cert_file* ]]
[[ $upstream_secret == *'ca_file: /var/run/mesh-upstream-ca/ca.crt'* ]]
[[ $upstream_secret == *'cert_file: /var/run/mesh-upstream-cert/tls.crt'* ]]
[[ $upstream_secret == *'key_file: /var/run/mesh-upstream-cert/tls.key'* ]]
[[ $upstream_named != *upstream-cert* && $upstream_secret != *trust-bundle* ]]
if [[ -n ${YQ_BIN:-} ]]; then
	"$YQ_BIN" -e 'select(.kind == "StatefulSet") | .spec.template.spec | (
		(.containers[0].volumeMounts[] | select(.name == "upstream-ca") |
			(.mountPath == "/var/run/mesh-upstream-ca" and .readOnly == true)) and
		(.containers[0].volumeMounts[] | select(.name == "upstream-cert") |
			(.mountPath == "/var/run/mesh-upstream-cert" and .readOnly == true)) and
		(.volumes[] | select(.name == "upstream-ca") | .projected.sources[0].clusterTrustBundle |
			(.signerName == "example.org/serving" and .path == "trust-bundle.pem" and
			.labelSelector.matchLabels."example.org/state" == "live" and (has("name") | not))) and
		(.volumes[] | select(.name == "upstream-cert") | .projected.sources[0].podCertificate |
			(.signerName == "example.org/identity" and .keyType == "ECDSAP384" and
			.credentialBundlePath == "credential-bundle.pem"))
	)' <<<"$upstream" >/dev/null
	"$YQ_BIN" -e 'select(.kind == "StatefulSet") | .spec.template.spec | (
		(.volumes[] | select(.name == "upstream-ca") | .secret |
			(.secretName == "router-ca" and .items[0].key == "root.pem" and .items[0].path == "ca.crt")) and
		(.volumes[] | select(.name == "upstream-cert") | .secret |
			(.secretName == "router-client" and (.items | length) == 2 and
			.items[0].path == "tls.crt" and .items[1].path == "tls.key"))
	)' <<<"$upstream_secret" >/dev/null
	"$YQ_BIN" -e 'select(.kind == "StatefulSet") | .spec.template.spec.volumes[] |
		select(.name == "upstream-ca") | .projected.sources[0].clusterTrustBundle |
		(.name == "router-bundle" and (has("signerName") | not) and (has("labelSelector") | not))
	' <<<"$upstream_named" >/dev/null
	"$YQ_BIN" -e 'select(.kind == "StatefulSet") | .spec.template.spec.volumes[] |
		select(.name == "upstream-ca") | .projected.sources[0].clusterTrustBundle |
		(has("labelSelector") and (.labelSelector | length) == 0)
	' <<<"$upstream_all" >/dev/null
fi
expect_failure 'upstreamTls.enabled requires wedges.ingress.enabled' \
	--set wedges.ingress.upstreamTls.enabled=true --set wedges.ingress.upstreamTls.caSecretName=router-ca
expect_failure 'needs exactly one of' "${upstream_ca[@]}"
expect_failure 'needs exactly one of' "${upstream_signer[@]}" --set wedges.ingress.upstreamTls.caSecretName=router-ca
expect_failure 'needs exactly one of' "${upstream_signer[@]}" \
	--set wedges.ingress.upstreamTls.caTrustBundle.name=router-bundle
expect_failure 'labelSelector requires signerName' "${upstream_ca[@]}" \
	--set wedges.ingress.upstreamTls.caTrustBundle.name=router-bundle \
	--set wedges.ingress.upstreamTls.caTrustBundle.labelSelector.matchLabels.state=live
expect_failure 'clientPodCertificate requires signerName' "${upstream_signer[@]}" \
	--set wedges.ingress.upstreamTls.clientPodCertificate.enabled=true
expect_failure 'accepts clientPodCertificate or clientSecretName, not both' "${upstream_signer[@]}" \
	--set wedges.ingress.upstreamTls.clientPodCertificate.enabled=true \
	--set wedges.ingress.upstreamTls.clientPodCertificate.signerName=example.org/identity \
	--set wedges.ingress.upstreamTls.clientSecretName=router-client

expect_failure 'wedges.ingress.envoySidecar.enabled requires wedges.ingress.enabled' \
	--set wedges.ingress.envoySidecar.enabled=true
sidecar=$("$helm" template test "$chart" --set wedges.ingress.enabled=true \
	--set wedges.ingress.envoySidecar.enabled=true --set wedges.ingress.envoySidecar.port=8181 \
	--set wedges.ingress.envoySidecar.adminPort=9902 --set wedges.ingress.envoySidecar.xffNumTrustedHops=2 \
	--set wedges.ingress.proxyPort=4111 --set service.port=4100 --set-string "image.digest=$digest")
check_manifest "$sidecar"
for line in 'Mesh.Ingress.EnvoyBootstrap.yaml(' 'bind_address: "0.0.0.0",' 'port: 8181,' \
	'control_port: 4100,' 'proxy_port: 4111,' 'admin_port: 9902,' 'xff_num_trusted_hops: 2)' \
	'File.write!("/etc/envoy/envoy.yaml", yaml)'; do
	[[ $sidecar == *"$line"* ]]
done
[[ $(grep -Fc "ate-mesh@$digest" <<<"$sidecar") == 3 ]]
[[ $(grep -Ec 'image: "docker\.io/envoyproxy/envoy:[^"]+@sha256:[0-9a-f]{64}"' <<<"$sidecar") == 1 ]]
if [[ -n ${YQ_BIN:-} ]]; then
	"$YQ_BIN" -e 'select(.kind == "StatefulSet") | .spec.template.spec | (
		(.initContainers | length) == 2 and .initContainers[0].name == "distribution" and
		.initContainers[1].name == "envoy-config" and
		.initContainers[1].image == .containers[0].image and
		.initContainers[1].securityContext.readOnlyRootFilesystem == true and
		(.initContainers[1].env[] | select(.name == "ERL_CRASH_DUMP_BYTES") | .value) == "0" and
		(.initContainers[1].env[] | select(.name == "RELEASE_TMP") | .value) == "/tmp/reltmp" and
		(.initContainers[1].volumeMounts[] | select(.name == "tmp") | .mountPath) == "/tmp" and
		(.initContainers[1].volumeMounts[] | select(.name == "envoy-config") | .mountPath) == "/etc/envoy" and
		(.containers | length) == 2 and .containers[1].name == "envoy" and
		(.containers[1].args | length) == 6 and
		.containers[1].args[0] == "-c" and .containers[1].args[1] == "/etc/envoy/envoy.yaml" and
		.containers[1].args[2] == "--base-id" and .containers[1].args[3] == "0" and
		.containers[1].args[4] == "--drain-time-s" and .containers[1].args[5] == "15" and
		.containers[1].lifecycle.preStop.sleep.seconds == 15 and
		.containers[1].ports[0].name == "envoy" and .containers[1].ports[0].containerPort == 8181 and
		.containers[1].securityContext.allowPrivilegeEscalation == false and
		.containers[1].securityContext.readOnlyRootFilesystem == true and
		.containers[1].securityContext.capabilities.drop[0] == "ALL" and
		.containers[1].resources.requests.cpu == "50m" and .containers[1].resources.limits.memory == "256Mi" and
		.containers[1].readinessProbe.tcpSocket.port == "envoy" and
		.containers[1].livenessProbe.tcpSocket.port == "envoy" and
		.containers[1].volumeMounts[0].mountPath == "/etc/envoy" and
		.containers[1].volumeMounts[0].readOnly == true and
		(.volumes[] | select(.name == "envoy-config") | has("emptyDir"))
	)' <<<"$sidecar" >/dev/null
	"$YQ_BIN" -e 'select(.kind == "Service" and .metadata.name == "test-session-mesh-ingress") | .spec | (
		.type == "ClusterIP" and (.ports | length) == 1 and .ports[0].name == "envoy" and
		.ports[0].port == 8181 and .ports[0].targetPort == "envoy" and
		.selector."app.kubernetes.io/name" == "session-mesh" and .selector."app.kubernetes.io/instance" == "test"
	)' <<<"$sidecar" >/dev/null
	"$YQ_BIN" -e 'select(.kind == "NetworkPolicy") | .spec.ingress | (
		(.[0].ports | length) == 2 and .[0].ports[1].port == "envoy" and (.[1].ports | length) == 2
	)' <<<"$sidecar" >/dev/null
fi
# Without distribution TLS the sidecar still gets its own init container.
plain_sidecar=$("$helm" template test "$chart" --show-only templates/statefulset.yaml \
	--set cluster.distributionTls.enabled=false --set wedges.ingress.enabled=true \
	--set wedges.ingress.envoySidecar.enabled=true)
[[ $(grep -c 'initContainers:' <<<"$plain_sidecar") == 1 ]]
[[ $plain_sidecar == *'name: envoy-config'* && $plain_sidecar != *'name: distribution'$'\n'* ]]

# The Envoy module is off by default, and nothing of it renders.
[[ $sidecar != *envoy_module* && $sidecar != *fast_path* && $sidecar != *envoy-control* && $sidecar != *DYNAMIC_MODULES* && $sidecar != *ate-mesh-envoy* ]]
module=wedges.ingress.envoySidecar.dynamicModule
module_on=(--set wedges.ingress.enabled=true --set wedges.ingress.envoySidecar.enabled=true --set "$module.enabled=true")
expect_failure 'dynamicModule.enabled requires wedges.ingress.envoySidecar.enabled' \
	--set wedges.ingress.enabled=true --set "$module.enabled=true"
expect_failure 'dynamicModule.enabled must be a boolean' "${module_on[@]}" --set-string "$module.enabled=false"
expect_failure 'dynamicModule.fastPath must be a boolean' "${module_on[@]}" --set-string "$module.fastPath=false"
expect_failure 'controlSocket must be an absolute path' "${module_on[@]}" --set "$module.controlSocket=/control.sock"
expect_failure 'controlSocket must be an absolute path' "${module_on[@]}" --set-string "$module.controlSocket="
# Mesh.Config accepts a socket path of 103 bytes and refuses 104.
socket=$(printf '/run/mesh/%093d' 0)
[[ ${#socket} == 103 ]]
"$helm" template test "$chart" "${module_on[@]}" --set-string "$module.controlSocket=$socket" >/dev/null
expect_failure 'controlSocket must have at most 103 bytes' "${module_on[@]}" --set-string "$module.controlSocket=${socket}0"
for port in 0 65536 -1 http; do
	expect_failure 'upstreamClusterPort must be from 1 to 65535' "${module_on[@]}" \
		--set "$module.upstreamClusterAddress=router.example" --set "$module.upstreamClusterPort=$port"
done
expect_failure 'upstreamClusterPort must be from 1 to 65535' "${module_on[@]}" --set "$module.upstreamClusterPort=0"
expect_failure 'needs upstreamTls.serverName or upstreamClusterAddress' "${module_on[@]}" \
	--set wedges.ingress.upstreamTls.enabled=true --set wedges.ingress.upstreamTls.caSecretName=router-ca

direct_module=$("$helm" template test "$chart" "${module_on[@]}")
check_manifest "$direct_module"
# The control plane and Envoy must agree on the warm path.
[[ $(grep -Ec '^ +fast_path: true,?$' <<<"$direct_module") == 2 ]]
thin_module=$("$helm" template test "$chart" "${module_on[@]}" --set "$module.fastPath=false")
[[ $(grep -Ec '^ +fast_path: false,?$' <<<"$thin_module") == 2 && $thin_module != *'fast_path: true'* ]]
for line in 'envoy_module:' 'control_socket: "/run/mesh-envoy/control.sock"' 'envoy_module: envoy_module,' \
	'delayed_close_timeout: "0.1s"' 'EnvoyBootstrap.secrets(envoy_module: envoy_module)' \
	'image: "ghcr.io/jomcgi-org/ate-mesh-envoy:0.1.0"'; do
	[[ $direct_module == *"$line"* ]]
done
for line in upstream_cluster upstream_tls upstream_target_header upstream-ca upstream-cert docker.io/envoyproxy \
	'proxy_port: 4001,'; do
	[[ $direct_module != *"$line"* ]]
done
router_module=$("$helm" template test "$chart" "${module_on[@]}" --set-string "$module.image.digest=$digest" \
	--set "$module.controlSocket=/run/other/mesh.sock" --set "$module.upstreamClusterAddress=router.example" \
	--set "$module.upstreamClusterPort=8443" --set "$module.delayedCloseTimeout=0.2s" \
	--set wedges.ingress.upstreamTargetHeader=X-Target-Actor --set wedges.ingress.upstreamTls.enabled=true \
	--set wedges.ingress.upstreamTls.caSecretName=router-ca --set wedges.ingress.upstreamTls.clientSecretName=router-client)
check_manifest "$router_module"
# The control plane and Envoy get the same upstream.
for line in 'control_socket: "/run/other/mesh.sock"' 'upstream_cluster_address: "router.example"' 'upstream_cluster_port: 8443'; do
	[[ $(grep -Fc "$line" <<<"$router_module") == 2 ]]
done
# Without a port, the upstream TLS selects it. An explicit port wins.
router_tls=(--set wedges.ingress.upstreamTls.enabled=true --set wedges.ingress.upstreamTls.caSecretName=router-ca)
expect_port() {
	local port=$1 manifest
	shift
	manifest=$("$helm" template test "$chart" "${module_on[@]}" --set "$module.upstreamClusterAddress=router.example" "$@")
	[[ $(grep -c 'upstream_cluster_port:' <<<"$manifest") == 2 ]]
	[[ $(grep -Ec "upstream_cluster_port: $port,?\$" <<<"$manifest") == 2 ]]
}
expect_port 80
expect_port 443 "${router_tls[@]}"
expect_port 80 --set-string "$module.upstreamClusterPort="
expect_port 443 "${router_tls[@]}" --set-string "$module.upstreamClusterPort="
expect_port 8443 --set "$module.upstreamClusterPort=8443"
expect_port 8443 "${router_tls[@]}" --set "$module.upstreamClusterPort=8443"
for line in 'upstream_target_header: "x-target-actor",' 'ca_file: "/var/run/mesh-upstream-ca/ca.crt",' \
	'cert_file: "/var/run/mesh-upstream-cert/tls.crt",' 'key_file: "/var/run/mesh-upstream-cert/tls.key",' \
	'delayed_close_timeout: "0.2s"' "image: \"ghcr.io/jomcgi-org/ate-mesh-envoy@$digest\""; do
	[[ $router_module == *"$line"* ]]
done
if [[ -n ${YQ_BIN:-} ]]; then
	envoy_mounts='select(.kind == "StatefulSet") | .spec.template.spec.containers[] | select(.name == "envoy") |
		([.volumeMounts[] | .name + ":" + .mountPath] | join(" ")) == strenv(MOUNTS)'
	MOUNTS="envoy-config:/etc/envoy envoy-control:/run/mesh-envoy" \
		"$YQ_BIN" -e "$envoy_mounts" <<<"$direct_module" >/dev/null
	MOUNTS="envoy-config:/etc/envoy envoy-control:/run/other upstream-ca:/var/run/mesh-upstream-ca upstream-cert:/var/run/mesh-upstream-cert" \
		"$YQ_BIN" -e "$envoy_mounts" <<<"$router_module" >/dev/null
	for manifest in "$direct_module" "$router_module"; do
		"$YQ_BIN" -e 'select(.kind == "StatefulSet") | .spec.template.spec | (
			(.containers[0].volumeMounts[] | select(.name == "envoy-control") | has("readOnly") | not) and
			(.containers[1].volumeMounts | all_c(.readOnly == true)) and
			(.containers[1].env | length) == 1 and
			.containers[1].env[0].name == "ENVOY_DYNAMIC_MODULES_SEARCH_PATH" and
			.containers[1].env[0].value == "/usr/lib/envoy" and
			(.volumes[] | select(.name == "envoy-control") | has("emptyDir"))
		)' <<<"$manifest" >/dev/null
	done
fi

local_dev=$("$helm" template test "$chart" --set cluster.distributionTls.enabled=false \
	--set-string replyKeys.secretName= --set extensions.meter.enabled=true --set extensions.meter.outbox.persistent=false)
[[ $local_dev == *'name: outbox'* && $local_dev != *volumeClaimTemplates:* && $local_dev != *inet_tls* ]]
[[ $local_dev != *'MESH_REPLY_KEYS_FILE'* && $local_dev != *'name: reply-keys'* ]]
