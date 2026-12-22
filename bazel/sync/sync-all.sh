#!/usr/bin/env bash
# Synchronize generated Bazel module, image, and ephemeral Go BUILD files.
set -euo pipefail

workspace="${BUILD_WORKSPACE_DIRECTORY:-}"
if [[ -z "$workspace" ]]; then
	workspace="$(git rev-parse --show-toplevel)"
fi
cd "$workspace"

# Fast path: sync non-Go generated files (zero-write when unchanged) and skip
# --seed-go / Gazelle / --post-gazelle when the hermetic Go input+output stamp matches.
if ./bazel/sync/bazel-sync --check-go-stamp; then
	exit 0
fi

./bazel/sync/bazel-sync --seed-go

repo_config="$workspace/bazel/generated.go_repo_config.WORKSPACE"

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
h = hashlib.sha256()
for rel in ("BUILD", "MODULE.bazel"):
    p = root / rel
    if p.is_file():
        h.update(rel.encode() + b"\0" + p.read_bytes() + b"\0")
helm_dir = root / "bazel/helm/gazelle"
if helm_dir.is_dir():
    for p in sorted(helm_dir.rglob("*.go")):
        h.update(p.relative_to(root).as_posix().encode() + b"\0" + p.read_bytes() + b"\0")
print(h.hexdigest())
PY
}

resolve_gazelle_bin() {
	if [[ -n "${HOMELAB_GAZELLE_BIN:-}" && -x "$HOMELAB_GAZELLE_BIN" ]]; then
		printf '%s\n' "$HOMELAB_GAZELLE_BIN"
		return 0
	fi
	if command -v homelab-gazelle >/dev/null 2>&1; then
		command -v homelab-gazelle
		return 0
	fi
	local cached="$workspace/bazel/.homelab-gazelle"
	local built="$workspace/bazel-bin/gazelle_binary_/gazelle_binary"
	local stamp_file="$workspace/bazel/.gazelle-binary.stamp"
	local want_stamp=""
	want_stamp="$(gazelle_stamp)"
	if [[ -x "$cached" && -f "$stamp_file" && "$(cat "$stamp_file")" == "$want_stamp" ]]; then
		printf '%s\n' "$cached"
		return 0
	fi
	local bazel_bin=""
	if bazel_bin="$(bazel_cmd)"; then
		# --remote_download_toplevel ensures the binary is materialized locally even
		# when --config=ci enables --remote_download_outputs=minimal.
		"$bazel_bin" build --config=ci --remote_download_toplevel //:gazelle_binary >&2
		if [[ -x "$built" ]]; then
			cp -fL "$built" "$cached.tmp"
			chmod 0755 "$cached.tmp"
			mv -f "$cached.tmp" "$cached"
			printf '%s\n' "$want_stamp" >"$stamp_file"
			printf '%s\n' "$cached"
			return 0
		fi
	fi
	return 1
}

if [[ -f "$repo_config" ]] && gazelle_bin="$(resolve_gazelle_bin)"; then
	BUILD_WORKSPACE_DIRECTORY="$workspace" \
		"$gazelle_bin" update -bzlmod -repo_config "$repo_config" -lang=go,proto
else
	bazel_bin="$(bazel_cmd)"
	"$bazel_bin" run //:gazelle --config=ci --remote_download_toplevel -- -lang=go,proto
fi

./bazel/sync/bazel-sync --post-gazelle --write-go-stamp
