#!/usr/bin/env bash
set -euo pipefail
HELM=$(realpath "$1")
KUSTOMIZE=$(realpath "$2")
YQ=$(realpath "$3")
SCRIPT="$(realpath "${BASH_SOURCE[0]%/*}")/ci-diff-manifests.sh"
# shellcheck source=bazel/helm/ci-diff-manifests.sh
source "$SCRIPT"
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
		if [[ $app == registry ]]; then
			# Packaging stamps the image digest of a published chart.
			echo 'image: {digest: ""}' >"$chart/values.yaml"
			echo 'digest: {{ required "no image digest" .Values.image.digest }}' >"$chart/templates/digest.yaml"
			# A test chart with the same name is not a published one.
			mkdir "$project/testdata"
			cp "$chart/Chart.yaml" "$project/testdata/"
		fi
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

# The renders overlap: the first Application waits for the last one. The log
# still has the messages of each Application, in the order of the Applications.
cat >"$root/overlap-helm" <<EOF
#!/usr/bin/env bash
if [[ \$2 == helm ]]; then
	timeout 20 bash -c 'until [[ -e "$root/registry-done" ]]; do sleep 0.05; done' || exit 1
fi
echo "message of \$2" >&2
"$HELM" "\$@" && touch "$root/\$2-done"
EOF
chmod +x "$root/overlap-helm"
mkdir "$root/overlap"
HELM="$root/overlap-helm" render_tree "$root" "$root/overlap" >"$root/overlap.log"
diff -r "$PR_RENDER_DIR" "$root/overlap"
diff <(printf 'message of %s\n' helm declared mixed mixed registry registry) <(grep '^message of' "$root/overlap.log")

# Two published charts with one name are ambiguous.
mkdir "$root/ambiguous" "$root/projects/registry/copy"
cp "$root/projects/registry/chart/Chart.yaml" "$root/projects/registry/copy/"
render_tree "$root" "$root/ambiguous" >"$root/ambiguous.log" 2>&1
grep -Fx 'registry skipped (published chart source missing or ambiguous)' "$root/ambiguous/registry.coverage"
rm -r "$root/projects/registry/copy"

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

# An unchanged render reports no duplicate and has no section in the comment.
PR_RENDER_DIR="$root/compare/pr"
MAIN_RENDER_DIR="$root/compare/main"
mkdir -p "$PR_RENDER_DIR" "$MAIN_RENDER_DIR"
for side in main pr; do
	cp "$root/pr/overlay.yaml" "$root/compare/$side/same.yaml"
	echo "checksum/config: $side" >"$root/compare/$side/volatile.yaml"
	echo "changed: $side" >"$root/compare/$side/changed.yaml"
done
echo 'kind: ConfigMap' >"$root/compare/main/removed.yaml"
cat >"$root/dyff" <<EOF
#!/usr/bin/env bash
echo "\${3##*/}" >>"$root/compared"
diff "\$3" "\$4"
EOF
chmod +x "$root/dyff"
check_duplicate_envs
(
	cd "$preview"
	DYFF="$root/dyff" MAIN_REF=HEAD build_manifest_comment
	printf '%s\n' "$COMMENT" >"$root/compare/comment"
)
grep -Fx '**2** of **4** offline preview(s) have manifest changes.' "$root/compare/comment"
diff <(printf '<summary><code>%s</summary>\n' 'changed</code>' 'removed</code> — removed application') <(grep '^<summary>' "$root/compare/comment")
diff <(printf '%s\n' changed.yaml volatile.yaml) "$root/compared"

# The whole script, with stand-ins for Bazel and dyff: one query finds the tools.
tools="$preview/bazel-out/bin/external/multitool/tools"
for tool in "helm $HELM" "kustomize $KUSTOMIZE" "yq $YQ" "dyff $root/dyff" "gh /bin/false"; do
	mkdir -p "$tools/${tool%% *}"
	ln -s "${tool#* }" "$tools/${tool%% *}/${tool%% *}"
done
mkdir "$root/bin"
cat >"$root/bin/bazel" <<EOF
#!/usr/bin/env bash
echo "\$1" >>"$root/bazel-commands"
if [[ \$1 == cquery ]]; then
	printf 'bazel-out/bin/external/multitool/tools/%s\n' gh/gh helm/LICENSE helm/helm dyff/dyff yq/yq kustomize/kustomize
fi
EOF
chmod +x "$root/bin/bazel"
git -C "$preview" add projects
git -C "$preview" -c user.name=test -c user.email=test@example.invalid commit -q -m base
git -C "$preview" update-ref refs/remotes/origin/main HEAD
cp -R "$root/projects/overlay" "$preview/projects/"
sed -i 's/"fixture"/"edited"/' "$preview/projects/helm/templates/config.yaml"
sed -i 's/, {name: MODE, value: b}//' "$preview/projects/overlay/deployment.yaml"
run_script() (
	cd "$preview"
	env -u BUILDBUDDY_PULL_REQUEST_NUMBER -u GHCR_TOKEN PATH="$root/bin:$PATH" bash "$SCRIPT"
)
run_script >"$root/script.log" 2>&1 || {
	cat "$root/script.log"
	exit 1
}
for tool in helm kustomize dyff gh yq; do
	grep -Fx "  ${tool^^}: $tools/$tool/$tool" "$root/script.log"
done
diff <(printf '%s\n' build cquery) "$root/bazel-commands"
grep -Fx '**3** of **3** offline preview(s) have manifest changes.' "$root/script.log"
grep -Fx '<summary><code>overlay</code> — new application</summary>' "$root/script.log"
for app in helm second; do
	grep -Fx "<summary><code>$app</code></summary>" "$root/script.log"
done

# A new duplicate in a changed render fails the script.
git -C "$preview" add projects
git -C "$preview" -c user.name=test -c user.email=test@example.invalid commit -q -m head
git -C "$preview" update-ref refs/remotes/origin/main HEAD
cp "$root/projects/overlay/deployment.yaml" "$preview/projects/overlay/"
if run_script >"$root/duplicate.log" 2>&1; then exit 1; fi
grep -F 'duplicated: MODE' "$root/duplicate.log"

# So does a renderer that stops, for the PR and for main.
stops() {
	if run_script >"$root/stopped.log" 2>&1; then exit 1; fi
	grep -F 'CalledProcessError' "$root/stopped.log"
	if grep -F 'Comparing manifests' "$root/stopped.log"; then exit 1; fi
}
main_is_head() {
	git -C "$preview" -c user.name=test -c user.email=test@example.invalid commit -q -a -m "$1"
	git -C "$preview" update-ref refs/remotes/origin/main HEAD
}
git -C "$preview" checkout -q -- projects
cp "$application" "$root/valid.yaml"
echo '{' >"$application"
stops
main_is_head broken
cp "$root/valid.yaml" "$application"
stops

# The two trees render at the same time: each render waits for the other one.
main_is_head repaired
cat >"$root/pair-helm" <<EOF
#!/usr/bin/env bash
if [[ \$3 == "$preview"/* ]]; then side=pr other=main; else side=main other=pr; fi
touch "$root/\$side-started"
timeout 20 bash -c 'until [[ -e \$1 ]]; do sleep 0.05; done' _ "$root/\$other-started" || exit 1
exec "$HELM" "\$@"
EOF
chmod +x "$root/pair-helm"
ln -sf "$root/pair-helm" "$tools/helm/helm"
run_script >"$root/pair.log" 2>&1
grep -F '0 of 3 offline preview(s) have manifest changes' "$root/pair.log"
