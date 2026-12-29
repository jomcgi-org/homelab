#!/usr/bin/env bash
# Incremental warm hook executed inside a trusted Agent Substrate maintenance
# actor by `ate-ci-runner agent` on POST /warm.
#
# Updates /ws to TARGET_REVISION, runs hermetic bazel-sync, and executes the
# exact same configured `bazel test --build_tests_only` command used by PR
# runners against NativeLink (:50051), whose workers fill the shared Action Cache.
# Substrate then synchronously suspends this actor and captures a reusable Tag
# so ephemeral PR runners fork in ~500ms with a hot Skyframe JVM.
set -euo pipefail

ws="${BAZEL_WARM_WORKSPACE:-/ws}"
install_base="${BAZEL_INSTALL_BASE:-/bazel-install}"
out_root="${BAZEL_OUTPUT_USER_ROOT:-/bazel-out}"
repo_url="${BAZEL_WARM_REPO_URL:-https://github.com/jomcgi-org/homelab.git}"
target_rev="${TARGET_REVISION:?TARGET_REVISION must be set by ate-ci-runner agent}"
endpoint="${NATIVELINK_ENDPOINT:?NATIVELINK_ENDPOINT must be set by tagRefresh}"

# Keep HOME, TMPDIR, and Go caches on the host-backed /bazel-out DurableDir
# instead of gVisor's RAM-backed root/tmpfs overlay (which otherwise fills the
# 10 GiB actor cgroup with ~7 GiB of downloaded/unpacked external repo files).
warm_tmp="${out_root}/.warm-tmp"
warm_home="${out_root}/.warm-home"
mkdir -p "${ws}" "${out_root}" "${warm_tmp}" "${warm_home}"
export HOME="${warm_home}"
export TMPDIR="${warm_tmp}"
export GOPATH="${warm_home}/go"
export GOCACHE="${warm_home}/go-build"
export USER="${USER:-root}"

# Derive sibling S3 pull-through cache endpoints (bb-remote-asset:8981,
# oci-mirror:5000, and athens:3000) from NATIVELINK_ENDPOINT when running
# in-cluster. Rewriting Docker Hub and GHCR /v2/ paths to oci-mirror lets
# bb-remote-asset cache public OCI manifests and layers in Garage S3 without
# Bearer-token 401 misses, with direct upstream URLs kept as fallback.
downloader_flags=()
nl_host="${endpoint#*://}"
nl_host="${nl_host%%:*}"
if [[ "${nl_host}" == *.* ]]; then
	nl_domain="${nl_host#*.}"
	export GOPROXY="${GOPROXY:-http://athens.${nl_domain}:3000,https://proxy.golang.org,direct}"
	downloader_cfg="${out_root}/.nativelink-downloader.cfg"
	downloader_cfg_tmp="$(mktemp)"
	cat >"${downloader_cfg_tmp}" <<EOF
# Generated for in-cluster NativeLink pull-through caching (HOME-2497).
rewrite ftp.gnu.org/(.*) https://ftpmirror.gnu.org/\$1
rewrite (?:index|registry-1)\\.docker\\.io/v2/(.*) http://oci-mirror.${nl_domain}:5000/v2/dockerhub/\$1
rewrite (?:index|registry-1)\\.docker\\.io/v2/(.*) https://index.docker.io/v2/\$1
rewrite ghcr\\.io/v2/(.*) http://oci-mirror.${nl_domain}:5000/v2/ghcr/\$1
rewrite ghcr\\.io/v2/(.*) https://ghcr.io/v2/\$1
EOF
	if ! cmp -s "${downloader_cfg_tmp}" "${downloader_cfg}" 2>/dev/null; then
		mv -f "${downloader_cfg_tmp}" "${downloader_cfg}"
	else
		rm -f "${downloader_cfg_tmp}"
	fi
	downloader_flags=(
		"--experimental_remote_downloader=grpc://bb-remote-asset.${nl_domain}:8981"
		"--downloader_config=${downloader_cfg}"
		"--repo_env=GOPROXY=${GOPROXY}"
	)
fi

# ---- 1. Incremental git sync into /ws ------------------------------------
if [[ ! -d "${ws}/.git" ]]; then
	git init -q "${ws}"
	git -C "${ws}" remote add origin "${repo_url}"
fi
cd "${ws}"
fetch_ok=0
for attempt in 1 2 3; do
	if git fetch --no-tags --depth=50 origin "${target_rev}"; then
		fetch_ok=1
		break
	fi
	if ((attempt < 3)); then
		sleep $((attempt * 2))
	fi
done
if ((fetch_ok == 0)); then
	echo "ERROR: git fetch origin ${target_rev} failed after 3 attempts" >&2
	exit 1
fi
current_head="$(git rev-parse HEAD 2>/dev/null || true)"
if [[ "${current_head}" != "${target_rev}" ]]; then
	git checkout -q -f "${target_rev}"
fi
# Each fetch adds a pack. In the foreground, so that no gc is in the snapshot.
git -C "${ws}" -c gc.autoDetach=false gc --auto --quiet ||
	echo "bazel-warm: WARNING: git gc --auto failed" >&2

# ---- 2. Build pure-Go /usr/bin/homelab-gazelle once per lineage ----------
gazelle_out="${out_root}/.gazelle-build"
tmp_gazelle="${out_root}/.gazelle-extract"
trap 'rm -rf "${gazelle_out}" "${tmp_gazelle}" "${warm_tmp}" "${warm_home}"' EXIT
rm -rf "${gazelle_out}" "${tmp_gazelle}"

gazelle_hash="$(
	python3 - "${ws}" <<'PY'
import hashlib, pathlib, sys
root = pathlib.Path(sys.argv[1])
# Keep in parity with gazelle_stamp() in bazel/sync/sync-all.sh so any Bazel,
# Go, patch, rc, or Gazelle extension change rebuilds /usr/bin/homelab-gazelle.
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
print(h.hexdigest()[:12])
PY
)"
stamp_file="${out_root}/.gazelle-hash"
if [[ ! -x /usr/bin/homelab-gazelle || "$(cat "${stamp_file}" 2>/dev/null || true)" != "${gazelle_hash}" ]]; then
	./bazel/sync/bazel-sync --seed-go
	/usr/local/bin/bazel \
		--nohome_rc \
		--install_base="${install_base}" \
		"--output_user_root=${gazelle_out}" \
		build \
		--config=nativelink \
		"--remote_executor=${endpoint}" \
		"--remote_cache=${endpoint}" \
		"${downloader_flags[@]}" \
		--remote_download_toplevel \
		--lockfile_mode=update \
		--repository_cache= \
		--repo_contents_cache= \
		--@rules_go//go/config:pure \
		-- //bazel/tools/image:gazelle_tar_linux_amd64
	mkdir -p "${tmp_gazelle}"
	tar --no-same-owner -xf bazel-bin/bazel/tools/image/gazelle_tar_linux_amd64.tar -C "${tmp_gazelle}"
	gazelle_pid="$(cat "${gazelle_out}"/*/server/server.pid.txt 2>/dev/null || true)"
	timeout 15 /usr/local/bin/bazel \
		--nohome_rc \
		--install_base="${install_base}" \
		"--output_user_root=${gazelle_out}" \
		shutdown || true
	if [[ -n "${gazelle_pid}" ]]; then
		kill -9 "${gazelle_pid}" 2>/dev/null || true
	fi
	rm -rf "${gazelle_out}" bazel-bin bazel-out bazel-testlogs bazel-ws
	install -m 0755 "${tmp_gazelle}/usr/bin/homelab-gazelle" /usr/bin/homelab-gazelle
	rm -rf "${tmp_gazelle}"
	printf '%s\n' "${gazelle_hash}" >"${stamp_file}"
fi

# ---- 3. Sync generated BUILD files (hermetic Go stamp) -------------------
BUILD_WORKSPACE_DIRECTORY="${ws}" HOMELAB_GAZELLE_BIN=/usr/bin/homelab-gazelle ./bazel/sync/sync-all.sh

# ---- 4. Use the repositories of the read-only bazel-deps image -----------
# The image volume holds the large external repositories (vendor-deps.sh), so
# that they add no bytes to the DurableDir snapshot. Bazel must write one link
# (bazel-external) in its vendor directory, so give it a directory of links to
# the image. Bazel fetches a repository that is not there. Keep this block and
# the use of vendor_flags equal in bazel-warm.sh, pr-checks.yml and
# ate-remote-test.sh: a different --vendor_dir invalidates the warm graph.
deps_dir="${BAZEL_DEPS_DIR:-/bazel-deps}"
vendor_flags=()
if [[ -f "${deps_dir}/VENDOR.bazel" ]]; then
	vendor_dir="${out_root}/.vendor"
	mkdir -p "${vendor_dir}"
	for link in "${vendor_dir}"/*; do
		name="${link##*/}"
		if [[ -L "${link}" && "${name}" != bazel-external && ! -e "${deps_dir}/${name}" ]]; then
			rm -f "${link}"
		fi
	done
	for entry in "${deps_dir}"/*; do
		name="${entry##*/}"
		if [[ "${name}" != bazel-external && ! "${vendor_dir}/${name}" -ef "${entry}" ]]; then
			ln -sfn "${entry}" "${vendor_dir}/${name}"
		fi
	done
	vendor_flags=("--vendor_dir=${vendor_dir}")
fi

# ---- 4a. Bazel client command shared by the steps below ------------------
# Keep Bazel's client environment strictly identical between bazel-warm.sh and
# pr-checks.yml via `env -i`. Any client-env drift (HOME, TMPDIR, GOPATH,
# GOCACHE, USER, PATH) invalidates Starlark repository rules (rules_python,
# rules_oci, gazelle_go_repository_tools, rules_multitool) on every PR boot.
bazel_cmd=(
	env -i
	"HOME=${out_root}/.warm-home"
	"TMPDIR=${out_root}/.warm-tmp"
	"GOPATH=${out_root}/.warm-home/go"
	"GOCACHE=${out_root}/.warm-home/go-build"
	"USER=root"
	"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	"LANG=C.UTF-8"
	"GOPROXY=${GOPROXY:-}"
	/usr/local/bin/bazel
	--nohome_rc
	--max_idle_secs=0
	--host_jvm_args=-Xmx3g
	"--install_base=${install_base}"
	"--output_user_root=${out_root}"
)

# ---- 4a.1. Replace a bloated Skyframe JVM --------------------------------
# Each snapshot keeps the server of the one before, so its RSS only grows. A
# restart loads the graph again from /bazel-out and fetches no repository.
max_jvm_rss_kb="${BAZEL_WARM_MAX_JVM_RSS_KB:-3670016}"
for pid_file in "${out_root}"/*/server/server.pid.txt; do
	[[ -r "${pid_file}" ]] || continue
	jvm_pid="$(<"${pid_file}")"
	jvm_rss_kb="$(awk '$1 == "VmRSS:" { print $2 }' "/proc/${jvm_pid}/status" 2>/dev/null || true)"
	echo "bazel-warm: Bazel server ${jvm_pid} RSS ${jvm_rss_kb:-unknown} KiB (limit ${max_jvm_rss_kb})"
	if [[ "${jvm_rss_kb}" =~ ^[0-9]+$ ]] && ((jvm_rss_kb > max_jvm_rss_kb)); then
		echo "bazel-warm: RSS is over the limit; restarting the Bazel server"
		timeout 120 "${bazel_cmd[@]}" shutdown ||
			echo "bazel-warm: WARNING: bazel shutdown failed" >&2
		break
	fi
done

# ---- 4b. Pre-warm PR parity-gate binaries into the AC + snapshot ---------
# `bazel test --build_tests_only` skips non-test binaries invoked via `bazel run`
# by pr-checks-bazel-fork-shadow.yml. Building them here with
# --remote_download_toplevel populates AC_MAIN_STORE and materializes
# their outputs in the warm tag so PR parity gates hit cache in seconds.
#
# Run this build before the test command below: its output flags differ, so the
# server would drop the warm test graph right before the snapshot.
parity_tools_build() {
	"${bazel_cmd[@]}" build \
		--config=nativelink \
		"--remote_executor=${endpoint}" \
		"--remote_cache=${endpoint}" \
		"${downloader_flags[@]}" \
		"${vendor_flags[@]}" \
		--experimental_check_output_files \
		--remote_download_toplevel \
		--lockfile_mode=update \
		--repository_cache= \
		--repo_contents_cache= \
		-- \
		//projects/home-cluster/platform/network-policy:consumer_dns_inventory \
		//projects/factory/reviewer/cmd/check-invariants \
		//bazel/tla:drift \
		//bazel/tools/format/invariants:check_invariants \
		//bazel/tools/format/doc_links:check_doc_links \
		//bazel/helm/gazelle:gazelle_test \
		@multitool//tools/shellcheck
}
# The first Bazel command of a cold lineage fetches repositories, so retry once.
if ! parity_tools_build; then
	echo "bazel-warm: parity tools build failed on attempt 1; retrying with warmed /bazel-out repos" >&2
	sleep 5
	parity_tools_build
fi

# ---- 4b.1. Prune external repositories of removed dependencies -----------
# A version bump of an npm, pip or apk package leaves its old repository in
# external/. `mod show_repo` lists each repository of the module graph, and
# prune_external.py deletes only what is not in that list. Pass the repository
# flags of the test command, or Bazel fetches repositories again. This runs
# before the test command, which then links the execroot without them.
prune_external_repos() {
	local active_repos="${warm_tmp}/active-repos.jsonl" output_base
	"${bazel_cmd[@]}" mod show_repo \
		--all_repos \
		--output=streamed_jsonproto \
		--config=nativelink \
		"--remote_cache=${endpoint}" \
		"${downloader_flags[@]}" \
		"${vendor_flags[@]}" \
		--lockfile_mode=update \
		--repository_cache= \
		--repo_contents_cache= \
		>"${active_repos}" || return
	output_base="$("${bazel_cmd[@]}" info output_base | tail -n 1 | tr -d '[:space:]')" || return
	python3 "${ws}/projects/home-cluster/platform/substrate/gvisor-fork/bazel-seed-refresh/prune_external.py" \
		"${output_base}" "${active_repos}"
}
prune_external_repos || echo "bazel-warm: WARNING: external prune failed" >&2

# ---- 4c. Warm configured test graph + populate the NativeLink AC ---------
# Keep this the last build or test command: the snapshot must hold the graph of
# the same `bazel test` flags that pr-checks.yml uses.
warm_rc=0
"${bazel_cmd[@]}" test \
	--config=nativelink \
	"--remote_executor=${endpoint}" \
	"--remote_cache=${endpoint}" \
	"${downloader_flags[@]}" \
	"${vendor_flags[@]}" \
	--build_tests_only \
	--lockfile_mode=update \
	--repository_cache= \
	--repo_contents_cache= \
	--test_output=errors \
	--test_summary=short \
	--test_tag_filters=-no-remote-exec,-manual,-no-nativelink \
	-- \
	//projects/... \
	//bazel/... \
	-//bazel/tools/ci:shellcheck_test \
	-//bazel/tools/mandoline/... \
	-//projects/factory/mandoline:mandoline_test \
	-//projects/factory/harness/... \
	-//projects/factory/reviewer/harness/... \
	-//projects/factory/v2/seeds/... \
	-//projects/factory-storyboard/harness/... || warm_rc=$?

# Retry once on transient repository fetch failures (for example proxy.golang.org
# TLS timeouts) while reusing every repo already fetched into /bazel-out.
if [[ "${warm_rc}" -ne 0 && "${warm_rc}" -ne 3 ]]; then
	echo "bazel-warm: transient exit ${warm_rc} on attempt 1; retrying with warmed /bazel-out repos" >&2
	sleep 5
	warm_rc=0
	"${bazel_cmd[@]}" test \
		--config=nativelink \
		"--remote_executor=${endpoint}" \
		"--remote_cache=${endpoint}" \
		"${downloader_flags[@]}" \
		"${vendor_flags[@]}" \
		--build_tests_only \
		--lockfile_mode=update \
		--repository_cache= \
		--repo_contents_cache= \
		--test_output=errors \
		--test_summary=short \
		--test_tag_filters=-no-remote-exec,-manual,-no-nativelink \
		-- \
		//projects/... \
		//bazel/... \
		-//bazel/tools/ci:shellcheck_test \
		-//bazel/tools/mandoline/... \
		-//projects/factory/mandoline:mandoline_test \
		-//projects/factory/harness/... \
		-//projects/factory/reviewer/harness/... \
		-//projects/factory/v2/seeds/... \
		-//projects/factory-storyboard/harness/... || warm_rc=$?
fi

# Exit 0 = all tests passed; exit 3 = build & analysis succeeded (Skyframe JVM
# and NativeLink AC are warm) with one or more test failures. Do not discard a
# warm snapshot over an individual test flake — PR checks enforce exit 0.
# Any other exit code (build/analysis/infra error) must fail the tag refresh.
if [[ "${warm_rc}" -eq 3 ]]; then
	echo "bazel-warm: WARNING: bazel test exited 3 (some tests failed, build/analysis warm); proceeding to snapshot tag" >&2
elif [[ "${warm_rc}" -ne 0 ]]; then
	exit "${warm_rc}"
fi

# ---- 5. Record warm Skyframe JVM metadata for PR runner verification -----
server_pid="$("${bazel_cmd[@]}" info server_pid | tail -n 1 | tr -d '[:space:]')"
# The server keeps the test results, so no later command needs the test logs.
rm -rf "${warm_tmp}" "${warm_home}" "${out_root}"/*/sandbox \
	"${out_root}"/*/execroot/_main/bazel-out/*/testlogs
printf '%s\n' "${server_pid}" >"${out_root}/.seed-server-pid"
printf '%s\n' "${target_rev}" >"${out_root}/.seed-commit"
du -h --max-depth=3 "${out_root}" 2>/dev/null | sort -h | tail -n 25 || true
