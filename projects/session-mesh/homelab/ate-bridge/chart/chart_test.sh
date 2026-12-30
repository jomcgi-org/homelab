#!/usr/bin/env bash
set -euo pipefail

helm=${HELM_BIN:-helm}
chart=$(dirname "${CHART_YAML:-$0}")
"$helm" lint "$chart"

digest='sha256:370bc73f290bd69e9f44bf311e82a6ffccd308d71c4b6f951161eab17b056e0f'
rendered=$("$helm" template ate-bridge "$chart" --namespace session-mesh)

for required in \
	'kind: ServiceAccount' \
	'kind: Service' \
	'kind: Deployment' \
	"image: \"ghcr.io/jomcgi-org/ate-mesh-substrate-adapter@$digest\"" \
	'--ate-preview-allowed=true' \
	'"--wake-demand-metric=factory_worker_pool_demand"' \
	'"--meter-endpoint=broker-meter.session-mesh.svc:50052"' \
	'--meter-auth-token-file=/var/run/secrets/meter/token' \
	'--meter-tls-ca=/etc/ate-bridge/tls/ca.crt' \
	'"--compute-ingest-listen=:8443"' \
	'--compute-ingest-tls-cert=/etc/ate-bridge/tls/tls.crt' \
	'--compute-ingest-tls-key=/etc/ate-bridge/tls/tls.key' \
	'"--collector-callers=ate-system/session-mesh-cgroup-collector"' \
	'"--collector-token-audience=session-mesh-compute-ingest"' \
	'--service-callers={\"factory-discord/factory-discord-bridge\":\"bosun_bridge\",\"factory/factory-broker\":\"llm_broker\",\"roam-broker/roam-broker\":\"roam_ui\",\"t3-ate/t3-ate-bridge\":\"t3_operator\"}' \
	'--service-token-audience=session-mesh-service' \
	'\"live-apps\":\"coder\"' \
	'\"bosun-apps\":\"bosun_app\"' \
	'\"t3-operator\":\"t3_operator\"' \
	'--template-map={\"bosun_app\":{\"atespace\":\"bosun-apps\",\"name\":\"bosun-app-r2\"},\"coder\":{\"atespace\":\"live-apps\",\"name\":\"live-app-r5\"}}' \
	'"--metrics-listen=:9090"' \
	'containerPort: 9090' \
	'targetPort: metrics' \
	'\"factory-r-homelab-orchestrator\":\"orchestrator\"' \
	'\"factory-r-homelab-factory-orchestrator\":\"factory_orchestrator\"' \
	'--pool-map={\"bosun-apps\":{\"namespace\":\"bosun-apps\",\"pool\":\"bosun-apps\"},\"factory-r-homelab\":{\"namespace\":\"substrate-coder-v2-systrap\",\"pool\":\"coder-v2-systrap\"},\"factory-r-homelab-factory-orchestrator\":{\"namespace\":\"substrate-orchestrator-v2\",\"pool\":\"orchestrator-v2\"},\"factory-r-homelab-orchestrator\":{\"namespace\":\"substrate-orchestrator-v2\",\"pool\":\"orchestrator-v2\"},\"factory-r-homelab-review\":{\"namespace\":\"substrate-reviewer-v2-systrap\",\"pool\":\"reviewer-v2-systrap\"},\"live-apps\":{\"namespace\":\"live-apps\",\"pool\":\"live-apps\"}}' \
	'--kube-tokenreview-url=https://kubernetes.default.svc/apis/authentication.k8s.io/v1/tokenreviews' \
	'runAsNonRoot: true' \
	'runAsUser: 65532' \
	'readOnlyRootFilesystem: true' \
	'automountServiceAccountToken: false' \
	'--tls-cert=/etc/ate-bridge/tls/tls.crt' \
	'--tls-key=/etc/ate-bridge/tls/tls.key' \
	'--tls-ca=/etc/ate-bridge/tls/ca.crt' \
	'--ate-api-addr=dns:///api.ate-system.svc:443' \
	'--router-base-url=https://atenet-router.ate-system.svc:443' \
	'--router-mode=header' \
	'--jwt-issuer=https://idp.ate-system.svc' \
	'signerName: "servicedns.podcert.ate.dev/identity"' \
	'audience: "api.ate-system.svc"' \
	'secretName: "ate-bridge-tls"' \
	'name: ghcr-imagepull-secret'; do
	if ! grep -Fq -- "$required" <<<"$rendered"; then
		echo "Missing $required" >&2
		exit 1
	fi
done

# The pod gets a token for the meter only, and both the pod and the Service open
# the ingest port.
expect() {
	local got
	got=$("$YQ_BIN" -o=json -I=0 "select(.kind == \"$1\") | $2" <<<"$rendered" | grep -v '^---$')
	if [[ "$got" != "$3" ]]; then
		echo "Expected $3 at $1 $2, got: $got" >&2
		exit 1
	fi
}
pod='.spec.template.spec'
expect Deployment "$pod.volumes[] | select(.name == \"meter-token\") | .projected.sources" \
	'[{"serviceAccountToken":{"audience":"session-mesh-meter","expirationSeconds":3600,"path":"token"}}]'
expect Deployment "$pod.volumes[] | select(.name == \"meter-token\") | .projected.defaultMode == 0440" 'true'
expect Deployment "$pod.containers[0].volumeMounts[] | select(.name == \"meter-token\")" \
	'{"name":"meter-token","mountPath":"/var/run/secrets/meter","readOnly":true}'
expect Deployment "$pod.containers[0].ports[] | select(.name == \"ingest\")" \
	'{"name":"ingest","containerPort":8443,"protocol":"TCP"}'
expect Service '.spec.ports[] | select(.name == "ingest")' \
	'{"name":"ingest","port":8443,"targetPort":"ingest","protocol":"TCP"}'

path_rendered=$("$helm" template ate-bridge "$chart" --set-string ate.routerMode=path)
if ! grep -Fq -- '--router-mode=path' <<<"$path_rendered"; then
	echo 'Expected ate.routerMode to override the routing mode' >&2
	exit 1
fi

without_metrics=$("$helm" template ate-bridge "$chart" --set metrics.enabled=false)
if grep -Eq -- '--metrics-listen|--wake-demand-metric|9090|name: metrics' <<<"$without_metrics"; then
	echo 'metrics.enabled=false must remove the listener and its ports' >&2
	exit 1
fi

no_preview=$("$helm" template ate-bridge "$chart" --set ate.previewAllowed=false --set-string metrics.wakeDemandMetric=)
if grep -Eq -- '--ate-preview-allowed|--wake-demand-metric' <<<"$no_preview"; then
	echo 'ate.previewAllowed=false and an empty metrics.wakeDemandMetric must set no flag' >&2
	exit 1
fi

ingest_pattern='--compute-ingest|--collector-|8443|name: ingest'
no_ingest=$("$helm" template ate-bridge "$chart" --set computeIngest.enabled=false)
if grep -Eq -- "$ingest_pattern" <<<"$no_ingest"; then
	echo 'computeIngest.enabled=false must remove the listener and its ports' >&2
	exit 1
fi
if ! grep -Fq -- '--meter-endpoint=' <<<"$no_ingest"; then
	echo 'computeIngest.enabled=false must keep the meter' >&2
	exit 1
fi

no_meter=$("$helm" template ate-bridge "$chart" --set meter.enabled=false --set computeIngest.enabled=false)
if grep -Eq -- "--meter-|meter-token|secrets/meter|$ingest_pattern" <<<"$no_meter"; then
	echo 'meter.enabled=false must remove the meter flags and its token' >&2
	exit 1
fi

# Service callers and collectors both need TokenReview.
has_token_review() {
	[[ $(grep -Ec -- '--kube-(tokenreview-url|ca|bearer-file)=|name: kube-api$' <<<"$1") == 5 ]]
}
only_collectors=$("$helm" template ate-bridge "$chart" --set serviceCallers.enabled=false)
if grep -Eq -- '--service-(callers|token-audience)' <<<"$only_collectors"; then
	echo 'serviceCallers.enabled=false must remove its flags' >&2
	exit 1
fi
for with_review in "$rendered" "$no_ingest" "$only_collectors"; do
	if ! has_token_review "$with_review"; then
		echo 'Service callers or collectors must get the TokenReview flags and volume' >&2
		exit 1
	fi
done
no_callers=$("$helm" template ate-bridge "$chart" --set serviceCallers.enabled=false --set computeIngest.enabled=false)
if grep -Eq -- '--kube-|kube-api' <<<"$no_callers"; then
	echo 'Without callers the pod must hold no Kubernetes API token' >&2
	exit 1
fi

rejects() {
	local want=$1 out
	shift
	if out=$("$helm" template ate-bridge "$chart" "$@" 2>&1); then
		echo "Expected Helm to reject: $*" >&2
		exit 1
	fi
	if ! grep -Fq -- "$want" <<<"$out"; then
		echo "Expected '$want' for $*, got: $out" >&2
		exit 1
	fi
}
rejects 'computeIngest.enabled requires meter.enabled' --set meter.enabled=false
rejects 'meter.enabled requires' --set-string meter.endpoint=
rejects 'meter.enabled requires' --set-string meter.tokenAudience=
rejects 'computeIngest.enabled requires computeIngest.callers' --set-json 'computeIngest.callers=[]'
rejects 'computeIngest.enabled requires computeIngest.callers' --set-string computeIngest.tokenAudience=
rejects 'image.digest or image.tag is required' --set-string image.digest= --set-string image.tag=

no_pools=$("$helm" template ate-bridge "$chart" --set poolMap=null)
if grep -Fq -- '--pool-map' <<<"$no_pools"; then
	echo 'An empty poolMap must set no flag' >&2
	exit 1
fi

# The bridge gives each live app exactly these three destinations. An app of
# Bosun reaches only the store of its own state.
policy=$("$YQ_BIN" -r '
	select(.kind == "Deployment") | .spec.template.spec.containers[0].args[] |
	select(test("^--egress-policy-map=")) | sub("^--egress-policy-map=", "")
' <<<"$rendered")
want='{"bosun_app":{"rules":[
	{"http":{"hostnames":["live-app-state.live-apps.svc"],"ports":{"numbers":[8080]},
		"effects":{"replaceHeaders":[{"header":"authorization","prefix":"Bearer ","actorJwt":{"audiences":["live-app-state"],"expirationSeconds":900}}]}}}
]},"coder":{"rules":[
	{"http":{"hostnames":["session-mesh-session-mesh.session-mesh.svc"],"ports":{"numbers":[4000]},
		"effects":{"replaceHeaders":[{"header":"x-mesh-authorization","prefix":"Bearer ","actorJwt":{"audiences":["session-mesh"],"expirationSeconds":900}}]}}},
	{"http":{"hostnames":["roam-broker.roam-broker.svc"],"ports":{"numbers":[8081]},
		"effects":{"replaceHeaders":[{"header":"authorization","prefix":"Bearer ","actorJwt":{"audiences":["roam-broker"],"expirationSeconds":900}}]}}},
	{"http":{"hostnames":["live-app-state.live-apps.svc"],"ports":{"numbers":[8080]},
		"effects":{"replaceHeaders":[{"header":"authorization","prefix":"Bearer ","actorJwt":{"audiences":["live-app-state"],"expirationSeconds":900}}]}}}
]}}'
canonical() { "$YQ_BIN" -p=json -o=json -I=0 'sort_keys(..)' <<<"$1"; }
if [[ "$(canonical "$policy")" != "$(canonical "$want")" ]]; then
	echo "Unexpected egress policy map: $policy" >&2
	exit 1
fi

no_policy=$("$helm" template ate-bridge "$chart" --set egressPolicyMap=null)
if grep -Fq -- '--egress-policy-map' <<<"$no_policy"; then
	echo 'An empty egressPolicyMap must set no flag' >&2
	exit 1
fi

cluster_domain='cluster.local'
if grep -Fq ".svc.${cluster_domain}" <<<"$rendered"; then
	echo 'Use cluster-relative service names.' >&2
	exit 1
fi

if grep -Eq '^kind: (Ingress|Gateway|HTTPRoute|GRPCRoute)$|^  (type: (NodePort|LoadBalancer)|externalIPs:)' <<<"$rendered"; then
	echo 'ate-bridge must stay cluster-internal.' >&2
	exit 1
fi

if [[ -n ${APPLICATION_YAML:-} ]]; then
	"$YQ_BIN" -e '
		.kind == "Application" and
		.metadata.annotations."argocd.argoproj.io/compare-options" == "ServerSideDiff=true" and
		.spec.source.chart == "session-mesh-ate-bridge" and
		.spec.destination.namespace == "session-mesh" and
		.spec.syncPolicy.managedNamespaceMetadata == null
	' "$APPLICATION_YAML" >/dev/null
fi
