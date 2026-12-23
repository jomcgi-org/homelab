#!/usr/bin/env bash
# release_boot.sh INSTALL RELEASE_TAR OUTPUT_MARKER [PORT [HEALTH_PATH]]
# The caller sets the release's listener environment. Probe localhost:8080/healthz
# by default. RELEASE_TAR contains a single release under opt/<release name>.
set -euo pipefail

work="$(mktemp -d)"
# shellcheck disable=SC2329 # Called by the EXIT trap.
cleanup() {
	if [[ -n ${pid:-} ]]; then
		kill "$pid" 2>/dev/null || true
		wait "$pid" || true
	fi
	rm -rf "$work"
}
trap cleanup EXIT

cp -RL "$(dirname "$1")"/. "$work/otp/"
"$work/otp/Install" -minimal "$work/otp" >/dev/null
tar -xf "$2" -C "$work"
export PATH="$work/otp/bin:$PATH" HOME="$work"
export RELEASE_TMP="$work/reltmp" RELEASE_DISTRIBUTION=none LANG=C.UTF-8
mkdir -p "$RELEASE_TMP"
releases=("$work"/opt/*)
release="${releases[0]}"
"$release/bin/${release##*/}" start &
pid=$!

port="${4:-8080}"
probe() {
	exec 3<>"/dev/tcp/127.0.0.1/$port" || return 1
	printf 'GET %s HTTP/1.0\r\nHost: localhost\r\n\r\n' "$1" >&3
	read -r -t 2 _ status _ <&3 && [[ $status = 200 ]]
}
for _ in {1..30}; do
	kill -0 "$pid" || break
	if (probe "${5:-/healthz}") 2>/dev/null; then
		echo "healthz_status=200" >"$3"
		exit 0
	fi
	sleep 1
done
echo "Release failed its HTTP readiness check on port $port" >&2
exit 1
