#!/usr/bin/env bash
set -euo pipefail

helm=${HELM_BIN:-helm}
chart=$(dirname "${CHART_YAML:-$0}")
"$helm" lint "$chart" --set-string "image.digest=sha256:$(printf '%064d' 0)"

digest="sha256:$(printf '%064d' 0)"
rendered=$("$helm" template ate-bridge "$chart" --namespace session-mesh --set-string "image.digest=$digest")

for required in \
	'kind: ServiceAccount' \
	'kind: Service' \
	'kind: Deployment' \
	'--service-callers={\"factory-discord/factory-discord-bridge\":\"bosun_bridge\",\"factory/factory-broker\":\"llm_broker\",\"roam-broker/roam-broker\":\"roam_ui\",\"t3-ate/t3-ate-bridge\":\"t3_operator\"}' \
	'--service-token-audience=session-mesh-service' \
	'\"live-apps\":\"coder\"' \
	'\"bosun-apps\":\"bosun_app\"' \
	'\"t3-operator\":\"t3_operator\"' \
	'--template-map={\"bosun_app\":{\"atespace\":\"bosun-apps\",\"name\":\"bosun-app-r1\"},\"coder\":{\"atespace\":\"live-apps\",\"name\":\"live-app-r4\"}}' \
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

path_rendered=$("$helm" template ate-bridge "$chart" --set-string "image.digest=$digest" --set-string ate.routerMode=path)
if ! grep -Fq -- '--router-mode=path' <<<"$path_rendered"; then
	echo 'Expected ate.routerMode to override the routing mode' >&2
	exit 1
fi

without_metrics=$("$helm" template ate-bridge "$chart" --set-string "image.digest=$digest" --set metrics.enabled=false)
if grep -Eq -- '--metrics-listen|9090|name: metrics' <<<"$without_metrics"; then
	echo 'metrics.enabled=false must remove the listener and its ports' >&2
	exit 1
fi

no_pools=$("$helm" template ate-bridge "$chart" --set-string "image.digest=$digest" --set poolMap=null)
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

no_policy=$("$helm" template ate-bridge "$chart" --set-string "image.digest=$digest" --set egressPolicyMap=null)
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

if "$helm" template ate-bridge "$chart" >/dev/null 2>&1; then
	echo 'Expected Helm to reject missing image.digest and image.tag' >&2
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
