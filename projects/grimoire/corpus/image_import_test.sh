#!/usr/bin/env bash
# Unpack the corpus image and run its entrypoint with --check, which imports
# the FastAPI application and prints its route paths.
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
unshare -Urmpf bash -euc '
	root=$1
	shift
	mount --bind "$root" "$root"
	mount -o remount,bind,ro "$root"
	mount --bind /dev/null "$root/dev/null"
	mount --bind /dev/urandom "$root/dev/urandom"
	mount -t proc proc "$root/proc"
	exec /usr/sbin/chroot "$root" /usr/bin/env -i "$@"
' bash "$root" "${image_env[@]}" "${entrypoint[@]}" --check >"$TEST_TMPDIR/routes"

cat "$TEST_TMPDIR/routes"
for path in \
	/api/grimoire/admission \
	/api/grimoire/books \
	'/api/grimoire/chunks/{chunk_id}' \
	/api/grimoire/search; do
	grep -Fxq "$path" "$TEST_TMPDIR/routes"
done
