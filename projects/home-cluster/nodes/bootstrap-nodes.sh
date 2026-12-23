#!/usr/bin/env bash
# Bring up the three-server factory k3s cluster. Run it on node-1: the host
# firewall (factory-firewall.nft) admits only node IPs and the tailnet.
#
# Needs SSH to each node and root access on it. Copies this directory to each
# node, runs install-node.sh (init on the first, join on the rest) and writes
# an admin kubeconfig to ${KUBECONFIG_OUT:-$HOME/.kube/factory.yaml}.
# Idempotent: rerun to apply a configuration or version change, one node at a
# time.
#
# Dedicated k3s agents in AGENTS (default: worker-1 worker-2; set AGENTS="" to
# skip) join after the servers via install-node.sh agent. Their IPv4 addresses
# are resolved from SSH HostName entries and passed via FACTORY_EXTRA_NODE_IPS
# so every node's host firewall admits them before they connect.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
FIRST="${FIRST:-node-1}"
FIRST_IP="${FIRST_IP:-192.168.4.80}"
read -r -a JOINERS <<<"${JOINERS:-node-2 node-3}"
read -r -a AGENTS <<<"${AGENTS-worker-1 worker-2}"
read -r -a STORAGE_NODES <<<"${STORAGE_NODES-storage-1}"
KUBECONFIG_OUT="${KUBECONFIG_OUT:-$HOME/.kube/factory.yaml}"

run_install() {
	local node="$1"
	shift
	ssh -n "${node}" 'rm -rf /tmp/factory-node && mkdir -p /tmp/factory-node'
	scp -q "${HERE}"/{install-node.sh,cap-ate.sh,audit-policy.yaml,k3s-config.yaml,k3s-agent-config.yaml,k3s-agent-pool.yaml,k3s-storage-pool.yaml,authentication-config.yaml,pod-security.yaml,registries.yaml,containerd-runsc.toml,99-factory.conf,factory-ksm.conf,factory-ksm-qemu.conf,ksm-off.sh,factory-thermal.conf,thermal-cap.sh,factory-aspm.cfg,aspm-off.sh,hwe-kernel.sh,netconsole-setup.sh,factory-netconsole.service,factory-netconsole-recv.py,factory-netconsole-recv.service,watchdog-load.sh,factory-watchdog-load.service,factory-watchdog.conf,factory-journald.conf,zram-generator.conf,kubelet-swap.conf,k3s-gogc.conf,k3s-io.conf,factory-firewall.nft,factory-firewall.service,firewall-peers.sh,scratch-observer.py,scratch-lifecycle.py,scratch-hooks.json,node-disk-gc.sh,claude-scratch-gc.service,claude-scratch-gc.timer,install-t3-socket.sh,t3-cluster.socket,t3-cluster.service} \
		"${node}:/tmp/factory-node/"
	printf '%s\n' "${extra_node_ips}" | ssh "${node}" 'cat >/tmp/factory-node/extra-node-ips'
	ssh "${node}" "$@"
	ssh -n "${node}" 'rm -rf /tmp/factory-node'
}

# On a first install nodes register without a CNI and stay NotReady until
# bootstrap-gitops.sh installs Cilium, so wait for registration only. Once
# Cilium runs, a rerun restarts one server at a time and waits for each to be
# Ready again before touching the next.
wait_node() {
	local node="$1" kubectl="sudo k3s kubectl"
	for _ in $(seq 60); do
		if ssh -n "${FIRST}" "${kubectl} -n kube-system get ds/cilium" >/dev/null 2>&1; then
			if ssh -n "${FIRST}" "${kubectl} wait --for=condition=Ready node/${node} --timeout=5s" >/dev/null 2>&1; then
				return 0
			fi
		elif grep -q . < <(ssh -n "${FIRST}" "${kubectl} get node ${node} --no-headers 2>/dev/null"); then
			return 0
		fi
		sleep 5
	done
	echo "${node} did not come back" >&2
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

extra_node_ips=""
all_agents=()
if ((${#AGENTS[@]} > 0)); then
	all_agents+=("${AGENTS[@]}")
fi
if ((${#STORAGE_NODES[@]} > 0)); then
	all_agents+=("${STORAGE_NODES[@]}")
fi
if ((${#all_agents[@]} > 0)); then
	extra_node_ips="$(resolve_agent_ips "${all_agents[@]}")"
fi

# Agent nodes (README "Agent nodes"): every joining server and dedicated agent.
# The first server is the operator workstation node and runs no agent workloads.
run_install "${FIRST}" 'sudo FACTORY_AGENT_NODE=false bash /tmp/factory-node/install-node.sh init'
wait_node "${FIRST}"

token="$(ssh "${FIRST}" 'sudo cat /var/lib/rancher/k3s/server/token')"
for node in "${JOINERS[@]}"; do
	# The token goes over stdin: on the command line it would reach sudo's log
	# and the node's process list.
	run_install "${node}" \
		"sudo bash -c 'read -r K3S_TOKEN && export K3S_TOKEN && FACTORY_AGENT_NODE=true bash /tmp/factory-node/install-node.sh join https://${FIRST_IP}:6443'" \
		<<<"${token}"
	wait_node "${node}"
done

if ((${#AGENTS[@]} > 0)); then
	for node in "${AGENTS[@]}"; do
		# Mint an expiring agent-only bootstrap token so dedicated agents never
		# receive the control-plane server token (which can join servers and
		# decrypt etcd snapshots).
		agent_token="$(ssh -n "${FIRST}" sudo k3s token create --ttl 1h --description "bootstrap-${node}")"
		run_install "${node}" \
			"sudo bash -c 'read -r K3S_TOKEN && export K3S_TOKEN && FACTORY_AGENT_NODE=true FACTORY_STORAGE_NODE=false bash /tmp/factory-node/install-node.sh agent https://${FIRST_IP}:6443'" \
			<<<"${agent_token}"
		wait_node "${node}"
	done
fi

if ((${#STORAGE_NODES[@]} > 0)); then
	for node in "${STORAGE_NODES[@]}"; do
		agent_token="$(ssh -n "${FIRST}" sudo k3s token create --ttl 1h --description "bootstrap-${node}")"
		run_install "${node}" \
			"sudo bash -c 'read -r K3S_TOKEN && export K3S_TOKEN && FACTORY_AGENT_NODE=false FACTORY_STORAGE_NODE=true bash /tmp/factory-node/install-node.sh agent https://${FIRST_IP}:6443'" \
			<<<"${agent_token}"
		wait_node "${node}"
	done
fi

mkdir -p "$(dirname "${KUBECONFIG_OUT}")"
ssh "${FIRST}" 'sudo cat /etc/rancher/k3s/k3s.yaml' |
	sed -e "s#https://127.0.0.1:6443#https://${FIRST_IP}:6443#" -e 's/: default$/: factory/' \
		>"${KUBECONFIG_OUT}"
chmod 0600 "${KUBECONFIG_OUT}"
KUBECONFIG="${KUBECONFIG_OUT}" kubectl get nodes -o wide

if KUBECONFIG="${KUBECONFIG_OUT}" kubectl get clustertrustbundle factory-auth-internal >/dev/null 2>&1 &&
	KUBECONFIG="${KUBECONFIG_OUT}" kubectl -n edge get svc edge-proxy >/dev/null 2>&1; then
	KUBECONFIG="${KUBECONFIG_OUT}" NODES="${FIRST} ${JOINERS[*]}" bash "${HERE}/sync-internal-auth.sh"
fi
