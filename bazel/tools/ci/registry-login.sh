#!/usr/bin/env bash
# Log in to a container registry, with retries.
#
# Usage: printf '%s\n' "$TOKEN" | registry-login.sh <registry> <username>
#
# During the GitHub incident of 2026-12-02, `docker login ghcr.io` failed with
# `Get "https://ghcr.io/v2/": EOF` before any build (pr-checks invocations
# e12f41fc, ec74ffd3 and afaab174). A failed attempt waits and tries again.
# After the last attempt the script fails, so the run still stops.
set -euo pipefail

if [ "$#" -ne 2 ]; then
	echo "usage: registry-login.sh <registry> <username> (password on stdin)" >&2
	exit 2
fi
registry="$1"
username="$2"
password="$(cat)"

# Seconds to wait before each retry. Tests set 0s.
read -r -a delays <<<"${REGISTRY_LOGIN_DELAYS:-5 15 30 60}"

attempt=1
while true; do
	if printf '%s\n' "$password" | docker login "$registry" -u "$username" --password-stdin; then
		exit 0
	fi
	if [ "$attempt" -gt "${#delays[@]}" ]; then
		echo "docker login $registry failed after $attempt attempts" >&2
		exit 1
	fi
	delay="${delays[$((attempt - 1))]}"
	echo "docker login $registry failed (attempt $attempt); retrying in ${delay}s" >&2
	sleep "$delay"
	attempt=$((attempt + 1))
done
