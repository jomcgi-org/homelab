#!/bin/sh
set -eu
printf '%s\n' "$*" >>"$CALLS"
case "$1" in
copyto)
	case "$2" in
	garage:*) cp "$STORE/${2#garage:}" "$3" ;;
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
