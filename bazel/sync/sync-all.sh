#!/usr/bin/env bash
# Synchronize generated Bazel module, image, and ephemeral Go BUILD files.
set -euo pipefail

workspace="${BUILD_WORKSPACE_DIRECTORY:-}"
if [[ -z "$workspace" ]]; then
	workspace="$(git rev-parse --show-toplevel)"
fi
cd "$workspace"

repo_config="$workspace/bazel/generated.go_repo_config.WORKSPACE"
kept_gazelle="$workspace/bazel/.homelab-gazelle"
kept_stamp="$workspace/bazel/.gazelle-binary.stamp"

bazel_config_flags=(--config=ci)
if [[ -n "${NATIVELINK_ENDPOINT:-}" ]]; then
	bazel_config_flags=(
		--config=nativelink
		"--remote_executor=$NATIVELINK_ENDPOINT"
		"--remote_cache=$NATIVELINK_ENDPOINT"
	)
fi

bazel_cmd() {
	if command -v bazel >/dev/null 2>&1; then
		printf 'bazel\n'
	elif command -v bb >/dev/null 2>&1; then
		printf 'bb\n'
	else
		return 1
	fi
}

gazelle_stamp() {
	python3 - "$workspace" <<'PY'
import hashlib, pathlib, sys
root = pathlib.Path(sys.argv[1])
# The files that decide what //:gazelle_binary contains. A kept binary must not
# outlive a change of its code, Go version, modules or build options.
inputs = (
    ".bazelrc",
    ".bazelversion",
    "BUILD",
    "MODULE.bazel",
    "bazel/helm/gazelle",
    "bazel/patches",
    "bazel/remote.bazelrc",
    "bazel/sync/sync-all.sh",
    "bazel/tools/preset.bazelrc",
    "go.mod",
    "go.sum",
    "user.bazelrc",
)
h = hashlib.sha256()
for rel in inputs:
    top = root / rel
    for p in sorted(top.rglob("*")) if top.is_dir() else [top]:
        if p.is_file():
            h.update(p.relative_to(root).as_posix().encode() + b"\0" + p.read_bytes() + b"\0")
print(h.hexdigest())
PY
}

installed_gazelle() {
	if [[ -n "${HOMELAB_GAZELLE_BIN:-}" && -x "$HOMELAB_GAZELLE_BIN" ]]; then
		printf '%s\n' "$HOMELAB_GAZELLE_BIN"
	else
		command -v homelab-gazelle
	fi
}

# True when the last sync used a kept binary and an input of it changed since.
kept_gazelle_is_stale() {
	[[ -f "$kept_stamp" ]] && ! installed_gazelle >/dev/null &&
		[[ "$(cat "$kept_stamp")" != "$(gazelle_stamp)" ]]
}

resolve_gazelle_bin() {
	if installed_gazelle; then
		return 0
	fi
	local built="$workspace/bazel-bin/gazelle_binary_/gazelle_binary"
	local want_stamp=""
	want_stamp="$(gazelle_stamp)"
	if [[ -x "$kept_gazelle" && -f "$kept_stamp" && "$(cat "$kept_stamp")" == "$want_stamp" ]]; then
		printf '%s\n' "$kept_gazelle"
		return 0
	fi
	local bazel_bin=""
	if bazel_bin="$(bazel_cmd)"; then
		# --remote_download_toplevel ensures the binary is materialized locally even
		# when --config=ci enables --remote_download_outputs=minimal. A failed build
		# leaves the previous binary in place, and it must not get the new stamp.
		"$bazel_bin" build "${bazel_config_flags[@]}" --remote_download_toplevel //:gazelle_binary >&2 || return 1
		if [[ -x "$built" ]]; then
			cp -fL "$built" "$kept_gazelle.tmp"
			chmod 0755 "$kept_gazelle.tmp"
			mv -f "$kept_gazelle.tmp" "$kept_gazelle"
			printf '%s\n' "$want_stamp" >"$kept_stamp"
			printf '%s\n' "$kept_gazelle"
			return 0
		fi
	fi
	return 1
}

# Fast path: sync non-Go generated files (zero-write when unchanged) and skip
# --seed-go / Gazelle / --post-gazelle when the hermetic Go input+output stamp matches.
# A new generator can write other files from the same Go inputs, so it always runs.
if ! kept_gazelle_is_stale && ./bazel/sync/bazel-sync --check-go-stamp; then
	exit 0
fi

gazelle_plan="$(./bazel/sync/bazel-sync --seed-go --print-gazelle-dirs)"
gazelle_mode="full"
gazelle_dirs=()
if [[ -n "$gazelle_plan" ]]; then
	first_line=1
	while IFS= read -r line; do
		if [[ "$first_line" -eq 1 ]]; then
			gazelle_mode="$line"
			first_line=0
		elif [[ -n "$line" ]]; then
			gazelle_dirs+=("$line")
		fi
	done <<<"$gazelle_plan"
fi

if [[ "$gazelle_mode" == "skip" ]]; then
	:
elif [[ "$gazelle_mode" == "dirs" && "${#gazelle_dirs[@]}" -gt 0 ]]; then
	if [[ -f "$repo_config" ]] && gazelle_bin="$(resolve_gazelle_bin)"; then
		BUILD_WORKSPACE_DIRECTORY="$workspace" \
			"$gazelle_bin" update -bzlmod -repo_config "$repo_config" -lang=go,proto -r=false "${gazelle_dirs[@]}"
	else
		bazel_bin="$(bazel_cmd)"
		"$bazel_bin" run //:gazelle "${bazel_config_flags[@]}" --remote_download_toplevel -- -lang=go,proto -r=false "${gazelle_dirs[@]}"
	fi
else
	if [[ -f "$repo_config" ]] && gazelle_bin="$(resolve_gazelle_bin)"; then
		BUILD_WORKSPACE_DIRECTORY="$workspace" \
			"$gazelle_bin" update -bzlmod -repo_config "$repo_config" -lang=go,proto
	else
		bazel_bin="$(bazel_cmd)"
		"$bazel_bin" run //:gazelle "${bazel_config_flags[@]}" --remote_download_toplevel -- -lang=go,proto
	fi
fi

./bazel/sync/bazel-sync --post-gazelle --write-go-stamp
