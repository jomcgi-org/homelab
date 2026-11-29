#!/bin/sh
set -eu
exec 3<>/proc/gvisor/checkpoint
printf 1 >&3
read -r state <&3
[ "$state" = restore ]
exec 3>&-
exec /usr/bin/node /runner/server.mjs
