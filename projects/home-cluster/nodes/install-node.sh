#!/usr/bin/env bash
# Install the pinned k3s server or agent and gVisor on one factory home node.
#
# Idempotent: rerunning on an installed node rewrites the configuration and
# restarts k3s at the pinned version. Run as root from this directory
# (nodes/bootstrap-nodes.sh copies it to each node):
#
#   sudo ./install-node.sh init                      # first server only
#   sudo K3S_TOKEN=... ./install-node.sh join https://192.168.4.80:6443
#   sudo K3S_TOKEN="$TOKEN" ./install-node.sh agent <server-url>
#
# FACTORY_AGENT_NODE=true makes the node an agent node (README "Agent nodes").
set -euo pipefail

K3S_VERSION="v1.37.2+k3s1"
GVISOR_RELEASE="20261214.0"
GVISOR_SHA512="0017f87e94d855d103158a2d506933ba9ea047010d3edeaba5c8e93a6813a18c5fdb0e9e6c98b9605d8e8377244a121a9937eb0aec4154b4fa6d3c3bef6c51fb"

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
MODE="${1:-}"
[[ "$(id -u)" == 0 ]] || {
	echo "run as root" >&2
	exit 2
}
case "${MODE}" in
init)
	K3S_SERVICE="k3s"
	;;
join | agent)
	SERVER="${2:?${MODE} needs the server URL}"
	if [[ -z "${K3S_TOKEN+x}" || -z "${K3S_TOKEN}" ]]; then
		echo "${MODE} needs K3S_TOKEN" >&2
		exit 2
	fi
	if [[ "${MODE}" == agent ]]; then
		K3S_SERVICE="k3s-agent"
	else
		K3S_SERVICE="k3s"
	fi
	;;
*)
	echo "usage: $0 init | join <server-url> | agent <server-url>" >&2
	exit 2
	;;
esac

install -m 0644 "${HERE}/99-factory.conf" /etc/sysctl.d/99-factory.conf
# Tailscale (node-1) sets src_valid_mark=1 whenever it manages iptables, which
# breaks Cilium's proxies (see 99-factory.conf). With netfilter mode off it
# leaves both alone; the tailnet itself still works.
if command -v tailscale >/dev/null && systemctl is-active --quiet tailscaled; then
	tailscale set --netfilter-mode=off
fi
sysctl --system >/dev/null
# KSM off, now and at every boot (factory-ksm.conf).
bash "${HERE}/ksm-off.sh"
# Cap Intel P-state turbo boost and set balance_power EPP (factory-thermal.conf).
bash "${HERE}/thermal-cap.sh"
# Override Dell FADT NO_ASPM and disable PCIe ASPM (factory-aspm.cfg).
bash "${HERE}/aspm-off.sh"
# Install Ubuntu 24.04 HWE kernel (takes effect on the next rolling reboot).
bash "${HERE}/hwe-kernel.sh"

# Hardware watchdog: load iTCO_wdt (Intel) or sp5100_tco (AMD) via a systemd
# oneshot (Ubuntu's versioned blacklist_linux_*.conf blocks systemd-modules-load)
# and arm systemd's 60 s runtime watchdog.
rm -f /etc/modules-load.d/factory-watchdog.conf
install -D -m 0755 "${HERE}/watchdog-load.sh" /usr/local/libexec/factory-watchdog-load.sh
install -D -m 0644 "${HERE}/factory-watchdog-load.service" /etc/systemd/system/factory-watchdog-load.service
install -D -m 0644 "${HERE}/factory-watchdog.conf" /etc/systemd/system.conf.d/factory-watchdog.conf
bash "${HERE}/watchdog-load.sh"

# Cap persistent journald disk usage at 500 MiB (factory-journald.conf).
install -D -m 0644 "${HERE}/factory-journald.conf" /etc/systemd/journald.conf.d/factory-journald.conf
systemctl restart systemd-journald

# Keep k3s messages out of /var/log/syslog (factory-rsyslog-k3s.conf). The check
# reads the rule together with the node's own configuration, so a rule that does
# not load never replaces the installed file. rsyslog's AppArmor profile lets it
# read a pipe, but no file in /tmp.
if [[ -d /etc/rsyslog.d ]] && command -v rsyslogd >/dev/null; then
	cat "${HERE}/factory-rsyslog-k3s.conf" /etc/rsyslog.conf | rsyslogd -N1 -f /dev/stdin
	install -m 0644 "${HERE}/factory-rsyslog-k3s.conf" /etc/rsyslog.d/10-factory-k3s.conf
	# Ubuntu's unit has no ExecReload, so this restarts rsyslog and reads the rule.
	if systemctl is-active --quiet rsyslog; then
		systemctl reload-or-restart rsyslog
	fi
fi

# Host firewall: only nodes, pods and the tailnet reach host ports. Rules that
# do not load must not replace the file that the next boot reads. That file
# includes the peers, so the check reads them too.
bash "${HERE}/firewall-peers.sh"
nft -c -f "${HERE}/factory-firewall.nft"
install -D -m 0644 "${HERE}/factory-firewall.nft" /etc/factory/firewall.nft
install -m 0644 "${HERE}/factory-firewall.service" /etc/systemd/system/factory-firewall.service
systemctl daemon-reload
systemctl enable --quiet factory-watchdog-load.service
systemctl enable --quiet factory-firewall
# reload swaps the rules in one transaction; restart would drop them first.
systemctl reload-or-restart factory-firewall
# rpcbind serves NFS, which no node uses.
systemctl disable --now --quiet rpcbind.socket rpcbind.service 2>/dev/null || true

# Stage the T3 units on the first server. The rollout starts the listener after
# GitOps applies and verifies the socket admission guard.
if [[ "${MODE}" == init ]]; then
	install -Dm755 "${HERE}/node-disk-gc.sh" /usr/local/libexec/node-disk-gc.sh
	install -m644 "${HERE}"/claude-scratch-gc.{service,timer} /etc/systemd/system/
	install -Dm755 "${HERE}/factory-netconsole-recv.py" /usr/local/libexec/factory-netconsole-recv.py
	install -m644 "${HERE}/factory-netconsole-recv.service" /etc/systemd/system/factory-netconsole-recv.service
	systemctl daemon-reload
	systemctl enable --now --quiet factory-netconsole-recv.service
	install -m644 "${HERE}"/scratch-{observer,lifecycle}.py /usr/local/libexec/
	install -d -o 1000 -m755 /var/lib/claude-scratch-gc{,/completed}
	install -Dm644 "${HERE}/scratch-hooks.json" /etc/claude-code/managed-settings.d/claude-scratch-gc.json
	# The delivery owner enables the timer after verifying hook delivery.
	bash "${HERE}/install-t3-socket.sh" --stage
else
	# Stream kernel logs from joining servers to the first server over UDP netconsole.
	netconsole_target_ip="${SERVER#https://}"
	netconsole_target_ip="${netconsole_target_ip#http://}"
	netconsole_target_ip="${netconsole_target_ip%%:*}"
	install -d -m 0755 /etc/factory
	printf 'NETCONSOLE_TARGET_IP=%s\n' "${netconsole_target_ip}" >/etc/factory/netconsole.env
	chmod 0644 /etc/factory/netconsole.env
	install -Dm755 "${HERE}/netconsole-setup.sh" /usr/local/libexec/netconsole-setup.sh
	install -m644 "${HERE}/factory-netconsole.service" /etc/systemd/system/factory-netconsole.service
	systemctl daemon-reload
	systemctl enable --now --quiet factory-netconsole.service
fi

# zram swap replaces the disk swap file (zram-generator.conf).
if ! dpkg -s systemd-zram-generator >/dev/null 2>&1; then
	apt-get update -qq
	DEBIAN_FRONTEND=noninteractive apt-get install -y -qq systemd-zram-generator
fi
install -m 0644 "${HERE}/zram-generator.conf" /etc/systemd/zram-generator.conf
systemctl daemon-reload
# The setup unit waits for /dev/zram0, which loading the module creates.
modprobe zram
[[ -e /dev/zram0 ]] || cat /sys/class/zram-control/hot_add >/dev/null
# Sets up and enables zram0, or does nothing when it is already swap.
systemctl start dev-zram0.swap
if grep -q '^/swap.img ' /proc/swaps; then
	swapoff /swap.img
fi
sed -i 's|^/swap.img|#/swap.img|' /etc/fstab
rm -f /swap.img

# gVisor, at the release Agent Substrate's SandboxConfig pins.
# runsc execs its sentry and helpers from gvisor-bin/ beside its own binary.
tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT
curl -fsSL -o "${tmp}/install.sh" "https://raw.githubusercontent.com/k3s-io/k3s/${K3S_VERSION}/install.sh"
echo "ed01f89fd977bf20ac1516bbebf8370bf3ddbaa55dac8aba610956a4c78cc00b  ${tmp}/install.sh" | sha256sum -c --quiet
if [[ "$(/usr/local/bin/runsc --version 2>/dev/null | head -1)" != *"release-${GVISOR_RELEASE}"* ||
	! -x /usr/local/bin/gvisor-bin/gvisor_sentry ]]; then
	curl -fsSL -o "${tmp}/gvisor.tar.zstd" \
		"https://storage.googleapis.com/gvisor/releases/release/${GVISOR_RELEASE}/x86_64/gvisor.tar.zstd"
	echo "${GVISOR_SHA512}  ${tmp}/gvisor.tar.zstd" | sha512sum -c --quiet
	mkdir "${tmp}/x"
	tar --zstd -xf "${tmp}/gvisor.tar.zstd" -C "${tmp}/x"
	rm -rf /usr/local/bin/gvisor-bin
	cp -a "${tmp}/x/gvisor-bin" /usr/local/bin/gvisor-bin
	install -m 0755 "${tmp}/x/runsc" "${tmp}/x/containerd-shim-runsc-v1" /usr/local/bin/
fi

install -d -m 0755 /etc/rancher/k3s /var/lib/rancher/k3s/agent/etc/containerd/config-v3.toml.d
K3S_SERVICE="${K3S_SERVICE}" bash "${HERE}/cap-ate.sh"
if [[ "${MODE}" == agent ]]; then
	install -m 0600 "${HERE}/k3s-agent-config.yaml" /etc/rancher/k3s/config.yaml
else
	install -d -m 0700 /var/log/k3s-audit
	install -m 0600 "${HERE}/audit-policy.yaml" /etc/rancher/k3s/audit-policy.yaml
	install -m 0600 "${HERE}/k3s-config.yaml" /etc/rancher/k3s/config.yaml
	install -m 0644 "${HERE}/authentication-config.yaml" /etc/rancher/k3s/authentication-config.yaml
	install -m 0644 "${HERE}/pod-security.yaml" /etc/rancher/k3s/pod-security.yaml
fi
install -m 0644 "${HERE}/registries.yaml" /etc/rancher/k3s/registries.yaml
# Agent nodes (README "Agent nodes"): the node label comes from a drop-in,
# so config.yaml stays the same on every node. k3s reads it only when the
# node registers.
install -d -m 0755 /etc/rancher/k3s/config.yaml.d
if [[ "${FACTORY_AGENT_NODE:-false}" == true ]]; then
	install -m 0600 "${HERE}/k3s-agent-pool.yaml" /etc/rancher/k3s/config.yaml.d/50-agent-pool.yaml
else
	rm -f /etc/rancher/k3s/config.yaml.d/50-agent-pool.yaml
fi
if [[ "${FACTORY_STORAGE_NODE:-false}" == true ]]; then
	install -m 0600 "${HERE}/k3s-storage-pool.yaml" /etc/rancher/k3s/config.yaml.d/50-storage-pool.yaml
else
	rm -f /etc/rancher/k3s/config.yaml.d/50-storage-pool.yaml
fi
# The first server is the operator workstation node.
if [[ "${MODE}" == init ]]; then
	install -m 0600 "${HERE}/k3s-workstation-pool.yaml" /etc/rancher/k3s/config.yaml.d/50-workstation-pool.yaml
else
	rm -f /etc/rancher/k3s/config.yaml.d/50-workstation-pool.yaml
fi
# A drop-in, not a config-v3.toml.tmpl, so k3s's generated config stays whole.
rm -f /var/lib/rancher/k3s/agent/etc/containerd/config-v3.toml.tmpl
install -m 0644 "${HERE}/containerd-runsc.toml" \
	/var/lib/rancher/k3s/agent/etc/containerd/config-v3.toml.d/runsc.toml
# The kubelet and k3s read these at start; the install below restarts k3s.
install -D -m 0644 "${HERE}/kubelet-swap.conf" \
	/var/lib/rancher/k3s/agent/etc/kubelet.conf.d/50-swap.conf
install -D -m 0644 "${HERE}/k3s-gogc.conf" "/etc/systemd/system/${K3S_SERVICE}.service.d/10-gogc.conf"
# Stage the optional IO policy until the device and baseline are verified.
install -D -m 0644 "${HERE}/k3s-io.conf" "/etc/systemd/system/${K3S_SERVICE}.service.d/30-io.conf.disabled"
systemctl daemon-reload

# The install script is taken from the pinned release tag, not get.k3s.io.
# It restarts k3s only when the binary, unit or env file changed; k3s reads
# config.yaml and registries.yaml only at start, so a rerun forces the restart.
if [[ "${MODE}" == init ]]; then
	INSTALL_K3S_VERSION="${K3S_VERSION}" INSTALL_K3S_FORCE_RESTART=true \
		sh "${tmp}/install.sh" server --cluster-init
elif [[ "${MODE}" == join ]]; then
	INSTALL_K3S_VERSION="${K3S_VERSION}" INSTALL_K3S_FORCE_RESTART=true \
		K3S_TOKEN="${K3S_TOKEN}" sh "${tmp}/install.sh" server --server "${SERVER}"
else
	INSTALL_K3S_VERSION="${K3S_VERSION}" INSTALL_K3S_FORCE_RESTART=true \
		K3S_TOKEN="${K3S_TOKEN}" sh "${tmp}/install.sh" agent --server "${SERVER}"
fi
