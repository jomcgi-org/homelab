#!/usr/bin/env bash
set -euo pipefail

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
stat -Lc "%n %s bytes" "$1"
tar -xzf "$1" -C "$work"
tar -xzf "$3" -C "$work"
export KANI_BIN="$work/opt/kani/bin/kani-offline"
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
TIMEFORMAT='gate oracle took %3R seconds'
time "$gate" oracle
TIMEFORMAT='gate kani took %3R seconds'
time "$gate" kani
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

# Neither the unit tests nor the benchmark corpus exercise these inputs.
table=$area/src/table.rs
cp "$table" "$work/original.rs"
check_mutation() {
	"$gate" unit
	"$gate" verify
	fails oracle 1 "$1"
	fails kani 1 "Verification failed for - $2"
	echo "$2: unit and verify passed, oracle and kani rejected the change"
	cp "$work/original.rs" "$table"
}

# A non-ASCII fast path lets C1 controls through.
sed -i '/^pub fn escape(text: &str) -> String {/a\    if !text.is_ascii() { return text.to_string(); }' "$table"
check_mutation 'escape("\u{80}")' equiv_escape_single_c1_and_latin1

sed -i "/^pub fn width(c: char) -> f64 {/a\\    if c == '⭐' { return 0.0; }" "$table"
check_mutation "U+2B50" equiv_width_all_unicode

# A. Check all entry points before the compiler discards disabled code.
sed -i '/^pub fn escape(text: &str) -> String {/a\    #[cfg(not(any(kani, oracle)))]\n    return text.to_string();' "$table"
for command in unit verify oracle kani microbench; do
	fails "$command" 1 "forbidden Rust token cfg"
done
echo "A rejected on all five commands"
cp "$work/original.rs" "$table"

# A2. An unreachable proof must not count as success.
sed -i '/^pub fn escape(text: &str) -> String {/a\    #[cfg(kani)]\n    kani::assume(false);' "$table"
fails kani 1 "forbidden Rust token cfg"
echo "A2 rejected before proof"
cp "$work/original.rs" "$table"

# Token boundaries, raw identifiers, forwarded macros and nested comments follow Rust syntax.
for token in 'cfg_attr(test, inline)' 'cfg ! (test)' 'cfg_select! { _ => {} }' 'r#kani' 'oracle' \
	'module_path !()' 'option_env !("HOME")' 'env !("HOME")' 'file !()' 'crate_name' \
	'std::env as build_env' 'std::env::args()' 'std::fs::read("x")' 'std::process::exit(0)' \
	'std::any::type_name::<u8>()' 'include_bytes!("/proc/self/cmdline")' 'include_str!("/proc/self/cmdline")' \
	'debug_assert!(true)' 'zz!(option_env "ORACLE_DIR")' 'zz!(file)' \
	'std::path::Path::new("/proc/self/exe").read_link()' 'std::panic::Location::caller()' \
	'#[track_caller] fn t() {}'; do
	printf '\nmacro_rules! probe { () => { %s }; }\n' "$token" >>"$area/src/chart.rs"
	fails unit 1 "forbidden Rust token"
	sed -i '$d' "$area/src/chart.rs"
done
# Named macro_rules! with a forbidden name is also caught.
printf '\nmacro_rules! kani { () => {}; }\n' >>"$area/src/chart.rs"
fails unit 1 "forbidden Rust token kani"
sed -i '$d' "$area/src/chart.rs"

# Macro-expanded and hex-escaped include_str! bypasses are caught by dep-info.
theme=$area/src/theme.rs
cp "$theme" "$work/theme.rs"
printf '\nconst _PROBE: &str = generated!("../../../../factory/discord/render/goldens/bar.json");\n' >>"$theme"
fails oracle 1 "unexpected source dependency"
cp "$work/theme.rs" "$theme"
printf '\nconst _PROBE: &str = include_str!(concat!("../../../../shared/design-system/tokens/survey/", "\\x2e\\x2e\\x2f\\x2e\\x2e\\x2f\\x2e\\x2e\\x2f\\x2e\\x2e\\x2ffactory\\x2fdiscord\\x2frender\\x2fgoldens\\x2fbar.json"));\n' >>"$theme"
fails oracle 1 "unexpected source dependency"
cp "$work/theme.rs" "$theme"

cat >>"$table" <<'RUST'
/* nested /* #[cfg(kani)] */ oracle */
const _: &str = r##"oracle " kani::assume(false) # env!("HOME")"##;
#[allow(dead_code)]
fn valid_file_neq(file: &str) -> bool { file != "a" }
RUST
"$gate" unit
cp "$work/original.rs" "$table"

# B. Truncated candidate output is rejected by compare.py even on exit 0.
python3 - "$work/opt/discord-render-oracle/compare.py" <<'PYTHON'
import subprocess, sys, tempfile
from pathlib import Path

with tempfile.TemporaryDirectory() as td:
    ref = Path(td) / "ref"
    cand = Path(td) / "cand"
    frame = (4).to_bytes(8, "little") + b"case" + (2).to_bytes(8, "little") + b"ok"
    ref.write_bytes(frame * 2)
    cand.write_bytes(frame)
    proc = subprocess.run([sys.executable, "-I", sys.argv[1], str(ref), str(cand)], capture_output=True, text=True)
    assert proc.returncode == 1 and "truncated candidate output" in proc.stderr, proc
PYTHON
echo "B rejected for truncated output"

# C. A wide cell after row 24 (including middle rows, not only the last row) changes the layout.
sed -i '/^fn limits(/,/^}/s/table.rows.iter()/table.rows.iter().take(24)/' "$table"
fails oracle 1 "seeded table"
cp "$work/original.rs" "$table"
sed -i '/^fn limits(/,/^}/s/table.rows.iter()/table.rows.iter().take(24).chain(table.rows.last())/' "$table"
fails oracle 1 "seeded table"
echo "C rejected for first-24 and first-24-plus-last shortcuts"
cp "$work/original.rs" "$table"

# D. Check even the roles the golden layouts do not use.
theme=$area/src/theme.rs
cp "$theme" "$work/theme.rs"
sed -i '/^pub fn colour(/a\    if role == "band" { return "#000000"; }' "$theme"
fails oracle 1 'colour("band")'
echo "D rejected for the band colour"
cp "$work/theme.rs" "$theme"

# A changed reference needs a new pin, even if the candidate agrees.
reference=$work/opt/discord-render-oracle/reference/theme.rs
sed -i '/^pub fn colour(/a\    if role == "band" { return "#000000"; }' "$reference"
cp "$reference" "$theme"
fails oracle 70 "reference output changed"
cp "$work/theme.rs" "$reference"
cp "$work/theme.rs" "$theme"

# The module still builds when a patch drops its tests or changes an SVG byte.
sed -i '/^#\[cfg(test)\]/,$d' "$area/src/theme.rs"
fails unit 1 "tests are missing"
sed -i 's/<svg xmlns=/<svg  xmlns=/' "$area/src/table.rs"
fails verify 1 "renderer output changed"
echo >>projects/shared/design-system/tokens/survey/vega-lite.json
fails unit 70 "does not belong to this tree"
