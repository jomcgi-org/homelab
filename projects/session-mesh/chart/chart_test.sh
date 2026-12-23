#!/usr/bin/env bash
set -euo pipefail

helm=${HELM_BIN:-helm}
chart=$(dirname "${CHART_YAML:-$0}")
"$helm" lint "$chart"

check_manifest() {
	local manifest=$1 required
	for required in 'runAsNonRoot: true' 'runAsUser: 65532' 'readOnlyRootFilesystem: true' \
		'ERL_CRASH_DUMP_BYTES' 'publishNotReadyAddresses: true' 'clusterIP: None' \
		'kind: PodDisruptionBudget' 'kind: NetworkPolicy' 'path: /healthz' \
		'-proto_dist inet_tls' 'net_ticktime 10' 'DistTls.ssl_dist_opts' '-ssl_dist_optfile /tmp/ssl_dist.conf'; do
		if ! grep -Fq -- "$required" <<<"$manifest"; then
			echo "Missing $required" >&2
			exit 1
		fi
	done
	if grep -F '.svc.cluster.local' <<<"$manifest"; then
		echo 'Use cluster-relative service names.' >&2
		exit 1
	fi
}

defaults=$("$helm" template test "$chart")
check_manifest "$defaults"
[[ $defaults != *outbox* && $defaults == *'endpoint: null'* ]]

full=$("$helm" template test "$chart" --set wedges.ingress.enabled=true \
	--set extensions.rateLease.enabled=true --set extensions.acp.enabled=true \
	--set extensions.room.enabled=true --set extensions.servicePool.enabled=true \
	--set extensions.meter.enabled=true)
check_manifest "$full"
[[ $full == *volumeClaimTemplates:* && $full == *MESH_METER_DATA_DIR* ]]
[[ $(grep -c '^ *enabled: true$' <<<"$full") == 7 ]]

local_dev=$("$helm" template test "$chart" --set cluster.distributionTls.enabled=false \
	--set extensions.meter.enabled=true --set extensions.meter.outbox.persistent=false)
[[ $local_dev == *'name: outbox'* && $local_dev != *volumeClaimTemplates:* && $local_dev != *inet_tls* ]]
