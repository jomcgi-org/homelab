#!/usr/bin/env bash
set -euo pipefail
HELM=$(realpath "$1")
KUSTOMIZE=$(realpath "$2")
YQ=$(realpath "$3")
# shellcheck source=bazel/helm/ci-diff-manifests.sh
source "${BASH_SOURCE[0]%/*}/ci-diff-manifests.sh"
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
PR_RENDER_DIR="$root/pr"
MAIN_RENDER_DIR="$root/main"
mkdir -p "$PR_RENDER_DIR" "$MAIN_RENDER_DIR"
for app in helm registry overlay unsupported; do
	project="$root/projects/$app"
	mkdir -p "$project/deploy"
	repo=https://github.com/jomcgi-org/homelab.git
	src="path: projects/$app"
	case "$app" in
	helm | registry)
		chart="$project"
		if [[ $app == registry ]]; then
			chart="$project/chart"
			echo 'label: deploy-fixture' >"$project/deploy/values.yaml"
			src="chart: registry
    targetRevision: 1.2.3"
			repo=ghcr.io/jomcgi/homelab/charts
		fi
		mkdir -p "$chart/templates"
		printf 'apiVersion: v2\nname: %s\nversion: 1.0.0\n' "$app" >"$chart/Chart.yaml"
		printf 'apiVersion: v1\nkind: ConfigMap\nmetadata: {name: {{ .Values.label | default "fixture" }}}\n' >"$chart/templates/config.yaml"
		;;
	overlay)
		echo 'resources: [deployment.yaml]' >"$project/kustomization.yaml"
		cat >"$project/deployment.yaml" <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata: {name: fixture}
spec:
  template:
    spec:
      containers:
        - name: server
          env: [{name: MODE, value: a}, {name: MODE, value: b}]
EOF
		;;
	esac
	cat >"$project/deploy/application.yaml" <<EOF
kind: Application
metadata: {name: $app}
spec:
  source:
    repoURL: $repo
    $src
  destination: {namespace: test}
EOF
done
mv "$root/projects/overlay/deploy/application.yaml" "$root/projects/overlay/deploy/root-application.yaml"
cat >"$root/projects/registry/deploy/application-mixed.yaml" <<'EOF'
kind: Application
metadata: {name: mixed}
spec:
  sources:
    - {path: remote, repoURL: https://external.invalid}
    - {chart: registry, repoURL: ghcr.io/jomcgi/homelab/charts}
  destination: {namespace: test}
EOF
cat >"$root/projects/registry/deploy/application-declared.yaml" <<'EOF'
kind: Application
metadata: {name: declared}
spec:
  sources:
    - chart: registry
      repoURL: ghcr.io/jomcgi/homelab/charts
      helm:
        valueFiles: [$values/projects/registry/deploy/values.yaml]
    - {repoURL: https://github.com/jomcgi-org/homelab.git, targetRevision: HEAD, ref: values}
  destination: {namespace: test}
EOF
sed 's/name: helm/name: pinned/; /path: projects\/helm/a\    targetRevision: missing-tag' "$root/projects/helm/deploy/application.yaml" >"$root/projects/helm/deploy/application-pinned.yaml"
render_tree "$root" "$PR_RENDER_DIR" >"$root/log" 2>&1
grep -F '5 rendered, 2 skipped' "$root/log"
grep -F 'SKIP unsupported' "$root/log"
if grep -F 'Chart.yaml file is missing' "$root/log"; then exit 1; fi
grep -Fx 'metadata: {name: deploy-fixture}' "$PR_RENDER_DIR/declared.yaml"
grep -Fx 'metadata: {name: fixture}' "$PR_RENDER_DIR/registry.yaml"
grep -Fx 'ghcr.io/jomcgi/homelab/charts/registry@1.2.3' "$PR_RENDER_DIR/registry.pins"
grep -Fx 'metadata: {name: fixture}' "$PR_RENDER_DIR/mixed.yaml"
grep -F 'SKIP mixed source (external source)' "$root/log"
grep -F 'fixture' "$PR_RENDER_DIR/helm.yaml"
if (check_duplicate_envs) >"$root/guard"; then exit 1; fi
grep -F 'duplicated: MODE' "$root/guard"
grep -F 'mixed partially rendered' "$PR_RENDER_DIR/mixed.coverage"
grep -F 'pinned skipped (Git revision missing-tag unavailable)' "$PR_RENDER_DIR/pinned.coverage"
grep -F '/projects/helm@missing-tag' "$PR_RENDER_DIR/pinned.pins"
grep -Fx 'metadata: {name: deploy-fixture}' "$PR_RENDER_DIR/registry (project deploy values).yaml"

# Invalid supplemental values leave the Application preview complete.
echo 'label: [' >"$root/projects/registry/deploy/values.yaml"
mkdir "$root/invalid"
render_tree "$root" "$root/invalid" >"$root/invalid.log" 2>&1
grep -Fx 'metadata: {name: fixture}' "$root/invalid/registry.yaml"
test ! -e "$root/invalid/registry.coverage"
test ! -e "$root/invalid/registry (project deploy values).yaml"
grep -Fx 'registry (project deploy values) skipped (registry: render failed)' "$root/invalid/registry (project deploy values).coverage"

# One discovery file can mix Kubernetes resources and multiple Applications.
preview="$root/preview"
mkdir -p "$preview/projects" "$preview/pr" "$preview/main"
git -C "$preview" init -q
git -C "$preview" -c user.name=test -c user.email=test@example.invalid commit -q --allow-empty -m fixture
cp -R "$root/projects/helm" "$preview/projects/"
rm "$preview/projects/helm/deploy/application-pinned.yaml"
application="$preview/projects/helm/deploy/application.yaml"
cat >>"$application" <<'EOF'
---
apiVersion: v1
kind: ConfigMap
metadata: {name: companion}
---
kind: Application
metadata: {name: second}
spec:
  source: {repoURL: https://github.com/jomcgi-org/homelab, path: projects/helm}
  destination: {namespace: test}
EOF
PR_RENDER_DIR="$preview/pr"
MAIN_RENDER_DIR="$preview/main"
render_tree "$preview" "$PR_RENDER_DIR"
check_duplicate_envs
(
	cd "$preview"
	MAIN_REF=HEAD build_manifest_comment
	printf '%s\n' "$COMMENT" >"$preview/comment"
)
grep -Fx '<!-- helm-manifest-diff -->' "$preview/comment"
for app in helm second; do
	grep -F 'fixture' "$PR_RENDER_DIR/$app.yaml"
	grep -Fx "<summary><code>$app</code> — new application</summary>" "$preview/comment"
done
