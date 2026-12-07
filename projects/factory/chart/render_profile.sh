#!/usr/bin/env bash
set -euo pipefail

helm_bin=$1
output=$2
chart=$3
values=$4
shift 4
profile=""

args=(template factory "$chart" -n kagent -f "$values")
for profile in "$@"; do
	case "$profile" in
	*.yaml) args+=(-f "$profile") ;;
	*.args)
		# Each line is one Helm argument. Values files belong to the chart under test.
		previous=""
		while IFS= read -r arg; do
			if [[ $previous == -f || $previous == --values ]]; then
				arg="$chart/$arg"
			fi
			args+=("$arg")
			previous=$arg
		done <"$profile"
		;;
	esac
done

if [[ $profile == *.error.args ]]; then
	if "$helm_bin" "${args[@]}" 2>"$output" >/dev/null; then
		echo "Helm unexpectedly accepted $profile" >&2
		exit 1
	fi
else
	"$helm_bin" "${args[@]}" >"$output"
fi
