#!/usr/bin/env bash
set -euo pipefail

on_main=$1
base_ref=$2
BAZEL_CONFIG="${BAZEL_CONFIG:-ci}"
cilium_dir=projects/home-cluster/platform/cilium
bazel build @multitool//tools/{crane,helm} "--config=${BAZEL_CONFIG}"
# The build above updates bazel-bin. A separate bazel info tries to resolve
# the unavailable buildbuddy_toolchain on workflow runners.
tools_dir=bazel-bin/external
crane=$(find -L "$tools_dir" -name crane -type f -perm /111 -print -quit)
helm=$(find -L "$tools_dir" -name helm -type f -perm /111 -print -quit)
lock="$cilium_dir/chart-mirror.json"
if [[ "$on_main" == false ]] && ! git diff --quiet "$base_ref" HEAD -- "$lock" "$cilium_dir/images.lock"; then
	archive=$(mktemp -d)
	trap 'rm -rf "$archive"' EXIT
	python3 bazel/helm/mirror-chart.py digest --archive-out "$archive/cilium.tgz" "$lock"
	# Preserve feature selection but let the new chart select every image.
	bazel run "--config=${BAZEL_CONFIG}" @multitool//tools/yq -- 'del(.image, .operator.image, .envoy.image, .certgen.image, .hubble.relay.image)' "$PWD/$cilium_dir/values.yaml" >"$archive/upstream-values.yaml"
	"$helm" template cilium "$archive/cilium.tgz" -n kube-system -f "$archive/upstream-values.yaml" >"$archive/upstream.yaml"
	awk '$1 == "image:" {gsub(/"/, "", $2); print $2}' "$archive/upstream.yaml" | sort -u >"$archive/images"
	diff -u <(sort "$cilium_dir/images.lock") "$archive/images"
	"$cilium_dir/check-images.sh" "$archive/cilium.tgz" "$helm"
else
	chart_version=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["version"])' "$cilium_dir/chart-mirror.json")
	"$cilium_dir/check-images.sh" "oci://ghcr.io/jomcgi/homelab/upstream-charts/cilium" "$helm" "$chart_version"
fi

check_digest() {
	local found
	found=$("$crane" digest "$1")
	if [ "$found" != "$2" ]; then
		echo "ERROR: $1 has the digest $found, expected $2" >&2
		return 1
	fi
}
# One lookup takes 0.7 s, so a PR run starts them all and then waits for each.
lookups=()
while IFS= read -r source; do
	[[ "$source" =~ ^quay\.io/cilium/[a-z0-9-]+:[^@]+@sha256:[a-f0-9]{64}$ ]] || exit 1
	digest=${source##*@}
	mirror="ghcr.io/jomcgi/homelab/upstream-images/${source#quay.io/}"
	tag=${mirror%@*}
	if [ "$on_main" = true ]; then
		if [ "$("$crane" digest "$tag" 2>/dev/null)" != "$digest" ]; then
			"$crane" copy "$source" "$tag"
		fi
		test "$("$crane" digest "$tag")" = "$digest"
	else
		# The mirror does not have a new image yet, so ask its source registry.
		git diff --quiet "$base_ref" HEAD -- "$cilium_dir/images.lock" || tag=${source%@*}
		check_digest "$tag" "$digest" &
		lookups+=("$!")
	fi
done <"$cilium_dir/images.lock"
for lookup in "${lookups[@]}"; do wait "$lookup"; done
