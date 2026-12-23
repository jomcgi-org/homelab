#!/usr/bin/env bash
set -euo pipefail
cd projects/home-cluster/nodes
for arg in audit-policy-file=/etc/rancher/k3s/audit-policy.yaml audit-log-path=/var/log/k3s-audit/audit.log audit-log-maxsize=50 audit-log-maxbackup=4 audit-log-maxage=7 pod-max-pids=4096; do
	grep -Fq "\"$arg\"" k3s-config.yaml
done
grep -Fq 'level: Metadata' audit-policy.yaml
grep -Fq '"pod-max-pids=4096"' k3s-agent-config.yaml
for asset in audit-policy.yaml cap-ate.sh k3s-agent-config.yaml; do
	grep -Fq "$asset" install-node.sh
	grep -Fq "$asset" bootstrap-nodes.sh
done
grep -Fq 'fallocate -l "$size"' cap-ate.sh
grep -Fq 'ATE_IMAGE_GIB' cap-ate.sh
grep -Fq 'losetup -c' cap-ate.sh
grep -Fq 'resize2fs' cap-ate.sh
grep -Fq 'RequiresMountsFor=' cap-ate.sh
grep -Fq 'ext4 loop,discard' cap-ate.sh
# Every bootstrap mode (init, join server, join agent) must execute the checked local download.
awk '/^[[:space:]]*echo "[a-f0-9]+  .*install.sh.*sha256sum -c/ {checked=1}
	index($0, "sh \"${tmp}/install.sh\" server") {if (!checked) exit 1; servers++}
	index($0, "sh \"${tmp}/install.sh\" agent") {if (!checked) exit 1; agents++}
	END {if (servers != 2 || agents != 1) exit 1}' install-node.sh
