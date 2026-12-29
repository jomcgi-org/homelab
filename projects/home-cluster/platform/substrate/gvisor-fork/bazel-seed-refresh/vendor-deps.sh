#!/usr/bin/env bash
# Vendor the large, stable external repositories for the read-only image
# ghcr.io/jomcgi-org/homelab/bazel-deps (.github/workflows/bazel-deps-image.yml).
#
# Usage: vendor-deps.sh <vendor_dir>
#
# Warm actors mount the image at /bazel-deps, and bazel-warm.sh, pr-checks.yml
# and ate-remote-test.sh pass it to Bazel with --vendor_dir. Bazel fetches each
# repository that is not in the image, or whose marker does not match.
#
# Run this from a checkout at /ws, with the output user root at /bazel-out. The
# markers of the Go modules and of the Python toolchain hash the output base and
# HOME, so with other paths Bazel does not use these repositories.
set -euo pipefail

vendor_dir="${1:?usage: vendor-deps.sh <vendor_dir>}"
out_root="${BAZEL_OUTPUT_USER_ROOT:-/bazel-out}"
bazel="${BAZEL:-/usr/local/bin/bazel}"

mkdir -p "${vendor_dir}" "${out_root}/.warm-home" "${out_root}/.warm-tmp"
run_dir="$(mktemp -d)"
trap 'rm -rf "${run_dir}"' EXIT

# The client environment of bazel-warm.sh, without its in-cluster caches.
bazel_cmd=(
	env -i
	"HOME=${out_root}/.warm-home"
	"TMPDIR=${out_root}/.warm-tmp"
	"GOPATH=${out_root}/.warm-home/go"
	"GOCACHE=${out_root}/.warm-home/go-build"
	"USER=root"
	"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	"LANG=C.UTF-8"
	"${bazel}"
	--nohome_rc
	"--output_user_root=${out_root}"
)
repo_flags=(
	--lockfile_mode=update
	--repository_cache=
	--repo_contents_cache=
)

retry() {
	local attempt
	for attempt in 1 2 3; do
		if "$@"; then
			return 0
		fi
		echo "vendor-deps: attempt ${attempt} failed" >&2
		sleep $((attempt * 5))
	done
	return 1
}

list_repos() {
	"${bazel_cmd[@]}" mod show_repo --all_repos --output=streamed_jsonproto \
		"${repo_flags[@]}" >"${run_dir}/repos.jsonl"
}
retry list_repos
# The marker of a Node.js repository hashes a dictionary in its order. An actor
# reads that dictionary, sorted, from MODULE.bazel.lock. The command above wrote
# that file, but Bazel also keeps the first, unsorted order in a second lockfile
# in the output base. Remove that one, so that the vendor command does the same.
"${bazel_cmd[@]}" shutdown
rm -f "${out_root}"/*/MODULE.bazel.lock

# Match names, not versions, so that a dependency bump needs no change here.
#
# Do not add these:
# - bazel_gazelle_go_repository_cache: each go_repository fetch writes to it, so
#   a read-only copy breaks the fetch of every Go module outside the image.
# - multitool.claude and multitool.op: proprietary binaries, and this image can
#   be public.
# - +tla+tla2tools: upstream replaced the v1.8.0 file, so a new fetch fails its
#   checksum.
python3 - "${run_dir}/repos.jsonl" >"${run_dir}/vendor-args" <<'PY'
import json
import re
import sys

PATTERNS = (
    r"rules_rust\+",
    r"rules_rust\+\+rust_host_tools\+rust_host_tools",
    r"rules_rust\+\+rust\+rust_linux_x86_64__(x86_64-unknown-linux-gnu|wasm32-unknown-unknown)__stable_tools",
    r"rules_go\+\+go_sdk\+main___download_0_linux_amd64",
    r"gazelle\+\+go_deps\+org_golang_google_api",
    r"rules_nodejs\+\+node\+nodejs_(linux_amd64|linux_arm64|darwin_arm64)",
    r"rules_nodejs\+\+node\+nodejs26_linux_amd64",
    r"rules_python\+\+python\+python_3_13_x86_64-unknown-linux-gnu-install_only_stripped",
    r"rules_multitool\+\+multitool\+multitool\."
    r"(argocd|bb|crane|gh|helm|ruff|shellcheck)\."
    r"(linux_x86_64|linux_arm64|macos_arm64)",
    r"rules_multitool\+\+multitool\+multitool\.(otelcol-contrib|rclone)\.linux_x86_64",
    r"rules_buf\+\+buf\+rules_buf_toolchains",
    r"rules_apko\+\+apko\+apko_linux_amd64",
    r"rules_oci\+\+oci\+"
    r"(codex_harness|envoy_distroless|pgvector_pg16|python_base)_linux_amd64",
    r"\+codex_binary\+factory_codex_binary",
    r"\+postgres\+postgres_test",
    r"\+itsaplan_fixture\+itsaplan_test",
    r"\+new_git_repository\+(itsaplan_source|kubernetes_json_schema_\w+)",
    r"\+multiarch_http_file\+"
    r"(promtool_\w+_linux_amd64|envoy_gateway_egctl|envoy_proxy_test_bin)",
    r"\+http_archive\+"
    r"(discord_lib_mermaid|discord_render_vl_convert|envtest_\w+_linux_amd64|libclang_linux_amd64)",
    r"\+erlang\+otp_ubuntu2204_amd64",
    r"\+tla\+temurin21_jre_linux_amd64",
    r"aspect_rules_js\+\+npm\+npm__at_sparticuz_chromium__[\d.]+",
    r"aspect_rules_js\+\+npm\+npm__at_cloudflare_workerd-linux-64__[\d.]+",
)

with open(sys.argv[1], encoding="utf-8") as lines:
    names = sorted({json.loads(line)["canonicalName"] for line in lines})
selected = []
for pattern in PATTERNS:
    matches = [name for name in names if re.fullmatch(pattern, name)]
    if not matches:
        print(f"::warning::vendor-deps: no repository matches {pattern}", file=sys.stderr)
    selected += matches
if len(selected) < len(PATTERNS) // 2:
    sys.exit(f"vendor-deps: only {len(selected)} of {len(names)} repositories match")
print("\n".join(f"--repo=@@{name}" for name in selected))
PY
mapfile -t vendor_args <"${run_dir}/vendor-args"
echo "vendor-deps: vendoring ${#vendor_args[@]} repositories"

retry "${bazel_cmd[@]}" vendor "--vendor_dir=${vendor_dir}" "${repo_flags[@]}" "${vendor_args[@]}"
"${bazel_cmd[@]}" shutdown

# `bazel vendor` rewrites a link into external/ as ../bazel-external/<repo>/...,
# which the kernel resolves beside the repository, in the image. Point it at the
# link that Bazel keeps in the writable .vendor of the actor. A plain removal
# breaks each repository with such a link, for example promtool and egctl.
rm -f "${vendor_dir}/bazel-external"
ln -s /bazel-out/.vendor/bazel-external "${vendor_dir}/bazel-external"
chmod -R a+rX "${vendor_dir}"
