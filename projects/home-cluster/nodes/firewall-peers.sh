#!/usr/bin/env bash
# Write or remove /etc/factory/firewall-peers.d/10-agents.nft from a comma- or
# space-separated list of peer IPv4 addresses.
#
# Reads FACTORY_EXTRA_NODE_IPS when set (even empty, which removes the drop-in),
# otherwise reads ${PEERS_INPUT_FILE:-<script-dir>/extra-node-ips} if present.
# If neither is supplied, leaves any existing drop-in untouched.
#
# Run as root (install-node.sh invokes it before reloading factory-firewall):
#   sudo FACTORY_EXTRA_NODE_IPS="198.51.100.10,198.51.100.11" ./firewall-peers.sh
#
# PEERS_DIR and PEERS_INPUT_FILE are overridable for tests.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PEERS_DIR="${PEERS_DIR:-/etc/factory/firewall-peers.d}"
PEERS_FILE="${PEERS_DIR}/10-agents.nft"
PEERS_INPUT_FILE="${PEERS_INPUT_FILE:-${HERE}/extra-node-ips}"

if [[ -n "${FACTORY_EXTRA_NODE_IPS+x}" ]]; then
	EXTRA_IPS="${FACTORY_EXTRA_NODE_IPS}"
elif [[ -f "${PEERS_INPUT_FILE}" ]]; then
	EXTRA_IPS="$(<"${PEERS_INPUT_FILE}")"
else
	exit 0
fi

if [[ -z "${EXTRA_IPS//[,[:space:]]/}" ]]; then
	rm -f "${PEERS_FILE}"
	exit 0
fi

formatted="$(
	python3 - "${EXTRA_IPS}" <<'PY'
import ipaddress
import re
import sys

raw = sys.argv[1]
tokens = [tok for tok in re.split(r"[\s,]+", raw.strip()) if tok]
seen = []
for tok in tokens:
    ip = str(ipaddress.IPv4Address(tok))
    if ip not in seen:
        seen.append(ip)
print(", ".join(seen))
PY
)"

install -d -m 0755 "${PEERS_DIR}"
printf 'add element inet factory_fw agents { %s }\n' "${formatted}" >"${PEERS_FILE}"
chmod 0644 "${PEERS_FILE}"
