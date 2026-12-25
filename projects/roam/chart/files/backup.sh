#!/bin/sh
# backup.sh backup: copy one volume, mounted read-only at /data, into Garage
# as a tar.gz, and delete the archives older than KEEP_DAYS.
# backup.sh restore: extract the archive ARCHIVE, or else the newest one, into
# /data.
# backup.yaml sets:
#   NAME      object prefix and archive name
#   EXCLUDES  tar exclude globs, separated by spaces
#   REQUIRED  paths that the archive must hold, separated by spaces
#   JSON      the REQUIRED paths that hold JSON, separated by spaces
#   KEEP_DAYS retention in days
# The delete runs only after an upload succeeds, so the newest archive stays.
set -eu
data_dir=${DATA_DIR:-/data}
tmp_dir=${TMPDIR:-/tmp}

check() {
	listing=$(tar -tzf "$1")
	for path in $REQUIRED; do
		if ! printf '%s\n' "$listing" | grep -qxF "./$path"; then
			echo "$1 has no $path" >&2
			exit 1
		fi
	done
	# A crash can leave a state file short, empty or with zeros in it. Whole JSON
	# holds no zero byte. It has brackets, and closes each one outside a string.
	for path in $JSON; do
		brackets=$(tar -xzOf "$1" "./$path" | sed 's/\\.//g; s/"[^"]*"//g; s/[^][{}]//g' | tr -d '\n')
		open=$(printf '%s\n' "$brackets" | sed -e ':again' -e 's/{}//g' -e 's/\[\]//g' -e 't again')
		zeros=$(tar -xzOf "$1" "./$path" | tr -dc '\000' | wc -c)
		if [ -z "$brackets" ] || [ -n "$open" ] || [ "$zeros" -ne 0 ]; then
			echo "$1 has a damaged $path" >&2
			exit 1
		fi
	done
}

if [ "${1:-}" = restore ]; then
	chosen=${ARCHIVE:-}
	if [ -z "$chosen" ]; then
		# A failed listing stops the run here. The names that a backup gives sort
		# by UTC time. A copy with another name is not the newest backup.
		names=$(rclone lsf --files-only "garage:$BUCKET/$NAME/")
		chosen=$(printf '%s\n' "$names" | grep -x "$NAME-[0-9]*T[0-9]*Z\.tar\.gz" | sort | tail -n 1)
	fi
	if [ -z "$chosen" ]; then
		echo "no archive in garage:$BUCKET/$NAME/" >&2
		exit 1
	fi
	rclone copyto "garage:$BUCKET/$NAME/$chosen" "$tmp_dir/restore.tar.gz"
	# rclone exits 0 when the object does not exist.
	if [ ! -f "$tmp_dir/restore.tar.gz" ]; then
		echo "no archive $chosen in garage:$BUCKET/$NAME/" >&2
		exit 1
	fi
	check "$tmp_dir/restore.tar.gz"
	tar -xzf "$tmp_dir/restore.tar.gz" -C "$data_dir"
	echo "restored $chosen into $data_dir"
	exit 0
fi

stamp=$(date -u +%Y%m%dT%H%M%SZ)
archive="$tmp_dir/$NAME-$stamp.tar.gz"

set -f
excludes=""
for pattern in $EXCLUDES; do
	excludes="$excludes --exclude $pattern"
done
# shellcheck disable=SC2086 # one word for each exclude option
tar -czf "$archive" -C "$data_dir" $excludes .
set +f

check "$archive"

dest="garage:$BUCKET/$NAME/$NAME-$stamp.tar.gz"
# A wrong key or bucket stops the run here, before the long wait below. A
# listing needs one copy, so it works while a node is down.
rclone lsf --files-only "garage:$BUCKET/$NAME/" >/dev/null
# Garage refuses writes while one of its nodes is down. Try again for 10 hours.
rclone copyto --retries 120 --retries-sleep 5m "$archive" "$dest"
echo "uploaded:"
rclone lsl "$dest"
rclone delete --min-age "${KEEP_DAYS}d" "garage:$BUCKET/$NAME/"
echo "archives kept:"
rclone lsl "garage:$BUCKET/$NAME/"
