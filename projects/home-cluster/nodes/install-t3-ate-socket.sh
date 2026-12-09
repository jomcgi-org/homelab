#!/usr/bin/env bash
set -euo pipefail

[[ "$(id -u)" == 0 ]] || {
	echo "run as root on the operator workstation node" >&2
	exit 2
}
if [[ -e "${K3S_AGENT_POOL_CONFIG:-/etc/rancher/k3s/config.yaml.d/50-agent-pool.yaml}" ]]; then
	echo "refusing to install on an agent-pool node; run on the operator workstation node" >&2
	exit 2
fi
if [[ "$#" != 1 || ("$1" != "--stage" && "$1" != "--activate") ]]; then
	echo "usage: install-t3-ate-socket.sh --stage|--activate" >&2
	exit 2
fi
if [[ "$1" == "--activate" ]]; then
	primary_users=$(getent passwd | awk -F: '$4 == 65532 { print $1 }')
	if [[ -n "$primary_users" ]]; then
		echo "T3 socket group 65532 already has a host account" >&2
		exit 1
	fi
	# The t3-ate-bridge.service DynamicUser has its own transient group and
	# joins t3-relay as a supplementary group.
	if ! getent group t3-relay >/dev/null; then
		groupadd --system --gid 65532 t3-relay
	fi
	group=$(getent group t3-relay)
	IFS=: read -r _ _ gid members <<<"$group"
	groups=$(getent group | awk -F: '$3 == 65532 { print $1 }')
	if [[ "$gid" != 65532 || -n "$members" || "$groups" != "t3-relay" ]]; then
		echo "expected the dedicated T3 socket group at GID 65532 with no members" >&2
		exit 1
	fi
fi
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
install -m 0644 "${here}"/t3-ate-bridge.{socket,service} /etc/systemd/system/
install -m 0644 "${here}"/t3-ate-bridge.conf /etc/tmpfiles.d/
systemctl daemon-reload
if [[ "$1" == "--activate" ]]; then
	systemd-tmpfiles --create /etc/tmpfiles.d/t3-ate-bridge.conf
	systemctl enable --now t3-ate-bridge.socket
fi
