#!/usr/bin/env bash
# ate-ci-runner exec has already applied the worktree delta in the warm actor.
set -euo pipefail

if [[ -z "${1:-}" ]]; then
	echo "usage: ate-remote-test.sh <base_sha> [explicit_target ...]" >&2
	exit 2
fi
base_sha="$1"
shift

ws="${BAZEL_WARM_WORKSPACE:-/ws}"
install_base="${BAZEL_INSTALL_BASE:-/bazel-install}"
out_root="${BAZEL_OUTPUT_USER_ROOT:-/bazel-out}"
gazelle="${HOMELAB_GAZELLE_BIN:-/usr/bin/homelab-gazelle}"
endpoint="${NATIVELINK_ENDPOINT:?NATIVELINK_ENDPOINT must be set in the ATE session}"
cd "$ws"
mkdir -p "$out_root/.warm-home" "$out_root/.warm-tmp"
run_dir="$(mktemp -d "$out_root/.warm-tmp/ate-test.XXXXXXXX")"
trap 'rm -rf "$run_dir"' EXIT

# Keep the cache URLs and file contents equal to bazel-warm.sh and pr-checks.yml.
downloader_flags=()
nl_host="${endpoint#*://}"
nl_host="${nl_host%%:*}"
if [[ "${nl_host}" == *.* ]]; then
	nl_domain="${nl_host#*.}"
	export GOPROXY="${GOPROXY:-http://athens.${nl_domain}:3000,https://proxy.golang.org,direct}"
	downloader_cfg="${out_root}/.nativelink-downloader.cfg"
	downloader_cfg_tmp="$run_dir/downloader.cfg"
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
	fi
	downloader_flags=(
		"--experimental_remote_downloader=grpc://bb-remote-asset.${nl_domain}:8981"
		"--downloader_config=${downloader_cfg}"
		"--repo_env=GOPROXY=${GOPROXY}"
	)
fi

# The read-only bazel-deps image. Keep this block equal to bazel-warm.sh.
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

BUILD_WORKSPACE_DIRECTORY="$ws" HOMELAB_GAZELLE_BIN="$gazelle" NATIVELINK_ENDPOINT="$endpoint" ./bazel/sync/sync-all.sh

# Use the same server and client environment for affected-targets.sh and test.
# A change here can restart the seed JVM or invalidate its repository rules.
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

warm_bazel="$run_dir/warm-bazel"
{
	echo '#!/usr/bin/env bash'
	printf 'exec '
	printf '%q ' "${bazel_cmd[@]}"
	echo '"$@"'
} >"$warm_bazel"
chmod 0755 "$warm_bazel"

targets=(-- "$@")
if [[ $# == 0 ]]; then
	# affected-targets.sh forwards these flags to each query. The nativelink
	# config also enables local downloader fallback for the test command.
	BAZEL="$warm_bazel" ./bazel/tools/ci/affected-targets.sh "$base_sha" HEAD -- \
		--config=nativelink "--remote_cache=$endpoint" "${downloader_flags[@]}" "${vendor_flags[@]}" \
		--experimental_remote_downloader_local_fallback >"$run_dir/targets"
	if [[ ! -s "$run_dir/targets" ]]; then
		echo "ci-local-affected: no Bazel targets affected; skipping bazel test"
		exit 0
	fi
	echo "ci-local-affected: running bazel test on $(wc -l <"$run_dir/targets") affected target(s)"
	targets=("--target_pattern_file=$run_dir/targets")
fi

status=0
"$warm_bazel" test \
	--config=nativelink \
	"--remote_executor=$endpoint" \
	"--remote_cache=$endpoint" \
	"${downloader_flags[@]}" \
	"${vendor_flags[@]}" \
	--build_tests_only \
	--lockfile_mode=update \
	--repository_cache= \
	--repo_contents_cache= \
	--test_output=errors \
	--test_summary=short \
	--test_tag_filters=-no-remote-exec,-manual,-no-nativelink \
	"${targets[@]}" || status=$?
if [[ $# == 0 && "$status" == 4 ]]; then
	echo "ci-local-affected: affected targets contain no tests; build succeeded"
	exit 0
fi
exit "$status"
