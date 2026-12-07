#!/usr/bin/env bash
# Exercise the changed-lock PR entry point without Bazel builds or a registry.
set -euo pipefail
helm=$(realpath "$1")
export FIXTURE_YQ
FIXTURE_YQ=$(realpath "$2")
root=$PWD
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
dir=projects/home-cluster/platform/cilium
mkdir -p "$dir" bazel/helm bazel-bin/external bin chart/templates
cp "$root/$dir/check-images.sh" "$root/$dir/images-ghcr.yaml" "$dir"
ln -s "$helm" bazel-bin/external/helm
export PATH="$PWD/bin:$PATH"
cat >bin/bazel <<'SH'
#!/usr/bin/env bash
set -eu
if [[ $1 == build ]]; then exit 0; fi
[[ $1 == run && $3 == @multitool//tools/yq && $4 == -- ]]
shift 4
exec "$FIXTURE_YQ" "$@"
SH
cat >bazel-bin/external/crane <<'SH'
#!/usr/bin/env bash
set -eu
[[ $1 == digest && $2 == ghcr.io/jomcgi/homelab/upstream-images/cilium/agent:v1 ]]
echo "$LOCKED_DIGEST"
SH
chmod +x bin/bazel bazel-bin/external/crane
# Use the production archive verifier with a local transport.
export MIRROR_CHART="$root/bazel/helm/mirror-chart.py"
cat >bazel/helm/mirror-chart.py <<'PYTHON'
import os
import runpy
from pathlib import Path
mirror = runpy.run_path(os.environ["MIRROR_CHART"])
mirror["main"].__globals__["download"] = lambda url: Path("cilium-2.0.0.tgz").read_bytes()
raise SystemExit(mirror["main"]())
PYTHON
export LOCKED_DIGEST
LOCKED_DIGEST=$(printf 'sha256:%064d' 1)
upstream="quay.io/cilium/agent:v1@$LOCKED_DIGEST"
echo "$upstream" >"$dir/images.lock"
echo 'version: 1' >"$dir/chart-mirror.json"
git init -q
git add "$dir"
git -c user.name=test -c user.email=test@example.invalid commit -qm base
printf 'apiVersion: v2\nname: cilium\nversion: 2.0.0\n' >chart/Chart.yaml
cat >chart/values.yaml <<YAML
enabled: false
image: &image "$upstream"
operator: {image: *image}
envoy: {image: *image}
certgen: {image: *image}
hubble: {relay: {image: *image}}
YAML
sed -e 's/enabled: false/enabled: true/' \
	-e 's|quay.io/|ghcr.io/jomcgi/homelab/upstream-images/|' chart/values.yaml >"$dir/values.yaml"
cat >chart/templates/pod.yaml <<'HELM'
{{- if .Values.enabled }}
apiVersion: v1
kind: Pod
metadata: {name: fixture}
spec:
  containers:
  {{- range $i, $image := list .Values.image .Values.operator.image .Values.envoy.image .Values.certgen.image .Values.hubble.relay.image }}
    - name: image-{{ $i }}
      image: {{ $image | quote }}
  {{- end }}
{{- end }}
HELM
package_upgrade() {
	"$helm" package chart >/dev/null
	python3 - <<'PYTHON' >"$dir/chart-mirror.json"
import hashlib
import json
import os
import runpy
from pathlib import Path
archive = Path("cilium-2.0.0.tgz").read_bytes()
lock = dict(chart="cilium", version="2.0.0", source="https://example.invalid/cilium-2.0.0.tgz",
            repository="ghcr.io/jomcgi/homelab/upstream-charts", sha256=hashlib.sha256(archive).hexdigest())
mirror = runpy.run_path(os.environ["MIRROR_CHART"])
_, manifest = mirror["build"](archive, lock)
lock["digest"] = mirror["sha256"](manifest)
print(json.dumps(lock))
PYTHON
	git add "$dir/chart-mirror.json"
	git -c user.name=test -c user.email=test@example.invalid commit -qm upgrade
}
package_upgrade
mirror="$root/bazel/helm/mirror-cilium-images.sh"
bash "$mirror" false HEAD^
# Only the upstream chart changes. Deployment overrides still render the
# original locked digest, so only the upstream comparison can catch drift.
changed=$(printf 'sha256:%064d' 2)
sed -i "s/$LOCKED_DIGEST/$changed/g" chart/values.yaml
package_upgrade
if bash "$mirror" false HEAD^ >result 2>&1; then
	echo 'accepted a chart with stale image pins' >&2
	exit 1
fi
grep -Fx -- "-$upstream" result
grep -Fx -- "+quay.io/cilium/agent:v1@$changed" result

# Changing only the image lock must still compare it with the pinned chart.
extra="quay.io/cilium/extra:v1@$LOCKED_DIGEST"
echo "$extra" >>"$dir/images.lock"
git add "$dir/images.lock"
git -c user.name=test -c user.email=test@example.invalid commit -qm images
if bash "$mirror" false HEAD^ >result 2>&1; then
	echo 'accepted an image lock that differs from the pinned chart' >&2
	exit 1
fi
grep -Fx -- "-$extra" result
