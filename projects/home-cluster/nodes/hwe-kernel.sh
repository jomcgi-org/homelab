#!/usr/bin/env bash
# Install the Ubuntu 24.04 HWE kernel metapackage on this node so nodes move
# past the GA 6.8 kernel series (which exhibited silent lockups and r8169 TX
# hangs on 6.8.0-155). Does not reboot; reboot one server at a time after the
# other two servers are Ready.
#
# Run as root:
#
#   sudo ./hwe-kernel.sh
#
# Idempotent. DPKG_QUERY_BIN, APT_GET_BIN and UNAME_R are for tests.
set -euo pipefail

HWE_PACKAGE="${HWE_PACKAGE:-linux-generic-hwe-24.04}"
DPKG_QUERY_BIN="${DPKG_QUERY_BIN:-dpkg-query}"
APT_GET_BIN="${APT_GET_BIN:-apt-get}"
UNAME_R="${UNAME_R:-$(uname -r)}"

installed_status="$("${DPKG_QUERY_BIN}" -W -f='${Status}' "${HWE_PACKAGE}" 2>/dev/null || true)"
if [[ "${installed_status}" != "install ok installed" ]]; then
	"${APT_GET_BIN}" -o DPkg::Lock::Timeout=120 update -qq
	DEBIAN_FRONTEND=noninteractive "${APT_GET_BIN}" -o DPkg::Lock::Timeout=120 install -y -qq "${HWE_PACKAGE}"
	echo "hwe-kernel: installed ${HWE_PACKAGE}"
else
	echo "hwe-kernel: ${HWE_PACKAGE} already installed"
fi

if [[ "${UNAME_R}" == 6.8.* ]]; then
	echo "hwe-kernel: running GA kernel ${UNAME_R}; reboot required for HWE kernel to take effect"
else
	echo "hwe-kernel: running non-GA kernel ${UNAME_R}"
fi
