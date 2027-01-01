#!/usr/bin/env bash
# Bring up the three-server factory k3s cluster. Run it on node-1: the host
# firewall (factory-firewall.nft) admits only node IPs and the tailnet.
#
# Needs SSH to each node and root access on it. Copies this directory to each
# node, runs install-node.sh (init on the first, join on the rest) and writes
# an admin kubeconfig to ${KUBECONFIG_OUT:-$HOME/.kube/factory.yaml}.
# Idempotent: rerun to apply a configuration or version change, one node at a
# time. etcd loses its quorum when two of the three servers are down, so a
# server that is down goes first, and the run stops when a node does not come
# back or when the servers are not in one cluster.
#
# Dedicated k3s agents in AGENTS (default: worker-1 worker-2; set AGENTS="" to
# skip) join after the servers via install-node.sh agent. Their IPv4 addresses
# come from SSH HostName entries and from the Nodes of the cluster. Each
# installation gets them in the file extra-node-ips, so the firewall of that
# node admits the agents before they connect. The firewalls keep an agent that a
# run skips until its Node is deleted.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
FIRST="${FIRST:-node-1}"
FIRST_IP="${FIRST_IP:-192.168.4.80}"
read -r -a JOINERS <<<"${JOINERS:-node-2 node-3}"
read -r -a AGENTS <<<"${AGENTS-worker-1 worker-2}"
read -r -a STORAGE_NODES <<<"${STORAGE_NODES-storage-1}"
KUBECONFIG_OUT="${KUBECONFIG_OUT:-$HOME/.kube/factory.yaml}"

# A node that freezes ends its connection after two minutes.
ssh_options=(-o ConnectTimeout=10 -o ServerAliveInterval=15 -o ServerAliveCountMax=8)
ssh() { command ssh "${ssh_options[@]}" "$@"; }
scp() { command scp "${ssh_options[@]}" "$@"; }

run_install() {
	local node="$1"
	shift
	ssh -n "${node}" 'rm -rf /tmp/factory-node && mkdir -p /tmp/factory-node'
	scp -q "${HERE}"/{install-node.sh,cap-ate.sh,audit-policy.yaml,k3s-config.yaml,k3s-agent-config.yaml,k3s-agent-pool.yaml,k3s-storage-pool.yaml,k3s-workstation-pool.yaml,authentication-config.yaml,pod-security.yaml,registries.yaml,containerd-runsc.toml,99-factory.conf,factory-ksm.conf,factory-ksm-qemu.conf,ksm-off.sh,factory-thermal.conf,thermal-cap.sh,factory-aspm.cfg,aspm-off.sh,hwe-kernel.sh,netconsole-setup.sh,factory-netconsole.service,factory-netconsole-recv.py,factory-netconsole-recv.service,watchdog-load.sh,factory-watchdog-load.service,factory-watchdog.conf,factory-journald.conf,factory-rsyslog-k3s.conf,zram-generator.conf,kubelet-swap.conf,k3s-gogc.conf,k3s-io.conf,factory-firewall.nft,factory-firewall.service,firewall-peers.sh,scratch-observer.py,scratch-lifecycle.py,scratch-hooks.json,node-disk-gc.sh,claude-scratch-gc.service,claude-scratch-gc.timer,install-t3-socket.sh,t3-cluster.socket,t3-cluster.service,t3-pair.py,t3-pair.socket,t3-pair@.service} \
		"${node}:/tmp/factory-node/"
	printf '%s\n' "${extra_node_ips}" | ssh "${node}" 'cat >/tmp/factory-node/extra-node-ips'
	ssh "${node}" "$@"
	ssh -n "${node}" 'rm -rf /tmp/factory-node'
}

# On a server, k3s kubectl asks that server's own API.
kubectl_on() {
	ssh -n "$1" "sudo k3s kubectl ${*:2}" 2>/dev/null
}

# Prints the ID of a server's cluster: the UID of its kube-system namespace. The
# API of a server answers only while its etcd member works and has a quorum. A
# leader election can refuse one request, so a server that is down fails three.
cluster_of() {
	for _ in 1 2 3; do
		if kubectl_on "$1" get --raw /readyz >/dev/null &&
			kubectl_on "$1" get namespace kube-system -o 'jsonpath={.metadata.uid}'; then
			return 0
		fi
		sleep 5
	done
	return 1
}

# Prints a field ($3) of the Nodes with a label ($2), and asks the server $1.
nodes_of() {
	for _ in 1 2 3; do
		kubectl_on "$1" get nodes -l "'$2'" -o "'$3'" && return
		sleep 5
	done
	echo "$1 stopped answering; no node is changed now" >&2
	return 1
}

# Succeeds when the node works again in the k3s process of $3 (@seconds). $2 is
# the server to ask: a server answers for itself, the first one for an agent.
is_back() {
	local node="$1" api="$2" started="$3" cilium ready
	kubectl_on "${api}" get --raw /readyz >/dev/null || return 1
	cilium="$(kubectl_on "${api}" -n kube-system get ds/cilium --ignore-not-found -o name)" || return 1
	if [[ -z "${cilium}" ]]; then
		# Without a CNI the node stays NotReady until bootstrap-gitops.sh
		# installs Cilium, so its registration is enough.
		[[ -n "$(kubectl_on "${api}" get node "${node}" --ignore-not-found -o name)" ]]
		return
	fi
	# Ready stays True for some 50 s after a kubelet stops. Only a heartbeat of
	# the new process shows that the node works with the new configuration.
	ready="$(kubectl_on "${api}" get node "${node}" -o \
		"'jsonpath={range .status.conditions[?(@.type==\"Ready\")]}{.status} {.lastHeartbeatTime}{end}'")" || return 1
	[[ "${ready}" == "True "* ]] && (($(date -d "${ready#* }" +%s) > ${started#@}))
}

wait_node() {
	local node="$1" api="$2" unit="$3" started
	# k3s tells systemd that it is ready before it starts the kubelet.
	started="$(ssh -n "${node}" systemctl show --timestamp=unix -p ExecMainStartTimestamp --value "${unit}")"
	for _ in $(seq 60); do
		if is_back "${node}" "${api}" "${started}"; then
			return 0
		fi
		sleep 5
	done
	echo "${node} did not come back; the other nodes stay as they are" >&2
	return 1
}

resolve_agent_ips() {
	local ips=()
	local node host
	for node in "$@"; do
		host="$(ssh -G "${node}" | awk '$1 == "hostname" {print $2; exit}')"
		python3 -c 'import ipaddress, sys; ipaddress.IPv4Address(sys.argv[1])' "${host}" >/dev/null 2>&1 || {
			echo "agent ${node} SSH HostName (${host:-empty}) is not an IPv4 address" >&2
			return 1
		}
		ips+=("${host}")
	done
	local IFS=,
	printf '%s' "${ips[*]}"
}

named_node_ips=""
all_agents=()
if ((${#AGENTS[@]} > 0)); then
	all_agents+=("${AGENTS[@]}")
fi
if ((${#STORAGE_NODES[@]} > 0)); then
	all_agents+=("${STORAGE_NODES[@]}")
fi
if ((${#all_agents[@]} > 0)); then
	named_node_ips="$(resolve_agent_ips "${all_agents[@]}")"
fi
extra_node_ips="${named_node_ips}"

# Prints "etcd" for a server with etcd data. A join that fails leaves db/etcd
# empty, so k3s and this test look for the WAL.
etcd_data() {
	ssh -n "$1" 'sudo test ! -d /var/lib/rancher/k3s/server/db/etcd/member/wal || echo etcd'
}

# Agent nodes (README "Agent nodes"): every joining server and dedicated agent.
# The first server is the operator workstation node and runs no agent workloads.
install_server() {
	local node="$1" member data token
	if [[ "${node}" == "${FIRST}" ]]; then
		# init on a server without etcd data starts a second cluster, and the
		# servers of the first one would then get the token of the second.
		for member in "${servers[@]}"; do
			data="$(etcd_data "${member}")"
			[[ -z "${data}" ]] || break
		done
		if [[ -n "${data}" && "${member}" != "${FIRST}" ]]; then
			echo "${FIRST} has no etcd data, but ${member} does: join ${FIRST} to that cluster first" >&2
			exit 1
		fi
		run_install "${FIRST}" 'sudo FACTORY_AGENT_NODE=false bash /tmp/factory-node/install-node.sh init'
		return
	fi
	token="$(ssh -n "${FIRST}" 'sudo cat /var/lib/rancher/k3s/server/token')"
	# The token goes over stdin: on the command line it would reach sudo's log
	# and the node's process list.
	run_install "${node}" \
		"sudo bash -c 'read -r K3S_TOKEN && export K3S_TOKEN && FACTORY_AGENT_NODE=true bash /tmp/factory-node/install-node.sh join https://${FIRST_IP}:6443'" \
		<<<"${token}"
}

servers=("${FIRST}" "${JOINERS[@]}")
declare -A installed=()
while :; do
	next="" cluster="" api="" down=()
	for node in "${servers[@]}"; do
		if ! id="$(cluster_of "${node}")"; then
			down+=("${node}")
			continue
		fi
		if [[ "${id}" != "${cluster:=${id}}" ]]; then
			# k3s does this by itself when the first server loses only its etcd data.
			echo "${node} answers for another cluster than the servers before it; no node is changed now" >&2
			exit 1
		fi
		api="${node}"
		[[ -n "${next}" || -n "${installed[${node}]:-}" ]] || next="${node}"
	done
	if [[ -n "${api}" ]]; then
		# The quorum counts every server, also one that this run leaves out.
		members="$(nodes_of "${api}" node-role.kubernetes.io/control-plane name)"
		for member in ${members}; do
			[[ " ${servers[*]} " == *" ${member#node/} "* ]] || {
				echo "${member#node/} is a server of this cluster, but JOINERS leaves it out; no node is changed now" >&2
				exit 1
			}
		done
		for node in "${down[@]}"; do
			[[ $'\n'"${members}"$'\n' != *$'\n'"node/${node}"$'\n'* ]] || continue
			data="$(etcd_data "${node}")"
			[[ -z "${data}" ]] || {
				echo "${node} has etcd data, but it is no server of the cluster that answers. If it belongs there, start k3s on it, then run this again" >&2
				exit 1
			}
		done
		# Each install replaces the addresses that the firewall admits, and an
		# agent that is not one of them loses the API servers. So keep them all.
		addresses="$(nodes_of "${api}" '!node-role.kubernetes.io/control-plane' \
			'jsonpath={.items[*].status.addresses[?(@.type=="InternalIP")].address}')"
		extra_node_ips="${named_node_ips}"
		for address in ${addresses}; do
			[[ "${address}" == *:* ]] || extra_node_ips+=" ${address}" # IPv4 only
		done
	else
		echo "no server answers, so the next firewall admits only the agents that this run knows" >&2
	fi
	if ((${#down[@]} == 1)); then
		next="${down[0]}"
	elif ((${#down[@]} > 1)); then
		# One of them can still hold the quorum behind an API that is slow. Only
		# a server whose k3s is stopped surely does not. systemd starts a k3s that
		# ended again after 5 s, so a missing process does not mean stopped.
		next=""
		for node in "${down[@]}"; do
			unit="$(ssh -n "${node}" systemctl show -p ActiveState --value k3s)" || continue
			if [[ "${unit}" == inactive || "${unit}" == failed ]]; then
				next="${node}"
				break
			fi
		done
		if [[ -z "${next}" ]]; then
			echo "${down[*]}: the API does not answer, and k3s is not stopped. Stop k3s on a server that is broken, then run this again" >&2
			exit 1
		fi
	fi
	[[ -n "${next}" ]] || break
	if [[ -n "${installed[${next}]:-}" ]]; then
		echo "${next} is down again; the other servers stay as they are" >&2
		exit 1
	fi
	install_server "${next}"
	wait_node "${next}" "${next}" k3s
	installed["${next}"]=yes
done

# Only a kubeconfig that works replaces the old one. mktemp sets mode 0600.
mkdir -p "$(dirname "${KUBECONFIG_OUT}")"
kubeconfig="$(mktemp "${KUBECONFIG_OUT}.XXXXXX")"
trap 'rm -f "${kubeconfig}"' EXIT
ssh -n "${FIRST}" 'sudo cat /etc/rancher/k3s/k3s.yaml' |
	sed -e "s#https://127.0.0.1:6443#https://${FIRST_IP}:6443#" -e 's/: default$/: factory/' \
		>"${kubeconfig}"
KUBECONFIG="${kubeconfig}" kubectl get nodes -o wide
mv "${kubeconfig}" "${KUBECONFIG_OUT}"

if KUBECONFIG="${KUBECONFIG_OUT}" kubectl get clustertrustbundle factory-auth-internal >/dev/null 2>&1 &&
	KUBECONFIG="${KUBECONFIG_OUT}" kubectl -n edge get svc edge-proxy >/dev/null 2>&1; then
	KUBECONFIG="${KUBECONFIG_OUT}" NODES="${FIRST} ${JOINERS[*]}" bash "${HERE}/sync-internal-auth.sh"
fi

# Last, so that a dedicated node that is off keeps nothing from the servers.
if ((${#AGENTS[@]} > 0)); then
	for node in "${AGENTS[@]}"; do
		# Mint an expiring agent-only bootstrap token so dedicated agents never
		# receive the control-plane server token (which can join servers and
		# decrypt etcd snapshots).
		agent_token="$(ssh -n "${FIRST}" sudo k3s token create --ttl 1h --description "bootstrap-${node}")"
		run_install "${node}" \
			"sudo bash -c 'read -r K3S_TOKEN && export K3S_TOKEN && FACTORY_AGENT_NODE=true FACTORY_STORAGE_NODE=false bash /tmp/factory-node/install-node.sh agent https://${FIRST_IP}:6443'" \
			<<<"${agent_token}"
		wait_node "${node}" "${FIRST}" k3s-agent
	done
fi

if ((${#STORAGE_NODES[@]} > 0)); then
	for node in "${STORAGE_NODES[@]}"; do
		agent_token="$(ssh -n "${FIRST}" sudo k3s token create --ttl 1h --description "bootstrap-${node}")"
		run_install "${node}" \
			"sudo bash -c 'read -r K3S_TOKEN && export K3S_TOKEN && FACTORY_AGENT_NODE=false FACTORY_STORAGE_NODE=true bash /tmp/factory-node/install-node.sh agent https://${FIRST_IP}:6443'" \
			<<<"${agent_token}"
		wait_node "${node}" "${FIRST}" k3s-agent
	done
fi
