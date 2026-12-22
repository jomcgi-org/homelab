#!/usr/bin/env bash
# Bring up the three-server factory k3s cluster. Run it on node-1: the host
# firewall (factory-firewall.nft) admits only node IPs and the tailnet.
#
# Needs SSH to each node and root access on it. Copies this directory to each
# node, runs install-node.sh (init on the first, join on the rest) and writes
# an admin kubeconfig to ${KUBECONFIG_OUT:-$HOME/.kube/factory.yaml}.
# Idempotent: rerun to apply a configuration or version change, one node at a
# time.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
FIRST="${FIRST:-node-1}"
FIRST_IP="${FIRST_IP:-192.168.4.80}"
read -r -a JOINERS <<<"${JOINERS:-node-2 node-3}"
KUBECONFIG_OUT="${KUBECONFIG_OUT:-$HOME/.kube/factory.yaml}"

run_install() {
	local node="$1"
	shift
	ssh -n "${node}" 'rm -rf /tmp/factory-node && mkdir -p /tmp/factory-node'
	scp -q "${HERE}"/{install-node.sh,cap-ate.sh,audit-policy.yaml,k3s-config.yaml,k3s-agent-pool.yaml,authentication-config.yaml,pod-security.yaml,registries.yaml,containerd-runsc.toml,99-factory.conf,factory-ksm.conf,factory-ksm-qemu.conf,ksm-off.sh,factory-thermal.conf,thermal-cap.sh,factory-aspm.cfg,aspm-off.sh,hwe-kernel.sh,netconsole-setup.sh,factory-netconsole.service,factory-netconsole-recv.py,factory-netconsole-recv.service,factory-watchdog-load.service,factory-watchdog.conf,factory-journald.conf,zram-generator.conf,kubelet-swap.conf,k3s-gogc.conf,k3s-io.conf,factory-firewall.nft,factory-firewall.service,scratch-observer.py,scratch-lifecycle.py,scratch-hooks.json,node-disk-gc.sh,claude-scratch-gc.service,claude-scratch-gc.timer,install-t3-socket.sh,t3-cluster.socket,t3-cluster.service} \
		"${node}:/tmp/factory-node/"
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

# Agent nodes (README "Agent nodes"): every joining server. The first server
# is the operator workstation node and runs no agent workloads.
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
