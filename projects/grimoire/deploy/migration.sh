#!/bin/sh
# Reads the newest complete Grimoire migration run from the private R2 bucket.
# The hub job grimoire-migration-dump writes each run under
# R2_BUCKET/MIGRATION_PREFIX<run id>/ and writes its SHA256SUMS last, so a run
# with SHA256SUMS is complete (projects/monolith/grimoire/migration.py at tag
# hub-final).
#
#   migration.sh fetch DIR  copies the restore inputs to DIR and checks them
#   migration.sh check      checks every object of the run against SHA256SUMS
#   migration.sh copy       copies the run's objects/ to GARAGE_BUCKET under
#                           their original keys and checks each copy
#
# rclone reads the remote R2 from the RCLONE_CONFIG_R2_* variables, and copy
# reads the remote GARAGE from the RCLONE_CONFIG_GARAGE_* variables.
set -eu
: "${R2_BUCKET:?}" "${MIGRATION_PREFIX:?}"
run() { rclone --config /dev/null "$@"; }
root="R2:$R2_BUCKET/$MIGRATION_PREFIX"

# Run ids are UTC timestamps, so the last one in sort order is the newest.
# A failed listing stops the script here.
listing=$(run lsf --recursive --max-depth 2 --files-only --include '/*/SHA256SUMS' "$root")
latest=$(printf '%s\n' "$listing" | grep -E '^[0-9]{8}T[0-9]{6}Z/SHA256SUMS$' | sort | tail -n 1)
if [ -z "$latest" ]; then
	echo "no complete run under $root" >&2
	exit 1
fi
id=${latest%/SHA256SUMS}
echo "run $MIGRATION_PREFIX$id"

case "${1:-}" in
fetch)
	dir=${2:?usage: migration.sh fetch DIR}
	for name in SHA256SUMS grimoire.dump vector.metadata source.inventory; do
		run copyto "$root$id/$name" "$dir/$name"
	done
	cd "$dir"
	grep -E '^[0-9a-f]{64}  (grimoire\.dump|vector\.metadata|source\.inventory)$' SHA256SUMS >inputs.sha256
	if [ "$(wc -l <inputs.sha256)" -ne 3 ]; then
		echo "SHA256SUMS does not list the three restore inputs" >&2
		exit 1
	fi
	sha256sum -c inputs.sha256
	;;
check)
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	run copyto "$root$id/SHA256SUMS" "$tmp/SHA256SUMS"
	# --download reads each object, because R2 stores no SHA-256 for it.
	run checksum sha256 --download "$tmp/SHA256SUMS" "$root$id" --exclude /SHA256SUMS
	echo "run $MIGRATION_PREFIX$id: $(wc -l <"$tmp/SHA256SUMS") objects match SHA256SUMS"
	run copyto "$root$id/missing-references.txt" "$tmp/missing"
	echo "run $MIGRATION_PREFIX$id: $(wc -l <"$tmp/missing") referenced objects missing"
	;;
copy)
	: "${GARAGE_BUCKET:?}"
	target="GARAGE:$GARAGE_BUCKET"
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	run copyto "$root$id/SHA256SUMS" "$tmp/SHA256SUMS"
	# The run's objects/<key> lines, with each key as the target stores it.
	sed -n 's|^\([0-9a-f]\{64\}\)  objects/|\1  |p' "$tmp/SHA256SUMS" >"$tmp/objects.sha256"
	listed=$(wc -l <"$tmp/objects.sha256")
	if [ "$listed" -eq 0 ]; then
		echo "SHA256SUMS lists no objects" >&2
		exit 1
	fi
	# An object that SHA256SUMS does not list has no digest to prove its copy.
	run lsf --recursive --files-only "$root$id/objects" >"$tmp/source.keys"
	found=$(wc -l <"$tmp/source.keys")
	if [ "$found" -ne "$listed" ]; then
		echo "the run holds $found objects and SHA256SUMS lists $listed" >&2
		exit 1
	fi
	# --checksum skips an object that the target already holds with the same
	# size and MD5, so a second run copies nothing and checks everything.
	run copy --checksum "$root$id/objects" "$target"
	# --download reads each copy, because Garage stores no SHA-256 for it.
	# The check requires each listed object. --files-from-raw and --one-way
	# keep it to the listed keys: the bucket can also hold objects that the
	# workers wrote later.
	sed 's|^[0-9a-f]\{64\}  ||' "$tmp/objects.sha256" >"$tmp/objects.keys"
	run checksum sha256 --download --one-way --files-from-raw "$tmp/objects.keys" \
		"$tmp/objects.sha256" "$target"
	echo "run $MIGRATION_PREFIX$id: $listed objects in $GARAGE_BUCKET match SHA256SUMS"
	;;
*)
	echo "usage: migration.sh fetch DIR | migration.sh check | migration.sh copy" >&2
	exit 2
	;;
esac
