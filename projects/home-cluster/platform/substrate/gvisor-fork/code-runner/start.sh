#!/bin/sh
set -eu
exec 3<>/proc/gvisor/checkpoint
printf 1 >&3
read -r state <&3
[ "$state" = restore ]
exec 3>&-
exec /app/projects/home-cluster/platform/substrate/gvisor-fork/code-runner/server
