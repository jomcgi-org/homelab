#!/usr/bin/env bash
# Disable PCIe ASPM on this node by overriding Dell's ACPI FADT NO_ASPM flag
# and selecting the performance policy (ASPM disabled on all links).
#
# Run as root from this directory (install-node.sh runs it; run it alone to
# change only GRUB ASPM settings):
#
#   sudo ./aspm-off.sh
#
# Idempotent. Installs factory-aspm.cfg to /etc/default/grub.d/99-factory-aspm.cfg
# and runs update-grub when the drop-in changes. Takes effect after a reboot.
# To undo: delete /etc/default/grub.d/99-factory-aspm.cfg, run sudo update-grub,
# and reboot.
#
# GRUB_D_DIR, UPDATE_GRUB_BIN and PROC_CMDLINE are for the test.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
GRUB_D_DIR="${GRUB_D_DIR:-/etc/default/grub.d}"
UPDATE_GRUB_BIN="${UPDATE_GRUB_BIN:-update-grub}"
PROC_CMDLINE="${PROC_CMDLINE:-/proc/cmdline}"

src="${HERE}/factory-aspm.cfg"
dst="${GRUB_D_DIR}/99-factory-aspm.cfg"

changed=false
if [[ ! -f "${dst}" ]] || ! cmp -s "${src}" "${dst}"; then
	install -D -m 0644 "${src}" "${dst}"
	changed=true
fi

if [[ "${changed}" == true ]]; then
	if command -v "${UPDATE_GRUB_BIN}" >/dev/null 2>&1; then
		"${UPDATE_GRUB_BIN}"
		echo "aspm-off: installed ${dst} and updated GRUB config"
	else
		echo "aspm-off: installed ${dst} (${UPDATE_GRUB_BIN} not found: skipped GRUB rebuild)"
	fi
else
	echo "aspm-off: ${dst} already up to date"
fi

if [[ -r "${PROC_CMDLINE}" ]] &&
	grep -qw 'pcie_aspm=force' "${PROC_CMDLINE}" &&
	grep -qw 'pcie_aspm.policy=performance' "${PROC_CMDLINE}"; then
	echo "aspm-off: active in ${PROC_CMDLINE}"
else
	echo "aspm-off: reboot required for pcie_aspm=force pcie_aspm.policy=performance to take effect"
fi
