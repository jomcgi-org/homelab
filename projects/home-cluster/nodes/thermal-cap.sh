#!/usr/bin/env bash
# Cap Intel P-state turbo boost and set balance_power EPP on this node now and
# at every boot. Run as root from this directory (install-node.sh runs it; run
# it alone to change only thermal settings):
#
#   sudo ./thermal-cap.sh
#
# Idempotent. It installs factory-thermal.conf for systemd-tmpfiles, writes 75
# to /sys/devices/system/cpu/intel_pstate/max_perf_pct, and writes balance_power
# to each CPU's energy_performance_preference.
# To undo: delete /etc/tmpfiles.d/factory-thermal.conf, write 100 to
# /sys/devices/system/cpu/intel_pstate/max_perf_pct, and write
# balance_performance to /sys/devices/system/cpu/cpu*/cpufreq/energy_performance_preference.
#
# INTEL_PSTATE_MAX_PERF, CPUFREQ_EPP_GLOB and TMPFILES_DIR are for the test.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
MAX_PERF_PCT="${MAX_PERF_PCT:-75}"
EPP_TARGET="${EPP_TARGET:-balance_power}"
INTEL_PSTATE_MAX_PERF="${INTEL_PSTATE_MAX_PERF:-/sys/devices/system/cpu/intel_pstate/max_perf_pct}"
CPUFREQ_EPP_GLOB="${CPUFREQ_EPP_GLOB:-/sys/devices/system/cpu/cpu*/cpufreq/energy_performance_preference}"
TMPFILES_DIR="${TMPFILES_DIR:-/etc/tmpfiles.d}"

install -D -m 0644 "${HERE}/factory-thermal.conf" "${TMPFILES_DIR}/factory-thermal.conf"

if [[ ! -e "${INTEL_PSTATE_MAX_PERF}" ]]; then
	echo "thermal-cap: ${INTEL_PSTATE_MAX_PERF} does not exist (non-intel_pstate host): installed boot config only"
	exit 0
fi

before="$(<"${INTEL_PSTATE_MAX_PERF}")"
if [[ "${before}" != "${MAX_PERF_PCT}" ]]; then
	echo "${MAX_PERF_PCT}" >"${INTEL_PSTATE_MAX_PERF}"
fi
after="$(<"${INTEL_PSTATE_MAX_PERF}")"
if [[ "${after}" != "${MAX_PERF_PCT}" ]]; then
	echo "thermal-cap: ${INTEL_PSTATE_MAX_PERF} is ${after}, not ${MAX_PERF_PCT}" >&2
	exit 1
fi

epp_count=0
shopt -s nullglob
for epp_file in ${CPUFREQ_EPP_GLOB}; do
	if [[ "$(<"${epp_file}")" != "${EPP_TARGET}" ]]; then
		echo "${EPP_TARGET}" >"${epp_file}"
	fi
	epp_count=$((epp_count + 1))
done
shopt -u nullglob

echo "thermal-cap: max_perf_pct was ${before}, is ${after}; epp=${EPP_TARGET} (${epp_count} cpus); ${TMPFILES_DIR}/factory-thermal.conf keeps it at boot"
