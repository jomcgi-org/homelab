#!/usr/bin/env bash
set -euo pipefail

helm=${HELM_BIN:-helm}
chart=$(dirname "${CHART_YAML:-$0}")
"$helm" lint "$chart" --set-string "image.digest=sha256:$(printf '%064d' 0)"

digest="sha256:$(printf '%064d' 0)"
rendered=$("$helm" template broker-meter "$chart" --namespace session-mesh --set-string "image.digest=$digest")

for required in \
	'kind: ServiceAccount' \
	'kind: Service' \
	'kind: Deployment' \
	'runAsNonRoot: true' \
	'runAsUser: 65532' \
	'readOnlyRootFilesystem: true' \
	'automountServiceAccountToken: false' \
	'"--metrics-listen=:9090"' \
	'containerPort: 9090' \
	'targetPort: metrics' \
	'--tls-cert=/etc/broker-meter/tls/tls.crt' \
	'--tls-key=/etc/broker-meter/tls/tls.key' \
	'--jwks-file=/etc/broker-meter/jwks/jwks.json' \
	'--kube-tokenreview-url=https://kubernetes.default.svc/apis/authentication.k8s.io/v1/tokenreviews' \
	'--kube-ca=/var/run/secrets/kube/ca.crt' \
	'--kube-bearer-file=/var/run/secrets/kube/token' \
	'--token-audience=session-mesh-meter' \
	'--broker-namespace=session-mesh' \
	'--broker-service-account=session-mesh-session-mesh' \
	'secretName: "broker-meter-tls"' \
	'secretName: "mesh-charge-jwks"' \
	'name: "broker-meter-db"' \
	'name: ghcr-imagepull-secret'; do
	if ! grep -Fq -- "$required" <<<"$rendered"; then
		echo "Missing $required" >&2
		exit 1
	fi
done

# An older image does not know the flag, so the default render omits it.
if grep -Fq -- '--broker-callers' <<<"$rendered"; then
	echo 'Default render must not pass --broker-callers' >&2
	exit 1
fi
callers=$("$helm" template broker-meter "$chart" --namespace session-mesh --set-string "image.digest=$digest" \
	--set-json 'tokenReview.brokerCallers=["one/broker","two/broker"]')
if ! grep -Fq -- '"--broker-callers=one/broker,two/broker"' <<<"$callers"; then
	echo 'Missing additional broker callers' >&2
	exit 1
fi

# The same holds for the callers that may move budget.
if grep -Fq -- '--budget-callers' <<<"$rendered"; then
	echo 'Default render must not pass --budget-callers' >&2
	exit 1
fi
budget=$("$helm" template broker-meter "$chart" --namespace session-mesh --set-string "image.digest=$digest" \
	--set-json 'tokenReview.budgetCallers=["one/apply","two/apply"]')
if ! grep -Fq -- '"--budget-callers=one/apply,two/apply"' <<<"$budget"; then
	echo 'Missing budget callers' >&2
	exit 1
fi

# The same holds for the callers and pool classes of infra usage.
if grep -Eq -- '--infra-(callers|pool-classes)' <<<"$rendered"; then
	echo 'Default render must not pass an infra flag' >&2
	exit 1
fi
infra=$("$helm" template broker-meter "$chart" --namespace session-mesh --set-string "image.digest=$digest" \
	--set-json 'tokenReview.infraCallers=["one/collector","two/collector"]' \
	--set-json 'metrics.infraPoolClasses=["small","large"]')
for required in '"--infra-callers=one/collector,two/collector"' '"--infra-pool-classes=small,large"'; do
	if ! grep -Fq -- "$required" <<<"$infra"; then
		echo "Missing $required" >&2
		exit 1
	fi
done

# The same holds for the atespaces that need no turn grant.
if grep -Fq -- '--account-only-atespaces' <<<"$rendered"; then
	echo 'Default render must not pass --account-only-atespaces' >&2
	exit 1
fi
account_only=$("$helm" template broker-meter "$chart" --namespace session-mesh --set-string "image.digest=$digest" \
	--set-json 'accountOnlyAtespaces=["one","two"]')
if ! grep -Fq -- '"--account-only-atespaces=one,two"' <<<"$account_only"; then
	echo 'Missing account-only atespaces' >&2
	exit 1
fi

without_metrics=$("$helm" template broker-meter "$chart" --namespace session-mesh --set-string "image.digest=$digest" \
	--set metrics.enabled=false)
if grep -Eq -- '--metrics-listen|9090|name: metrics' <<<"$without_metrics"; then
	echo 'metrics.enabled=false must remove the listener and its ports' >&2
	exit 1
fi

if grep -Fq '.svc.''cluster.local' <<<"$rendered"; then
	echo 'Use cluster-relative service names.' >&2
	exit 1
fi

if grep -Eq '^kind: (Ingress|Gateway|HTTPRoute|GRPCRoute)$|^  (type: (NodePort|LoadBalancer)|externalIPs:)' <<<"$rendered"; then
	echo 'broker-meter must stay cluster-internal.' >&2
	exit 1
fi

if "$helm" template broker-meter "$chart" >/dev/null 2>&1; then
	echo 'Expected Helm to reject missing image.digest and image.tag' >&2
	exit 1
fi

if [[ -n ${APPLICATION_YAML:-} ]]; then
	caller=$("$YQ_BIN" -r '.spec.source.helm.parameters[] | select(.name == "tokenReview.budgetCallers[0]") | .value' "$APPLICATION_YAML")
	[[ $caller == factory/author-apply ]]
	live=$("$helm" template broker-meter "$chart" --namespace session-mesh --set-string "image.digest=$digest" \
		--set-string "tokenReview.budgetCallers[0]=$caller")
	grep -Fq -- '--budget-callers=factory/author-apply' <<<"$live"
	"$YQ_BIN" -e '
		select(.kind == "CiliumNetworkPolicy") |
		.spec.endpointSelector.matchLabels."app.kubernetes.io/name" == "broker-meter" and
		.spec.ingress[0].fromEndpoints[0].matchLabels."k8s:io.kubernetes.pod.namespace" == "factory" and
		.spec.ingress[0].fromEndpoints[0].matchLabels."io.cilium.k8s.policy.serviceaccount" == "author-apply" and
		.spec.ingress[0].toPorts[0].ports[0].port == "50052"
	' <<<"$live" >/dev/null
	"$YQ_BIN" -e '
		.kind == "Application" and
		.spec.source.chart == "session-mesh-broker-meter" and
		.spec.destination.namespace == "session-mesh" and
		.spec.syncPolicy.managedNamespaceMetadata == null
	' "$APPLICATION_YAML" >/dev/null
fi
