#!/usr/bin/env bash
# Run the wrapper with a stand-in for prettier that records its arguments.
set -euo pipefail

tmp="$(mktemp -d "${TEST_TMPDIR:-/tmp}/prettier-parallel.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
cp "$1" "$tmp/prettier-parallel.sh"
mkdir "$tmp/prettier_" "$tmp/calls"
cat >"$tmp/prettier_/prettier" <<'STUB'
#!/usr/bin/env bash
# Each process waits for a second one, so a serial run ends here with a timeout.
call="${0%/*}/../calls/$$"
printf '%s\n' "$@" >"$call"
if [[ $# -gt 2 ]]; then
	timeout 20 bash -c 'until [[ $(ls "$1" | wc -l) -gt 1 ]]; do sleep 0.05; done' _ "${call%/*}" || exit 3
fi
for file in "$@"; do [[ "$file" != *drift* ]] || exit 1; done
STUB
chmod +x "$tmp/prettier_/prettier"

files=()
for i in {01..30}; do files+=("dir/file $i.ts"); done
"$tmp/prettier-parallel.sh" --write --log-level=warn "${files[@]}"
for call in "$tmp/calls/"*; do
	diff <(printf '%s\n' --write --log-level=warn) <(head -n 2 "$call")
	tail -n +3 "$call"
done | sort >"$tmp/seen"
diff <(printf '%s\n' "${files[@]}") "$tmp/seen"
echo 'PASS: several processes run at once, and each file goes to one of them'

for position in 0 14 29; do
	broken=("${files[@]}")
	broken[position]="drift.ts"
	if "$tmp/prettier-parallel.sh" --check "${broken[@]}"; then
		echo "FAIL: a failure at file $position was lost" >&2
		exit 1
	fi
done
echo 'PASS: a failure of one process fails the run'

rm -r "$tmp/calls"
mkdir "$tmp/calls"
"$tmp/prettier-parallel.sh" --check one.ts
diff <(printf '%s\n' --check one.ts) "$tmp/calls/"*
echo 'PASS: one file goes to one process'

rm "$tmp/prettier_/prettier"
if "$tmp/prettier-parallel.sh" --check one.ts 2>"$tmp/missing"; then exit 1; fi
grep -F 'prettier not found' "$tmp/missing"
