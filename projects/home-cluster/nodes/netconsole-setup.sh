#!/usr/bin/env bash
# Stream kernel messages from a joining server to the first server over UDP
# netconsole so panics, lockups, MCEs and NIC watchdog resets survive silent
# host freezes.
#
# Run as root (factory-netconsole.service runs it at boot; install-node.sh
# writes /etc/factory/netconsole.env on joining servers):
#
#   sudo NETCONSOLE_TARGET_IP=<first-server-ip> ./netconsole-setup.sh
#
# Idempotent. Skips loading when this host owns NETCONSOLE_TARGET_IP.
# NETCONSOLE_ENV_FILE, IP_BIN, PING_BIN, MODPROBE_BIN, DMESG_BIN and
# NETCONSOLE_PARAM_FILE are for tests.
set -euo pipefail

NETCONSOLE_ENV_FILE="${NETCONSOLE_ENV_FILE:-/etc/factory/netconsole.env}"
if [[ -z "${NETCONSOLE_TARGET_IP:-}" && -r "${NETCONSOLE_ENV_FILE}" ]]; then
	# shellcheck source=/dev/null
	. "${NETCONSOLE_ENV_FILE}"
fi

TARGET_IP="${NETCONSOLE_TARGET_IP:?set NETCONSOLE_TARGET_IP or populate ${NETCONSOLE_ENV_FILE}}"
TARGET_PORT="${NETCONSOLE_TARGET_PORT:-6666}"
LOCAL_PORT="${NETCONSOLE_LOCAL_PORT:-6665}"
CONSOLE_LOGLEVEL="${NETCONSOLE_LOGLEVEL:-6}"
WAIT_SECONDS="${NETCONSOLE_WAIT_SECONDS:-30}"

IP_BIN="${IP_BIN:-ip}"
PING_BIN="${PING_BIN:-ping}"
MODPROBE_BIN="${MODPROBE_BIN:-modprobe}"
DMESG_BIN="${DMESG_BIN:-dmesg}"
SLEEP_BIN="${SLEEP_BIN:-sleep}"
NETCONSOLE_PARAM_FILE="${NETCONSOLE_PARAM_FILE:-/sys/module/netconsole/parameters/netconsole}"

route_line=""
for ((attempt = 0; attempt <= WAIT_SECONDS; attempt++)); do
	route_line="$("${IP_BIN}" -o route get "${TARGET_IP}" 2>/dev/null | head -n 1 || true)"
	if [[ -n "${route_line}" ]]; then
		break
	fi
	if ((attempt < WAIT_SECONDS)); then
		"${SLEEP_BIN}" 1
	fi
done
if [[ -z "${route_line}" ]]; then
	echo "netconsole-setup: no route to ${TARGET_IP} after ${WAIT_SECONDS}s" >&2
	exit 1
fi

iface="$(awk '{for (i=1; i<=NF; i++) if ($i == "dev") {print $(i+1); exit}}' <<<"${route_line}")"
src_ip="$(awk '{for (i=1; i<=NF; i++) if ($i == "src") {print $(i+1); exit}}' <<<"${route_line}")"

if [[ -z "${iface}" || -z "${src_ip}" ]]; then
	echo "netconsole-setup: could not parse dev/src from route: ${route_line}" >&2
	exit 1
fi

if [[ "${src_ip}" == "${TARGET_IP}" || "${iface}" == "lo" ]]; then
	echo "netconsole-setup: this host owns ${TARGET_IP}; skipping sender"
	exit 0
fi

resolve_mac() {
	"${IP_BIN}" neigh show "${TARGET_IP}" dev "${iface}" 2>/dev/null |
		awk '{for (i=1; i<=NF; i++) if ($i == "lladdr") {print $(i+1); exit}}'
}

target_mac="${NETCONSOLE_TARGET_MAC:-$(resolve_mac || true)}"
if [[ -z "${target_mac}" ]]; then
	"${PING_BIN}" -c 1 -W 1 "${TARGET_IP}" >/dev/null 2>&1 || true
	target_mac="$(resolve_mac || true)"
fi
if [[ -z "${target_mac}" ]]; then
	echo "netconsole-setup: could not resolve neighbor MAC for ${TARGET_IP} on ${iface}" >&2
	exit 1
fi

# Raise console_loglevel so KERN_WARNING (4, e.g. NETDEV WATCHDOG) and
# KERN_NOTICE (5) stream over netconsole alongside errors and panics.
"${DMESG_BIN}" -n "${CONSOLE_LOGLEVEL}"

desired="+${LOCAL_PORT}@${src_ip}/${iface},${TARGET_PORT}@${TARGET_IP}/${target_mac}"
if [[ -r "${NETCONSOLE_PARAM_FILE}" ]] && [[ "$(<"${NETCONSOLE_PARAM_FILE}")" == "${desired}" ]]; then
	echo "netconsole-setup: already active (${desired})"
	exit 0
fi

"${MODPROBE_BIN}" -r netconsole 2>/dev/null || true
"${MODPROBE_BIN}" netconsole "netconsole=${desired}"
echo "netconsole-setup: enabled (${desired}, loglevel=${CONSOLE_LOGLEVEL})"
