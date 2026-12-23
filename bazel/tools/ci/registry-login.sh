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

# Temporary measurement, not for main: report which cached repositories are in
# use, then stop the run. Prints only paths, sizes and dates.
as_root() {
	if [ "$(id -u)" = 0 ]; then "$@"; else sudo -n "$@"; fi
}
measure() {
	set +e
	local ob=/home/buildbuddy/workspace/output-base rc=/home/buildbuddy/.cache/bazel/repository_cache
	echo "MEASURE up $(cut -d. -f1 /proc/uptime)s, $(df -h / | tail -1)"
	echo "MEASURE cache totals:"
	du -sm "$rc" "$rc"/* 2>/dev/null
	find "$ob/external" -maxdepth 1 -type l -printf '%f %l\n' 2>/dev/null >/tmp/links.txt
	echo "MEASURE external entries: $(find "$ob/external" -maxdepth 1 -mindepth 1 -type d | wc -l) directories, $(wc -l </tmp/links.txt) links, $(grep -c repository_cache/contents /tmp/links.txt) links into the cache"
	head -3 /tmp/links.txt
	awk '/repository_cache\/contents/ {print $2}' /tmp/links.txt | sort -u >/tmp/used.txt
	find "$rc/contents" -maxdepth 2 -mindepth 2 -type d 2>/dev/null | sort >/tmp/all.txt
	echo "MEASURE cached repositories: $(wc -l </tmp/all.txt), used by a link: $(comm -12 /tmp/used.txt /tmp/all.txt | wc -l)"
	xargs -a /tmp/all.txt -d '\n' du -sm 2>/dev/null >/tmp/sizes.txt
	awk 'NR==FNR {used[$1]=1; next} {k = ($2 in used) ? "used" : "unused"; n[k]++; mb[k]+=$1} END {for (k in n) print "MEASURE", k, n[k], "repositories,", mb[k], "MB"}' /tmp/used.txt /tmp/sizes.txt
	echo "MEASURE largest cached repositories (MB, used, last use, name or content):"
	sort -rn /tmp/sizes.txt | head -70 | while read -r mb dir; do
		if grep -qxF "$dir" /tmp/used.txt; then
			echo "$mb used $(grep -F " $dir" /tmp/links.txt | head -2 | awk '{print $1}' | tr '\n' ' ')"
		else
			echo "$mb unused $(stat -c %y "$dir".recorded_inputs 2>/dev/null | cut -c1-16) $(find "$dir" -maxdepth 1 -mindepth 1 -printf '%f\n' | sort | head -6 | tr '\n' ' ')"
		fi
	done
	echo "MEASURE last use of cached repositories, by day:"
	find "$rc/contents" -maxdepth 2 -name '*.recorded_inputs' -printf '%TY-%Tm-%Td\n' 2>/dev/null | sort | uniq -c
	echo "MEASURE downloads by day (MB):"
	find "$rc/content_addressable" -type f -name file -printf '%TY-%Tm-%Td %s\n' | awk '{n[$1]++; b[$1]+=$2} END {for (d in n) print d, n[d], int(b[d]/1e6)}' | sort
	echo "MEASURE docker:"
	as_root docker system df 2>/dev/null
	as_root docker images --all --format '{{.Repository}}:{{.Tag}} {{.ID}} {{.Size}} {{.CreatedSince}}' 2>/dev/null | head -60
	as_root docker ps --all --format '{{.Image}} {{.Status}}' 2>/dev/null | head
	echo "MEASURE external directories over 40 MB:"
	du -xm -d 1 "$ob/external" 2>/dev/null | sort -rn | awk '$1 >= 40' | head -90
	echo "MEASURE runner home:"
	du -xm -d 4 /home/buildbuddy/workspace/.home 2>/dev/null | sort -rn | head -30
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
