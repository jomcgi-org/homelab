#!/usr/bin/env bash
set -euo pipefail

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
stat -Lc "%n %s bytes" "$1"
tar -xzf "$1" -C "$work"
mkdir "$work/tree" "$work/valgrind"
tar --warning=no-unknown-keyword -xzf "$2" -C "$work/valgrind" usr/bin/valgrind usr/libexec/valgrind
export VALGRIND_LIB="$work/valgrind/usr/libexec/valgrind"
export PATH="$work/valgrind/usr/bin:$PATH" TMPDIR="$work"
gate=$work/opt/discord-render-oracle/gate
area=projects/factory/discord/render
# Reconstruct only the inputs. Runfiles also contains the large layer archives.
cut -c67- "$work/opt/discord-render-oracle/oracle.sha256" >"$work/files"
tar -chf - -T "$work/files" "$area"/src/{chart,table,theme}.rs | tar -xf - -C "$work/tree"
chmod -R u+w "$work/tree"
cd "$work/tree"

"$gate" unit
"$gate" verify
for run in 1 2; do
	"$gate" microbench | tee "$work/$run.log"
	for metric in render_ir render_est_cycles render_ns render_allocs render_alloc_bytes; do
		[[ $(grep -Ec "METRIC $metric=[0-9]+\.[0-9]+$" "$work/$run.log") == 1 ]]
	done
	python3 - "$work/$run.log" <<'PYTHON'
import json, sys

with open(sys.argv[1]) as log:
    rows = log.readlines()
profile, = [json.loads(row.split(" ", 1)[1]) for row in rows if row.startswith("PROFILE_JSON ")]
assert profile["schema"] == "cachegrind_profile_v1" and profile["functions"]
metric, = [float(row.split("=")[1]) for row in rows if "METRIC render_est_cycles=" in row]
assert profile["total_est_cycles"] == metric
assert profile["lines"]
PYTHON
	grep METRIC "$work/$run.log" | grep -v render_ns= >"$work/$run.counts"
done
diff -u "$work/1.counts" "$work/2.counts"

fails() {
	local status=0
	"$gate" "$1" >"$work/fail.log" 2>&1 || status=$?
	if [[ $status != "$2" ]] || ! grep -Fq "$3" "$work/fail.log"; then
		cat "$work/fail.log"
		echo "gate $1 returned $status, expected $2 and '$3'"
		exit 1
	fi
}

# The old corpus stops at 12 columns. Raising the limit admits a 13th.
cp "$area/src/table.rs" "$work/table.rs"
sed -i 's/MAX_COLUMNS: usize = 12;/MAX_COLUMNS: usize = (12 + 1);/' "$area/src/table.rs"
fails unit 101 "table::audit::table_size_limits ... FAILED"
cp "$work/table.rs" "$area/src/table.rs"

# The module still builds when a patch drops its tests or changes an SVG byte.
sed -i '/^#\[cfg(test)\]/,$d' "$area/src/theme.rs"
fails unit 1 "tests are missing"
sed -i 's/<svg xmlns=/<svg  xmlns=/' "$area/src/table.rs"
fails verify 1 "renderer output changed"
echo >>projects/shared/design-system/tokens/survey/vega-lite.json
fails unit 70 "does not belong to this tree"
