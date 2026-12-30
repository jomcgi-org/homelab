#!/usr/bin/env bash
# Runs each gate from the packed layer, as an evaluator actor does.
set -euo pipefail

work=$(mktemp -d /tmp/oracle.XXXXXX) # the path of a Unix socket has 107 bytes
trap 'rm -rf "$work"' EXIT
tar -xzf "$1" -C "$work"
mkdir "$work/bin" "$work/tree" "$work/valgrind"
tar -xzf "$4" -C "$work/valgrind" usr/bin/valgrind usr/libexec/valgrind
export VALGRIND_LIB="$work/valgrind/usr/libexec/valgrind"
ln -s ../valgrind/usr/bin/valgrind "$work/bin/valgrind"
cp -L "$2" "$work/bin/everystate"
export PATH="$work/bin:$PATH" TMPDIR="$work"
OTP_INSTALL=$(realpath -s "$3")
export OTP_INSTALL
unset TEST_SRCDIR TEST_WORKSPACE RUNFILES_DIR # an actor has none of them
area=projects/session-mesh/envoy-module/evaluator
tar -chf - --exclude="$area" projects | tar -xf - -C "$work/tree"
mkdir "$work/tree/$area"
cp -L "$area/microbench.rs" "$work/tree/$area"
chmod -R u+w "$work/tree"
cd "$work/tree"
gate=$work/opt/envoy-oracle/gate

for name in unit loom envoy spec microbench bench; do
	echo "== $name"
	"$gate" "$name" >"$work/$name.log" 2>&1 || {
		tail -n 200 "$work/$name.log"
		exit 1
	}
done
for metric in warm_fast_path_p99_us warm_cookie_path_p99_us; do
	[[ $(grep -c "METRIC $metric=[0-9][0-9]*\$" "$work/bench.log") == 1 ]]
done

for metric in fast_path_ir fast_path_est_cycles fast_path_ns fast_path_allocs fast_path_alloc_bytes; do
	[[ $(grep -c "METRIC $metric=[0-9][0-9]*\.[0-9]*\$" "$work/microbench.log") == 1 ]]
done
# The counts have no noise. Only fast_path_ns is a time.
counts() { grep METRIC "$1" | grep -v fast_path_ns=; }
"$gate" microbench >"$work/again.log"
diff <(counts "$work/microbench.log") <(counts "$work/again.log")

fails() { # <gate> <text in its output>
	if "$gate" "$1" >"$work/fail.log" 2>&1 || ! grep -Fq "$2" "$work/fail.log"; then
		echo "gate $1 did not fail with: $2"
		tail -n 50 "$work/fail.log"
		exit 1
	fi
}
src=projects/session-mesh/envoy-module/src
# A patch that drops a test module or breaks the module does not pass.
cp $src/fast_path.rs "$work/fast_path.rs"
sed -i '/^#\[cfg(.*test/,$d' $src/fast_path.rs
fails unit "tests are missing"
cp "$work/fast_path.rs" $src/fast_path.rs
echo 'compile_error!("broken");' >>$src/headers.rs
fails envoy broken
# The oracle refuses a tree with other tests.
echo >>$src/conformance_test.rs
fails unit "does not belong to this tree"
