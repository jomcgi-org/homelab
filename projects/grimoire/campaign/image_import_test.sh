#!/usr/bin/env bash
# Unpack the campaign image and run its entrypoint twice: with --check, which
# imports the FastAPI application with private chat on and prints its route
# paths, and with "jobs --help", which lists the worker commands.
set -euo pipefail

layout="$1"
jq_bin="$2"
root="$TEST_TMPDIR/rootfs"
mkdir "$root"
manifest=$("$jq_bin" -r '.manifests[0].digest | split(":")[1]' "$layout/index.json")
manifest="$layout/blobs/sha256/$manifest"
while IFS= read -r layer; do
	tar -xf "$layout/blobs/sha256/$layer" -C "$root"
done < <("$jq_bin" -r '.layers[].digest | split(":")[1]' "$manifest")

config=$("$jq_bin" -r '.config.digest | split(":")[1]' "$manifest")
config="$layout/blobs/sha256/$config"
mapfile -t image_env < <("$jq_bin" -r '.config.Env[]' "$config")
mapfile -t entrypoint < <("$jq_bin" -r '.config.Entrypoint[]' "$config")
touch "$root/dev/null" "$root/dev/urandom"

# The image's own environment and entrypoint, with no database or key set.
# The root is read-only, as in the pod. The runner's user namespace maps one
# uid, so the check runs as that namespace's root and not as uid 65532.
run() {
	unshare -Urmpf bash -euc '
		root=$1
		shift
		mount --bind "$root" "$root"
		mount -o remount,bind,ro "$root"
		mount --bind /dev/null "$root/dev/null"
		mount --bind /dev/urandom "$root/dev/urandom"
		mount -t proc proc "$root/proc"
		exec /usr/sbin/chroot "$root" /usr/bin/env -i "$@"
	' bash "$root" "${image_env[@]}" GRIMOIRE_CHAT_ENABLED=true "${entrypoint[@]}" "$@"
}

run --check >"$TEST_TMPDIR/routes"
cat "$TEST_TMPDIR/routes"
# The campaign API, the private chat (grimoire_chat), and the friends bundle.
for path in \
	/api/grimoire/lobby \
	/api/grimoire/campaigns \
	/api/grimoire/feedback \
	/internal/grimoire-chat/session \
	/grimoire; do
	grep -Fxq "$path" "$TEST_TMPDIR/routes"
done

run jobs --help >"$TEST_TMPDIR/jobs"
cat "$TEST_TMPDIR/jobs"
for command in grimoire-embed-play grimoire-load-chunks grimoire-extract-facts; do
	grep -Fq "$command" "$TEST_TMPDIR/jobs"
done
