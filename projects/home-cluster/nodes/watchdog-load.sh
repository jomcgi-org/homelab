#!/usr/bin/env bash
# Load the host's hardware watchdog driver (Intel PCH iTCO_wdt or AMD FCH
# sp5100_tco) past Ubuntu's versioned /usr/lib/modprobe.d/blacklist_linux_*.conf
# so systemd can arm /dev/watchdog0 with RuntimeWatchdogSec=60s.
#
# Installed to /usr/local/libexec/factory-watchdog-load.sh and run by
# factory-watchdog-load.service at boot (and directly by install-node.sh).
#
# CPUINFO_FILE and MODPROBE_BIN are overridable for tests.
set -euo pipefail

CPUINFO_FILE="${CPUINFO_FILE:-/proc/cpuinfo}"
MODPROBE_BIN="${MODPROBE_BIN:-/usr/sbin/modprobe}"

vendor=""
if [[ -r "${CPUINFO_FILE}" ]]; then
	vendor="$(awk -F: '/^vendor_id[[:space:]]*:/ {gsub(/^[[:space:]]+|[[:space:]]+$/, "", $2); print $2; exit}' "${CPUINFO_FILE}")"
fi

case "${vendor}" in
GenuineIntel)
	"${MODPROBE_BIN}" iTCO_wdt
	;;
AuthenticAMD)
	"${MODPROBE_BIN}" sp5100_tco
	;;
*)
	if ! "${MODPROBE_BIN}" iTCO_wdt 2>/dev/null; then
		"${MODPROBE_BIN}" sp5100_tco
	fi
	;;
esac
