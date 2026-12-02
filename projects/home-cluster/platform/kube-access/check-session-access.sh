#!/usr/bin/env bash
# Verify authorization without fetching Secret data or opening a tunnel.
set -euo pipefail
session=(kubectl "$@" auth can-i)
expect_denied() {
	local answer
	answer=$("${session[@]}" "$@") && return 1
	[[ $answer == no ]]
}
# The role explicitly lists API groups. Discovery also includes groups the
# cluster installed after the role was defined.
groups=$(kubectl "$@" get clusterrole factory-sessions -o \
	'go-template={{range .rules}}{{range .apiGroups}}{{if .}}{{printf "%s\n" .}}{{end}}{{end}}{{end}}')
[[ -n $groups ]]
if grep -Fxq '*' <<<"$groups"; then
	echo "The factory-sessions role has a wildcard API group" >&2
	exit 1
fi
for verb in get list watch; do
	resources=$(kubectl "$@" api-resources --verbs="$verb" -o name)
	[[ -n $resources ]]
	for resource in $resources; do
		[[ $resource == secrets ]] && continue
		if [[ $resource == *.* ]] && ! grep -Fxq -- "${resource#*.}" <<<"$groups"; then
			expect_denied "$verb" "$resource" --all-namespaces || {
				echo "Unexpected cluster-wide $verb on $resource" >&2
				exit 1
			}
			continue
		fi
		"${session[@]}" "$verb" "$resource" --all-namespaces --quiet || {
			echo "Missing cluster-wide $verb on $resource" >&2
			exit 1
		}
	done
done
# api-resources lists no subresources. Check the readable core ones here; keep
# this list equal to the one in resources/sessions.yaml.
for subresource in namespaces/status nodes/status persistentvolumeclaims/status \
	persistentvolumes/status pods/ephemeralcontainers pods/log pods/resize \
	pods/status replicationcontrollers/scale replicationcontrollers/status \
	resourcequotas/status services/status; do
	"${session[@]}" get "${subresource%/*}" --subresource="${subresource#*/}" --all-namespaces --quiet || {
		echo "Missing cluster-wide get on $subresource" >&2
		exit 1
	}
done
"${session[@]}" -n factory get secrets/factory-itsaplan-joe-sessions --quiet
for verb in get create; do
	"${session[@]}" -n factory "$verb" pods/factory-itsaplan-session-forward-0 --subresource=portforward --quiet
done
expect_denied -n factory list secrets
expect_denied -n factory watch secrets
expect_denied -n default get secrets/factory-itsaplan-joe-sessions
expect_denied -n factory get secrets/other
expect_denied -n kube-system create serviceaccounts/factory-node1-sessions --subresource=token
expect_denied -n factory patch deployments.apps
expect_denied -n factory create pods/other --subresource=exec
expect_denied -n factory create pods/other --subresource=portforward
expect_denied -n default create pods/factory-itsaplan-session-forward-0 --subresource=portforward
expect_denied -n factory get pods/other --subresource=portforward
# A GET on these opens a command stream or a proxy: a write.
expect_denied get nodes --subresource=proxy
for subresource in exec attach proxy; do
	expect_denied -n factory get pods/other --subresource="$subresource"
done
expect_denied -n factory get services/other --subresource=proxy
# The node session reads alert state through the named Prometheus service
# proxy, with get only: a proxied POST authorizes as create.
whoami=$(kubectl "$@" auth whoami -o jsonpath='{.status.userInfo.username}')
if [[ $whoami == system:serviceaccount:kube-system:factory-node1-sessions ]]; then
	"${session[@]}" -n prometheus get services/prometheus:9090 --subresource=proxy --quiet
	expect_denied -n prometheus create services/prometheus:9090 --subresource=proxy
	expect_denied -n prometheus get services/alertmanager:9093 --subresource=proxy
	expect_denied -n prometheus get services/alert-relay:8080 --subresource=proxy
fi
