#!/usr/bin/env bash
# Run TLC (the TLA+ model checker) over one spec + cfg, in one of two
# expectation modes. The tlc_test macro (defs.bzl) runs it as a Bazel test.
#
# TLC writes scratch state (a states/ dir, .st checkpoint droppings) next to
# the spec it checks, so the driver stages the spec + cfg into a writable
# mktemp workdir before running.
#
# Resource limits: TLC_STOP_AFTER seconds of wall time (default 1200) and a
# TLC_HEAP Java heap (default 1536m, under a 2 GiB harness). A run that hits
# either limit, or runs out of memory or disk, is INCOMPLETE and fails in
# both modes: resource exhaustion is never a pass.
#
# Before checking, the driver also proves the committed PlusCal translation is
# fresh: it re-runs pcal.trans on a copy of the spec and diffs, so an edit to the
# PlusCal algorithm block that was not re-translated fails loudly instead of
# checking a stale TLA+ body.
#
# Args:
#   $1 java anchor (the JRE's bin/java)
#   $2 tla2tools.jar
#   $3 spec .tla
#   $4 cfg
#   $5 output file (TLC output is captured here). "-" or empty: the test's
#      undeclared outputs directory, so Bazel keeps it as a test artifact.
#   $6 expectation: "pass" (TLC must find no error) or "fail" (a negative mode
#      that must still reproduce a known violation)
#   $7 expected invariant name (optional, fail mode only; "-" means none). When
#      present, the negative run must name this exact invariant as violated.
#   $8.. supporting TLA+ modules (use an empty $7 for pass mode)
set -euo pipefail

java_anchor="$1"
jar="$2"
spec="$3"
cfg="$4"
out="$5"
expect="$6"
expected_invariant="${7:-}"
if [ "$expected_invariant" = "-" ]; then
	expected_invariant=""
fi

stop_after="${TLC_STOP_AFTER:-1200}"
heap="${TLC_HEAP:-1536m}"

# Absolutize every input before we cd into the workdir (Bazel passes them
# relative to the runfiles or execution root).
abspath() {
	case "$1" in
	/*) printf '%s' "$1" ;;
	*) printf '%s/%s' "$(pwd)" "$1" ;;
	esac
}
if [ -z "$out" ] || [ "$out" = "-" ]; then
	out_dir="${TEST_UNDECLARED_OUTPUTS_DIR:-$(mktemp -d)}"
	out="$out_dir/$(basename "$cfg" .cfg).tlc.out"
fi
java_anchor="$(abspath "$java_anchor")"
jar="$(abspath "$jar")"
spec="$(abspath "$spec")"
cfg="$(abspath "$cfg")"
out="$(abspath "$out")"

java="$java_anchor"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# Stage the spec + cfg writable; TLC drops state/checkpoint dirs alongside them.
spec_name="$(basename "$spec")" # e.g. work_item_writer.tla
module="${spec_name%.tla}"      # e.g. work_item_writer
cp "$spec" "$work/$spec_name"
cp "$cfg" "$work/$(basename "$cfg")"
cfg_name="$(basename "$cfg")"

# Dependencies are explicit Bazel inputs. Stage them beside the root module.
for dependency in "${@:8}"; do
	cp "$dependency" "$work/$(basename "$dependency")"
done

cd "$work"

# --- Translation freshness check -------------------------------------------
# pcal.trans rewrites the .tla in place between the BEGIN/END TRANSLATION
# markers. Re-run it on a throwaway copy and diff against the committed spec: a
# difference means someone edited the PlusCal algorithm without re-translating.
# Pure TLA+ modules carry no algorithm block; pcal.trans hard-errors on them
# ("Beginning of algorithm string --algorithm not found"), so the freshness
# gate only applies to specs that actually contain PlusCal.
if ! grep -qE -- '--(fair +)?algorithm' "$spec_name"; then
	echo "no PlusCal block in $spec_name; skipping translation freshness check" >&2
else
	cp "$spec_name" "trans_check.tla"
	if ! "$java" -cp "$jar" pcal.trans -nocfg "trans_check.tla" >trans.log 2>&1; then
		echo "pcal.trans failed on $spec_name:" >&2
		cat trans.log >&2
		exit 1
	fi
	if ! diff -u "$spec_name" "trans_check.tla" >trans.diff; then
		echo "STALE PLUSCAL TRANSLATION in $spec_name:" >&2
		echo "The committed TLA+ translation does not match what pcal.trans produces" >&2
		echo "from the PlusCal block. Run 'java -cp tla2tools.jar pcal.trans $spec_name'" >&2
		echo "and commit the result. Diff (committed vs freshly translated):" >&2
		cat trans.diff >&2
		exit 1
	fi
	rm -f "trans_check.tla"
fi

# --- Model check ------------------------------------------------------------
# -Dtlc2.TLC.stopAfter bounds wall time so a runaway check cannot hang the
# action; -Xmx bounds the heap. TLC unpacks its standard modules into
# java.io.tmpdir, so each run gets its own to avoid races between runs. TLC
# exits 0 when the time bound fires, so both modes below also check that the
# queue drained.
set +e
"$java" -XX:+UseParallelGC -Xmx"$heap" -Djava.io.tmpdir="$work" \
	-Dtlc2.TLC.stopAfter="$stop_after" \
	-cp "$jar" tlc2.TLC -workers auto -config "$cfg_name" "$module" >"$out" 2>&1
tlc_rc=$?
set -e

# Resource exhaustion proves nothing in either mode.
if grep -qE 'OutOfMemoryError|No space left on device|GC overhead limit exceeded' "$out"; then
	echo "TLC INCOMPLETE: $spec_name ran out of memory or disk (heap $heap)." >&2
	echo "Resource exhaustion is never a pass. Output:" >&2
	cat "$out" >&2
	exit 1
fi
if [ "$tlc_rc" -eq 0 ] &&
	! grep -qE 'states generated, .*, 0 states left on queue' "$out"; then
	echo "TLC INCOMPLETE: $spec_name was NOT checked exhaustively. TLC exited 0" >&2
	echo "but its output does not report '0 states left on queue', so the state" >&2
	echo "space was truncated (most likely the ${stop_after}s stopAfter bound" >&2
	echo "fired) and a clean result proves nothing. Output:" >&2
	cat "$out" >&2
	exit 1
fi

if [ "$expect" = "pass" ]; then
	if [ "$tlc_rc" -ne 0 ]; then
		echo "TLC found an error checking $spec_name (expected: no error). Trace:" >&2
		cat "$out" >&2
		exit 1
	fi
	echo "TLC PASS: $spec_name checked clean (exhaustive)." >&2
	grep -E 'states generated|depth of the complete' "$out" >&2
elif [ "$expect" = "fail" ]; then
	# Negative mode: the model must still reproduce the known violation. A
	# zero exit means TLC found no error, i.e. the model went blind to the bug it
	# is meant to guard, so we fail. We also require the output to name an actual
	# invariant/temporal violation, so a TLC crash (also nonzero) is not mistaken
	# for a detection.
	if [ "$tlc_rc" -eq 0 ]; then
		echo "NEGATIVE MODE REGRESSED: TLC found NO error for $spec_name, but this" >&2
		echo "config exists to prove the model still detects a known bug. The" >&2
		echo "model has gone blind. Output:" >&2
		cat "$out" >&2
		exit 1
	fi
	if ! grep -qE 'Invariant|Temporal properties were violated|Action property .* is violated' "$out"; then
		echo "NEGATIVE MODE did not reproduce a violation for $spec_name: TLC exited" >&2
		echo "nonzero but its output names no invariant or temporal-property" >&2
		echo "violation (likely a crash, not a detection). Output:" >&2
		cat "$out" >&2
		exit 1
	fi
	if [ -n "$expected_invariant" ] &&
		! grep -qF "Invariant $expected_invariant is violated" "$out"; then
		echo "NEGATIVE MODE found the wrong violation for $spec_name: expected" >&2
		echo "Invariant $expected_invariant, but TLC did not name it as violated." >&2
		echo "Output:" >&2
		cat "$out" >&2
		exit 1
	fi
	echo "TLC negative mode OK: $spec_name reproduced the expected violation." >&2
	grep -E 'is violated|states generated' "$out" >&2
else
	echo "unknown expectation '$expect' (want 'pass' or 'fail')" >&2
	exit 1
fi
