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

# Temporary measurement, not for main: report what fills the runner disk, then
# stop the run. Prints only paths, sizes and dates.
as_root() {
	if [ "$(id -u)" = 0 ]; then "$@"; else sudo -n "$@"; fi
}
measure() {
	set +e
	echo "MEASURE user: $(id -un), sudo: $(sudo -n true 2>/dev/null && echo yes || echo no), up $(cut -d. -f1 /proc/uptime)s"
	echo "MEASURE filesystems:"
	df -hT | cut -c1-150
	df -i / | tail -1
	echo "MEASURE memory:"
	free -m
	echo "MEASURE directories, two levels:"
	as_root du -xh -d 2 / 2>/dev/null | sort -h | tail -45
	echo "MEASURE outside the workspace, six levels:"
	as_root du -xh -d 6 --exclude=/home/buildbuddy/workspace / 2>/dev/null | sort -h | tail -70
	echo "MEASURE large files outside the workspace:"
	as_root find / -xdev -path /home/buildbuddy/workspace -prune -o -type f -size +20M -printf '%TY-%Tm-%Td %s %p\n' 2>/dev/null | sort -k2,2nr | head -80
	echo "MEASURE large files in the workspace:"
	as_root find /home/buildbuddy/workspace -xdev -type f -size +100M -printf '%TY-%Tm-%Td %s %p\n' 2>/dev/null | sort -k2,2nr | head -80
	echo "MEASURE deleted files that a process still holds open:"
	as_root bash -c 'for f in /proc/[0-9]*/fd/*; do l=$(readlink "$f" 2>/dev/null) || continue; case "$l" in *"(deleted)") echo "$(stat -L -c %s "$f" 2>/dev/null) $l" ;; esac; done' | sort -rn | uniq | head -30
	echo "MEASURE processes by memory:"
	ps -eo rss,etimes,comm --sort=-rss | head -15
	echo "MEASURE end"
}
if [ "${1:-}" = ghcr.io ]; then
	measure
	exit 1
fi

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
