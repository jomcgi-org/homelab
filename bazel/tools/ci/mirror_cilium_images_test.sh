#!/usr/bin/env bash
# A PR run asks the registry for all mirrored images at the same time. Each
# lookup must still be able to fail the script.
set -euo pipefail
script="$(realpath bazel/helm/mirror-cilium-images.sh)"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
dir=projects/home-cluster/platform/cilium
mkdir -p "$dir" bin bazel-bin/external
digest=$(printf 'sha256:%064d' 1)
for image in agent envoy operator; do
	echo "quay.io/cilium/$image:v1@$digest" >>"$dir/images.lock"
done
echo '{"version": "1.0.0"}' >"$dir/chart-mirror.json"
printf '#!/usr/bin/env bash\n' | tee bin/bazel bazel-bin/external/helm "$dir/check-images.sh" >/dev/null
# The registry answers a lookup only after all three have started.
cat >bazel-bin/external/crane <<'SH'
#!/usr/bin/env bash
set -eu
echo "$*" >>"$CALLS"
timeout 20 bash -c 'until (($(wc -l <"$CALLS") >= 3)); do sleep 0.05; done'
image=${2##*/}
case "$image" in
"${WRONG:-}") echo sha256:stale ;;
"${MISSING:-}") exit 1 ;;
*) echo "$DIGEST" ;;
esac
SH
chmod +x bin/bazel bazel-bin/external/{crane,helm} "$dir/check-images.sh"
git init -q
git add projects
git -c user.name=test -c user.email=test@example.invalid commit -qm base
check() {
	: >calls
	env CALLS="$work/calls" DIGEST="$digest" PATH="$work/bin:$PATH" "$@" bash "$script" false HEAD >log 2>&1
}

check
mirror=ghcr.io/jomcgi/homelab/upstream-images/cilium
diff <(printf "digest $mirror/%s:v1\n" agent envoy operator) <(sort calls)
for image in agent envoy operator; do
	if check WRONG="$image:v1"; then exit 1; fi
	grep -Fx "ERROR: $mirror/$image:v1 has the digest sha256:stale, expected $digest" log
	if check MISSING="$image:v1"; then exit 1; fi
done
