#!/usr/bin/env bash
# ci-diff-manifests.sh — Render application manifests from main and PR, diff with dyff,
# post a PR comment with collapsible sections per changed app.
#
# Usage: ./bazel/helm/ci-diff-manifests.sh
#
# Requires: BUILDBUDDY_PULL_REQUEST_NUMBER env var (set by BuildBuddy on PR builds)
#           GHCR_TOKEN env var (for gh auth, set in BuildBuddy secrets)

set -euo pipefail

render_tree() {
	python3 "${BASH_SOURCE[0]%/*}/render-applications.py" "$1" "$2" "$HELM" "$KUSTOMIZE" "$YQ" "${3:-}" || exit 1
}

check_duplicate_envs() {
	local pr_file main_file release_name
	# ── Phase 5: Validate no new duplicate env vars ───────────────────
	echo ""
	echo "==> Checking for duplicate env var names introduced by this PR..."

	# Kubernetes silently collapses duplicate env[].name entries within the same
	# container at apply time (last one wins), so two independently-added
	# template blocks that both declare the same var (e.g. two features each
	# adding OPENROUTER_API_KEY) render N entries but the live object only ever
	# has 1. ArgoCD then reports a permanent phantom OutOfSync (rendered has N,
	# live has 1) with operationState Succeeded, which looks like nothing is
	# wrong. That cost a multi-hour production debugging saga (PR #3158). It is
	# cheap to catch here and expensive to debug post-merge, so unlike the
	# informational diff below this is a hard failure (exit 1).
	#
	# yq eval-all combined with chained `as $x` variable bindings cross-joins
	# every document in a multi-doc file instead of scoping per document (a
	# documented yq/jq eval-all quirk, confirmed empirically while writing this
	# check), so the extraction below avoids `as` entirely and builds one JSON
	# object per matching document instead. It also avoids piping into
	# `python3 - <<HEREDOC`: the heredoc redirect claims stdin outright and
	# silently discards piped input, so the python source is captured into a
	# variable first and passed via `-c`, leaving stdin free for the piped data.
	YQ_ENV_EXTRACT='
		[.] | .[] |
		select(.kind == "Deployment" or .kind == "StatefulSet" or .kind == "DaemonSet" or .kind == "Job" or .kind == "CronJob") |
		{"kind": .kind, "name": .metadata.name, "containers": (((.spec.template.spec // .spec.jobTemplate.spec.template.spec // {}).containers // []) + ((.spec.template.spec // .spec.jobTemplate.spec.template.spec // {}).initContainers // []))}
	'

	# DUP_ENV_PY reads the newline-delimited JSON produced by YQ_ENV_EXTRACT and
	# prints one "kind<TAB>name<TAB>container<TAB>dupNames" line per container
	# that has a repeated env[].name. stdlib-only: yq does the YAML parsing
	# (multi-doc, kind-aware pod-spec paths), python3's json module does the rest.
	read -r -d '' DUP_ENV_PY <<-'PYEOF' || true
		import json
		import sys

		for line in sys.stdin:
		    line = line.strip()
		    if not line:
		        continue
		    doc = json.loads(line)
		    for container in doc.get("containers") or []:
		        names = [e.get("name") for e in (container.get("env") or []) if e.get("name")]
		        dupes = []
		        for name in names:
		            if names.count(name) > 1 and name not in dupes:
		                dupes.append(name)
		        if dupes:
		            print("\t".join([doc["kind"], doc["name"], container.get("name") or "<unnamed>", ",".join(dupes)]))
	PYEOF

	find_duplicate_envs() {
		local manifest_file="$1"
		[ -f "$manifest_file" ] || return 0
		"$YQ" eval-all -o=json -I=0 "$YQ_ENV_EXTRACT" "$manifest_file" 2>/dev/null | python3 -c "$DUP_ENV_PY"
	}

	env_check_failed=0
	for pr_file in "$PR_RENDER_DIR"/*.yaml; do
		[ -f "$pr_file" ] || continue
		release_name=$(basename "$pr_file" .yaml)

		main_file="$MAIN_RENDER_DIR/${release_name}.yaml"
		# An unchanged render has no new duplicate.
		if cmp -s "$main_file" "$pr_file"; then continue; fi

		pr_dupes=$(find_duplicate_envs "$pr_file") || true
		[ -z "$pr_dupes" ] && continue

		# Duplicates already present on main are pre-existing, not this PR's
		# fault: don't fail on those. A missing main_file (new app) naturally
		# yields an empty set here, so every duplicate in a new app's render
		# still fails. Scoped at the container level (kind+name+container) on
		# purpose, matching the instruction to keep this simple: a container
		# already flagged on main stays ignored even if the PR's duplicate is a
		# different variable name in that same container.
		main_dupes=$(find_duplicate_envs "$main_file") || true
		main_keys=$(printf '%s\n' "$main_dupes" | cut -f1-3)

		while IFS=$'\t' read -r kind name container dup_names; do
			[ -z "$kind" ] && continue
			key=$(printf '%s\t%s\t%s' "$kind" "$name" "$container")
			if ! grep -qxF "$key" <<<"$main_keys"; then
				env_check_failed=1
				echo ""
				echo "ERROR: duplicate env var name(s) in PR-rendered manifest"
				echo "  app:        $release_name"
				echo "  kind/name:  $kind/$name"
				echo "  container:  $container"
				echo "  duplicated: $dup_names"
				echo "  Kubernetes collapses duplicate env[].name entries at apply time (last"
				echo "  one wins), so this renders N entries but the live object only gets 1."
				echo "  Rename or remove one of the duplicate declarations."
			fi
		done <<<"$pr_dupes"
	done

	if [ "$env_check_failed" -eq 1 ]; then
		echo ""
		echo "==> Duplicate env var check FAILED. Fix the duplicate(s) above before merging."
		exit 1
	fi
	echo "  No new duplicate env var names introduced."

}

main() {

	REPO_ROOT="$(git rev-parse --show-toplevel)"
	cd "$REPO_ROOT"

	MAIN_REF="origin/main"

	TMPDIR_BASE=$(mktemp -d)
	MAIN_RENDER_DIR="$TMPDIR_BASE/main"
	PR_RENDER_DIR="$TMPDIR_BASE/pr"
	MAIN_TREE_DIR="$TMPDIR_BASE/main-tree"
	mkdir -p "$MAIN_RENDER_DIR" "$PR_RENDER_DIR" "$MAIN_TREE_DIR"

	trap 'rm -rf "$TMPDIR_BASE"' EXIT

	# ── Phase 1: Setup tools ──────────────────────────────────────────
	echo "==> Building tools..."
	# --config=ci is REQUIRED: it disables the shared ~/.cache disk cache
	# (.bazelrc `build:ci --disk_cache=`). BuildBuddy's workflow pool is
	# mixed-arch, so a plain build pulls a wrong-arch helm/dyff/gh out of that
	# cross-arch-contaminated disk cache and it dies with "cannot execute binary
	# file: Exec format error" (why the manifest comment never posted).
	#
	# Capture the whole build log instead of piping into `tail -1` (#4749):
	# one line of a bazel failure is rarely the useful line, and a failed
	# build must be reported AS a build failure, never fall through to the
	# missing-tool error below.
	TOOL_BUILD_LOG="$TMPDIR_BASE/tool-build.log"
	BAZEL_CONFIG="${BAZEL_CONFIG:-ci}"
	TOOL_LABELS=(@multitool//tools/{kustomize,helm,dyff,gh,yq})
	if ! bazel build "${TOOL_LABELS[@]}" "--config=${BAZEL_CONFIG}" >"$TOOL_BUILD_LOG" 2>&1; then
		echo "ERROR: tool build FAILED (bazel exited non-zero), full output:"
		cat "$TOOL_BUILD_LOG"
		exit 1
	fi
	tail -1 "$TOOL_BUILD_LOG"
	BAZEL_BIN="$(git rev-parse --show-toplevel)/bazel-bin"

	# Resolve tool paths from the build that just ran (#4749). Walking the
	# bazel-bin convenience symlink can miss freshly built tools when the
	# symlink points at a different output base than --config=ci wrote to,
	# which surfaced as "DYFF not found in bazel-bin" after a SUCCESSFUL
	# build. cquery reports the artifacts that build produced; its paths are
	# exec-root-relative, so resolve them against the exec root derived from
	# the symlink chain, then workspace-relative (bazel-out/... resolves via
	# the bazel-out symlink).
	EXEC_ROOT=""
	if [ -L "$BAZEL_BIN" ]; then
		# <ws>/bazel-bin -> <output_base>/execroot/<ws>/bazel-out/<cfg>/bin,
		# so the exec root sits two directory levels up the link target.
		EXEC_ROOT="$(dirname "$(dirname "$(readlink "$BAZEL_BIN")")")"
	fi
	# One query for all tools: each Bazel command takes up to two seconds here.
	TOOL_FILES=$(bazel cquery "--config=${BAZEL_CONFIG}" --output=files "set(${TOOL_LABELS[*]})" 2>/dev/null || true)

	resolve_tool() {
		local rel
		while IFS= read -r rel; do
			[ -n "$rel" ] || continue
			case "$rel" in
			/*)
				if [ -f "$rel" ] && [ -x "$rel" ]; then
					printf '%s\n' "$rel"
					return 0
				fi
				;;
			*)
				if [ -n "$EXEC_ROOT" ] && [ -f "$EXEC_ROOT/$rel" ] && [ -x "$EXEC_ROOT/$rel" ]; then
					printf '%s\n' "$EXEC_ROOT/$rel"
					return 0
				fi
				if [ -f "$REPO_ROOT/$rel" ] && [ -x "$REPO_ROOT/$rel" ]; then
					printf '%s\n' "$REPO_ROOT/$rel"
					return 0
				fi
				;;
			esac
		done < <(grep "/tools/$1/$1\$" <<<"$TOOL_FILES" || true)
		return 1
	}

	# Legacy fallback, kept only as insurance in case cquery misbehaves where
	# `bazel info` already does in this environment. Same walk as pre-#4749.
	fallback_find_tool() {
		find -L "$BAZEL_BIN/external" -name "$1" -type f -perm /111 2>/dev/null | head -1
	}

	KUSTOMIZE=$(resolve_tool kustomize || fallback_find_tool kustomize)
	HELM=$(resolve_tool helm || fallback_find_tool helm)
	DYFF=$(resolve_tool dyff || fallback_find_tool dyff)
	GH=$(resolve_tool gh || fallback_find_tool gh)
	YQ=$(resolve_tool yq || fallback_find_tool yq)

	for tool_name in HELM KUSTOMIZE DYFF GH YQ; do
		tool_path="${!tool_name}"
		if [ -z "$tool_path" ]; then
			lower_name="$(printf '%s' "$tool_name" | tr '[:upper:]' '[:lower:]')"
			echo "ERROR: $tool_name not found after a successful tool build"
			echo "(lookup failure, NOT a build failure; see #4749)"
			ls -la "$BAZEL_BIN" || true
			find -L "$BAZEL_BIN/external" -maxdepth 3 -name "*$lower_name*" || true
			echo "--- cquery said ---"
			bazel cquery "--config=${BAZEL_CONFIG}" --output=files "@multitool//tools/$lower_name" || true
			exit 1
		fi
		echo "  $tool_name: $tool_path"
	done

	# Authenticate gh with GHCR_TOKEN (also used for GitHub API)
	export GH_TOKEN="${GHCR_TOKEN:-}"
	if [ -z "$GH_TOKEN" ]; then
		echo "WARNING: GHCR_TOKEN not set, PR comment will be skipped"
	fi

	git fetch origin main --quiet || true
	MAIN_REF=$(git merge-base HEAD origin/main 2>/dev/null || echo origin/main)
	# Kustomizations may refer to bases outside the Application path.
	git archive "$MAIN_REF" | tar -x -C "$MAIN_TREE_DIR" || exit 1
	render_tree "$MAIN_TREE_DIR" "$MAIN_RENDER_DIR" "$(git rev-parse "$MAIN_REF")" >"$TMPDIR_BASE/main.log" 2>&1 &
	main_render=$!
	render_tree "$REPO_ROOT" "$PR_RENDER_DIR" "$(git rev-parse HEAD)"
	main_status=0
	wait "$main_render" || main_status=$?
	cat "$TMPDIR_BASE/main.log"
	if ((main_status)); then exit 1; fi
	check_duplicate_envs
	build_manifest_comment
	post_manifest_comment
}

build_manifest_comment() {
	# ── Configuration ──────────────────────────────────────────────────
	COMMENT_MARKER="<!-- helm-manifest-diff -->"
	# GitHub rejects a comment over 65536 characters. Each app's diff is cut
	# at MAX_APP_DIFF_CHARS, and apps exceeding MAX_BODY_CHARS are counted.
	MAX_APP_DIFF_CHARS=10000
	MAX_BODY_CHARS=50000
	OMITTED=0

	# ── Phase 6: Diff and post comment ────────────────────────────────
	echo ""
	echo "==> Comparing manifests..."

	DIFF_BODY=""
	CHANGED_COUNT=0
	TOTAL_COUNT=0

	# Blank out helm-template-nondeterministic fields so the diff shows only real
	# config changes. Charts like linkerd mint webhook TLS certs at TEMPLATE time
	# via genSignedCert/genCA, so every render produces different cert material
	# and the dependent checksum/* annotations churn too; these renders are never
	# applied (the operator regenerates certs at deploy). Redacting also keeps
	# key-looking material out of the public PR comment. GNU sed (CI is Linux).
	# Assumes single-line base64 values (what `genSignedCert | b64enc` emits); a
	# YAML block-scalar cert would leak continuation lines, but no chart here uses
	# that form. The helm.sh/chart label loses its version: CI writes chart
	# versions back after it publishes them.
	redact_volatile() {
		local f="$1"
		[ -f "$f" ] || return 0
		sed -E -i \
			-e 's#^([[:space:]]*(tls\.crt|tls\.key|ca\.crt|caBundle):[[:space:]]*).+#\1<redacted>#' \
			-e 's#^([[:space:]]*"?checksum/[A-Za-z0-9._-]+"?:[[:space:]]*).+#\1<redacted>#' \
			-e 's#^([[:space:]]*"?helm\.sh/chart"?:[[:space:]]*"?[A-Za-z0-9._-]+-)[0-9][^"[:space:]]*#\1VERSION#' \
			"$f"
	}

	append_section() {
		if ((${#DIFF_BODY} + ${#1} <= MAX_BODY_CHARS)); then
			DIFF_BODY+="$1"
		else
			OMITTED=$((OMITTED + 1))
		fi
	}
	for side in main pr; do
		dir="$MAIN_RENDER_DIR"
		if [[ $side == pr ]]; then dir="$PR_RENDER_DIR"; fi
		for gap in "$dir"/*.coverage; do
			[[ -f $gap ]] || continue
			append_section "Offline coverage ($side): $(cat "$gap")

"
		done
	done
	PIN_CHANGES=0
	while IFS= read -r pin_file; do
		old_pins=$(cat "$MAIN_RENDER_DIR/$pin_file" 2>/dev/null || true)
		new_pins=$(cat "$PR_RENDER_DIR/$pin_file" 2>/dev/null || true)
		if [[ $old_pins != "$new_pins" ]]; then
			PIN_CHANGES=$((PIN_CHANGES + 1))
			pin_note="Offline coverage for ${pin_file%.pins}: source revisions changed from ${old_pins:-none} to ${new_pins:-none}. The preview uses local sources."
			echo "$pin_note"
			append_section "$pin_note

"
		fi
	done < <(find "$MAIN_RENDER_DIR" "$PR_RENDER_DIR" -type f -name "*.pins" -exec basename {} \; | sort -u)

	while IFS= read -r filename; do
		release_name=${filename%.yaml}

		main_file="$MAIN_RENDER_DIR/${release_name}.yaml"
		pr_file="$PR_RENDER_DIR/${release_name}.yaml"

		# Handle cases where one side failed to render
		if [ ! -f "$main_file" ] && [ ! -f "$pr_file" ]; then
			continue
		fi

		TOTAL_COUNT=$((TOTAL_COUNT + 1))
		# An unchanged render has no diff and no excerpt.
		if cmp -s "$main_file" "$pr_file"; then continue; fi

		# Normalize volatile fields before any diff or excerpt.
		redact_volatile "$main_file"
		redact_volatile "$pr_file"

		if [ ! -f "$main_file" ]; then
			echo "  ADDED: $release_name"
			CHANGED_COUNT=$((CHANGED_COUNT + 1))
			append_section "<details>
<summary><code>${release_name}</code> — new application</summary>

\`\`\`yaml
$(head -n 50 "$pr_file" | head -c "$MAX_APP_DIFF_CHARS")
\`\`\`
*(truncated — showing up to 50 lines)*

</details>

"
			continue
		fi

		if [ ! -f "$pr_file" ]; then
			echo "  REMOVED: $release_name"
			CHANGED_COUNT=$((CHANGED_COUNT + 1))
			append_section "<details>
<summary><code>${release_name}</code> — removed application</summary>

Application was removed or failed to render on the PR branch.

</details>

"
			continue
		fi

		# Run dyff
		local_diff=$("$DYFF" between --omit-header "$main_file" "$pr_file" 2>/dev/null) || true

		if [ -n "$local_diff" ]; then
			CHANGED_COUNT=$((CHANGED_COUNT + 1))
			echo "  CHANGED: $release_name"
			printf '%s\n' "$local_diff"
			# The log above keeps the full diff.
			if [ "${#local_diff}" -gt "$MAX_APP_DIFF_CHARS" ]; then
				local_diff="${local_diff:0:$MAX_APP_DIFF_CHARS}
... (truncated: the pr-checks log has the full diff)"
			fi
			append_section "<details>
<summary><code>${release_name}</code></summary>

\`\`\`diff
${local_diff}
\`\`\`

</details>

"
		fi
	done < <(find "$MAIN_RENDER_DIR" "$PR_RENDER_DIR" -type f -name "*.yaml" -exec basename {} \; | sort -u)

	echo ""
	echo "  $CHANGED_COUNT of $TOTAL_COUNT offline preview(s) have manifest changes"

	# Build the full comment
	if ((CHANGED_COUNT == 0 && PIN_CHANGES == 0 && ${#DIFF_BODY} == 0 && OMITTED == 0)); then
		COMMENT="${COMMENT_MARKER}
## Helm Manifest Diff

No manifest changes detected across $TOTAL_COUNT offline preview(s)."
	else
		COMMENT="${COMMENT_MARKER}
## Helm Manifest Diff

**$CHANGED_COUNT** of **$TOTAL_COUNT** offline preview(s) have manifest changes.

${DIFF_BODY}"
		if ((OMITTED)); then
			COMMENT+="Not shown (comment size limit; the pr-checks log has them): ${OMITTED} section(s)
"
		fi
	fi
	# Name the rendered head: a failed later run leaves this comment in place.
	COMMENT+="
<sub>Rendered at $(git rev-parse --short HEAD) against $(git rev-parse --short "$MAIN_REF").</sub>"

}

post_manifest_comment() {
	# Post or update PR comment. BUILDBUDDY_PULL_REQUEST_NUMBER is unset in this
	# action's env (the other reason the comment never posted), so fall back to
	# resolving the open PR from the checked-out branch via gh.
	PR_NUMBER="${BUILDBUDDY_PULL_REQUEST_NUMBER:-}"
	if [ -z "$PR_NUMBER" ] && [ -n "$GH_TOKEN" ]; then
		PR_NUMBER=$("$GH" pr list --head "$(git rev-parse --abbrev-ref HEAD)" \
			--state open --json number --jq '.[0].number // empty' 2>/dev/null || true)
	fi
	if [ -z "$PR_NUMBER" ]; then
		echo ""
		echo "No PR number found (not a PR build?). Printing diff to stdout:"
		echo ""
		echo "$COMMENT"
		exit 0
	fi

	if [ -z "$GH_TOKEN" ]; then
		echo ""
		echo "No GH_TOKEN — skipping PR comment. Diff output:"
		echo ""
		echo "$COMMENT"
		exit 0
	fi

	echo ""
	echo "==> Posting PR comment..."

	# Find existing comment by marker
	EXISTING_COMMENT_ID=$("$GH" api \
		"repos/{owner}/{repo}/issues/${PR_NUMBER}/comments" \
		--paginate \
		--jq ".[] | select(.body | startswith(\"$COMMENT_MARKER\")) | .id" \
		2>/dev/null | head -1) || true

	if [ -n "$EXISTING_COMMENT_ID" ]; then
		echo "  Updating existing comment $EXISTING_COMMENT_ID"
		"$GH" api \
			"repos/{owner}/{repo}/issues/comments/${EXISTING_COMMENT_ID}" \
			--method PATCH \
			--field body="$COMMENT" \
			--silent
	else
		echo "  Creating new comment"
		"$GH" pr comment "$PR_NUMBER" --body "$COMMENT"
	fi

	echo "Done!"

}

# Non-blocking — this is informational only, never fail the CI build
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
	main || echo "Manifest diff failed (non-fatal)"
fi
