#!/usr/bin/env bash
# Verify authorization without fetching Secret data or opening a tunnel.
set -euo pipefail
session=(kubectl "$@" auth can-i)
expect_denied() {
	local answer
	answer=$("${session[@]}" "$@") && return 1
	# kubectl adds a reason when some binding names a missing role.
	[[ $answer == no || $answer == "no - "* ]]
}
# Read the grants from this checkout. The live role can hold a grant that Git
# does not have.
# shellcheck disable=SC2016 # The template holds Go variables, not shell ones.
granted=$(kubectl "$@" create --dry-run=client --validate=false \
	-f "$(dirname "$0")/resources/sessions.yaml" -o \
	'go-template={{if eq .kind "ClusterRole"}}{{range .rules}}{{$kinds := .resources}}{{range $group := .apiGroups}}{{range $kinds}}{{.}}{{if $group}}.{{$group}}{{end}}{{"\n"}}{{end}}{{end}}{{end}}{{end}}')
[[ -n $granted ]]
# Discovery also lists kinds that the role does not name, such as one that a
# later install or upgrade added. Those must stay denied.
for verb in get list watch; do
	resources=$(kubectl "$@" api-resources --verbs="$verb" -o name)
	[[ -n $resources ]]
	for resource in $resources; do
		if grep -Fxq -- "$resource" <<<"$granted"; then
			"${session[@]}" "$verb" "$resource" --all-namespaces --quiet || {
				echo "Missing cluster-wide $verb on $resource" >&2
				exit 1
			}
		else
			expect_denied "$verb" "$resource" --all-namespaces || {
				echo "Unexpected cluster-wide $verb on $resource" >&2
				exit 1
			}
		fi
	done
done
served=$(kubectl "$@" api-resources -o name)
for resource in $granted; do
	if [[ $resource == */* ]]; then
		# api-resources lists no subresources.
		"${session[@]}" get "${resource%/*}" --subresource="${resource#*/}" --all-namespaces --quiet || {
			echo "Missing cluster-wide get on $resource" >&2
			exit 1
		}
	elif ! grep -Fxq -- "$resource" <<<"$served"; then
		echo "Not checked, because the cluster does not serve it: $resource" >&2
	fi
done
# A Role in one namespace does not change the cluster-wide answers.
namespaces=$(kubectl "$@" get namespaces -o 'jsonpath={.items[*].metadata.name}')
[[ -n $namespaces ]]
for namespace in $namespaces; do
	for verb in get list; do
		expect_denied "$verb" secrets -n "$namespace" || {
			echo "Unexpected $verb on secrets in $namespace" >&2
			exit 1
		}
	done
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
	# The node session reaches NativeLink through the read-only forwarder alone.
	for verb in get create; do
		"${session[@]}" -n nativelink "$verb" pods/nativelink-session-forward-0 --subresource=portforward --quiet
		expect_denied -n nativelink "$verb" pods/other --subresource=portforward
	done
	# It reaches the pod of the Bazel session server, and no unnamed pod.
	for verb in get create; do
		"${session[@]}" -n ate-system "$verb" pods/bazel-scaleset-ate-ci-runner-remote-0 --subresource=portforward --quiet
		expect_denied -n ate-system "$verb" pods/other --subresource=portforward
	done
	# It reaches the loopback listener of the CI attester (`ci attest`).
	for verb in get create; do
		"${session[@]}" -n factory "$verb" pods/factory-ci-attester-0 --subresource=portforward --quiet
		expect_denied -n factory "$verb" pods/factory-ci-attester-0 --subresource=exec
	done
else
	expect_denied -n factory create pods/factory-ci-attester-0 --subresource=portforward
	expect_denied -n nativelink create pods/nativelink-session-forward-0 --subresource=portforward
	expect_denied -n ate-system create pods/bazel-scaleset-ate-ci-runner-remote-0 --subresource=portforward
fi
