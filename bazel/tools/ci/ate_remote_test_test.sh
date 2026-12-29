#!/usr/bin/env bash
# Exercise the actual wrapper and both Bazel calls without a warm actor.
set -euo pipefail
runner="${BASH_SOURCE[0]%/*}/ate-remote-test.sh"
if [[ -n "${TEST_SRCDIR:-}" ]]; then
	runner="$TEST_SRCDIR/_main/bazel/tools/ci/ate-remote-test.sh"
fi
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
ws="$tmp/ws"
out="$tmp/bazel output"
endpoint=grpc://nativelink.cache.example:50051
proxy=http://athens.cache.example:3000,https://proxy.golang.org,direct
cfg="$out/.nativelink-downloader.cfg"
mkdir -p "$ws/bazel/tools/ci" "$ws/bazel/sync" "$tmp/bin"
cat >"$ws/bazel/sync/sync-all.sh" <<'EOF'
#!/usr/bin/env bash
set -eu
[[ "$PWD" == "$BUILD_WORKSPACE_DIRECTORY" && -x "$HOMELAB_GAZELLE_BIN" ]]
echo "sync $HOMELAB_GAZELLE_BIN $NATIVELINK_ENDPOINT" >>trace
exit "${SYNC_STATUS:-0}"
EOF
cat >"$ws/bazel/tools/ci/affected-targets.sh" <<'EOF'
#!/usr/bin/env bash
set -eu
[[ "$1 $2 $3" == 'base-sha HEAD --' ]]
shift 3
"$BAZEL" query 'tests(//pkg:all)' "$@"
if [[ "${EMPTY:-0}" == 0 ]]; then printf '%s\n' //pkg:a //pkg:b; fi
exit "${QUERY_STATUS:-0}"
EOF
# Record the complete env -i command. Never invoke the host's Bazel.
cat >"$tmp/bin/env" <<'EOF'
#!/usr/bin/env bash
set -eu
[[ -d "$BAZEL_OUTPUT_USER_ROOT/.warm-home" && -d "$BAZEL_OUTPUT_USER_ROOT/.warm-tmp" ]]
for arg in "$@"; do
	case "$arg" in
	--target_pattern_file=*)
		echo --target_pattern_file >>trace
		cat "${arg#*=}" >>trace
		;;
	*) echo "$arg" >>trace ;;
	esac
done
if [[ " $* " == *" test "* ]]; then exit "${TEST_STATUS:-0}"; fi
EOF
chmod +x "$tmp/bin/env" "$ws/bazel/sync/sync-all.sh" "$ws/bazel/tools/ci/affected-targets.sh"
run_actor() {
	local want="$1" status=0
	shift
	: >"$ws/trace"
	PATH="$tmp/bin:$PATH" BAZEL_WARM_WORKSPACE="$ws" BAZEL_OUTPUT_USER_ROOT="$out" \
		BAZEL_INSTALL_BASE="$tmp/install" HOMELAB_GAZELLE_BIN="$tmp/bin/env" \
		BAZEL_DEPS_DIR="$tmp/bazel deps" NATIVELINK_ENDPOINT="$endpoint" GOPROXY="" "$runner" "$@" >"$tmp/log" 2>&1 || status=$?
	if [[ "$status" != "$want" ]]; then
		cat "$tmp/log" >&2
		echo "expected $want, got $status for $*" >&2
		exit 1
	fi
	if compgen -G "$out/.warm-tmp/ate-test.*" >/dev/null; then
		echo "temporary wrapper still present" >&2
		exit 1
	fi
}

client=(-i "HOME=$out/.warm-home" "TMPDIR=$out/.warm-tmp" "GOPATH=$out/.warm-home/go"
	"GOCACHE=$out/.warm-home/go-build" USER=root PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
	LANG=C.UTF-8 "GOPROXY=$proxy" /usr/local/bin/bazel --nohome_rc --max_idle_secs=0
	--host_jvm_args=-Xmx3g "--install_base=$tmp/install" "--output_user_root=$out")
downloader=(--experimental_remote_downloader=grpc://bb-remote-asset.cache.example:8981
	"--downloader_config=$cfg" "--repo_env=GOPROXY=$proxy")
sync="sync $tmp/bin/env $endpoint"
query=("${client[@]}" query 'tests(//pkg:all)' --config=nativelink "--remote_cache=$endpoint"
	"${downloader[@]}" --experimental_remote_downloader_local_fallback)
test_args=("${client[@]}" test --config=nativelink "--remote_executor=$endpoint" "--remote_cache=$endpoint"
	"${downloader[@]}" --build_tests_only --lockfile_mode=update --repository_cache= --repo_contents_cache=
	--test_output=errors --test_summary=short "--test_tag_filters=-no-remote-exec,-manual,-no-nativelink")

run_actor 2
endpoint="" run_actor 1 base-sha
grep -qF 'NATIVELINK_ENDPOINT' "$tmp/log"
[[ ! -s "$ws/trace" ]]
run_actor 0 base-sha
diff -u <(printf '%s\n' "$sync" "${query[@]}" "${test_args[@]}" --target_pattern_file //pkg:a //pkg:b) "$ws/trace"
grep -qF 'http://oci-mirror.cache.example:5000/v2/dockerhub/' "$cfg"
grep -qF 'http://oci-mirror.cache.example:5000/v2/ghcr/' "$cfg"
ln "$cfg" "$tmp/original"
run_actor 0 base-sha //pkg:a '//pkg:two words'
diff -u <(printf '%s\n' "$sync" "${test_args[@]}" -- //pkg:a '//pkg:two words') "$ws/trace"
[[ "$cfg" -ef "$tmp/original" ]]
[[ ! -e "$out/.vendor" ]]

# With the bazel-deps image, the query and the test use the same vendor directory.
mkdir -p "$tmp/bazel deps/+ext+repo"
touch "$tmp/bazel deps/VENDOR.bazel" "$tmp/bazel deps/@+ext+repo.marker"
vendor="--vendor_dir=$out/.vendor"
run_actor 0 base-sha
diff -u <(printf '%s\n' "$sync" "${query[@]/#--experimental_remote_downloader_local_fallback/$vendor
--experimental_remote_downloader_local_fallback}" \
	"${test_args[@]/#--build_tests_only/$vendor
--build_tests_only}" --target_pattern_file //pkg:a //pkg:b) "$ws/trace"
[[ "$out/.vendor/+ext+repo" -ef "$tmp/bazel deps/+ext+repo" ]]
rm -r "$tmp/bazel deps"
EMPTY=1 run_actor 0 base-sha
grep -qF 'no Bazel targets affected' "$tmp/log"
diff -u <(printf '%s\n' "$sync" "${query[@]}") "$ws/trace"
TEST_STATUS=4 run_actor 0 base-sha
grep -qF 'affected targets contain no tests' "$tmp/log"
TEST_STATUS=4 run_actor 4 base-sha //pkg:lib
TEST_STATUS=3 run_actor 3 base-sha
QUERY_STATUS=4 run_actor 4 base-sha
diff -u <(printf '%s\n' "$sync" "${query[@]}") "$ws/trace"
SYNC_STATUS=7 run_actor 7 base-sha
[[ "$(cat "$ws/trace")" == "$sync" ]]
