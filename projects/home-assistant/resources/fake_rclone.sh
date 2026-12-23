#!/bin/sh
set -eu
printf '%s\n' "$*" >>"$CALLS"
case "$1" in
copyto)
	[ "$2" != --retries ] || shift 4
	case "$2" in
	# rclone exits 0 when the source object does not exist.
	garage:*) [ ! -f "$STORE/${2#garage:}" ] || cp "$STORE/${2#garage:}" "$3" ;;
	*)
		[ "${FAIL:-}" != upload ]
		cp "$2" "$STORE/${3#garage:}"
		;;
	esac
	;;
lsf)
	ls -1r "$STORE/${3#garage:}"
	[ "${FAIL:-}" != listing ]
	;;
lsl) ls "$STORE/${2#garage:}" ;;
delete) find "$STORE/${4#garage:}" -type f -mtime "+${3%d}" -delete ;;
*) exit 2 ;;
esac
