#!/usr/bin/env bash
# Run shellcheck_test.sh on a fixture repository with a stand-in checker, and
# on a second one with ShellCheck.
set -euo pipefail

script="$(realpath "$1")"
shellcheck="$(realpath "$2")"
tmp="$(mktemp -d "${TEST_TMPDIR:-/tmp}/shellcheck-test.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT

root="$tmp/root"
mkdir -p "$root/bazel/tools/ci" "$root/chart/templates" "$root/docs/templates" "$tmp/calls"
cp "$script" "$root/bazel/tools/ci/shellcheck_test.sh"
touch "$root/chart/Chart.yaml"
# A Helm template is no shell script. A templates directory without a chart is
# no Helm chart, so its scripts count.
touch "$root/chart/templates/hook.sh" "$root/docs/templates/example.sh"
for i in {01..40}; do touch "$root/script $i.sh"; done
git -C "$root" init -q
git -C "$root" add .
touch "$root/untracked.sh"

cat >"$tmp/checker" <<'STUB'
#!/usr/bin/env bash
# Each process waits for a second one, so a serial run ends here with a timeout.
calls="${0%/*}/calls"
printf '%s\n' "$@" >"$calls/$$"
timeout 20 bash -c 'until [[ $(ls "$1" | wc -l) -gt 1 ]]; do sleep 0.05; done' _ "$calls" || exit 3
for file in "$@"; do [[ "$file" != "$BROKEN" ]] || exit 1; done
STUB
chmod +x "$tmp/checker"
run() { (cd "$root" && BROKEN="$1" bash bazel/tools/ci/shellcheck_test.sh bazel/tools/ci/shellcheck_test.sh "$tmp/checker"); }

run none
for call in "$tmp/calls/"*; do
	diff <(printf '%s\n' --external-sources --severity=warning --format=gcc) <(sed '/^--$/,$d' "$call")
done
echo "PASS: ShellCheck gets only the flags that keep every warning"

expected="$(git -C "$root" ls-files -- '*.sh' | grep -v '^chart/templates/' | sort)"
actual="$(for call in "$tmp/calls/"*; do sed '1,/^--$/d' "$call"; done | sort)"
diff <(echo "$expected") <(echo "$actual")
echo "PASS: several processes run at once, and each script goes to one of them"

for broken in "bazel/tools/ci/shellcheck_test.sh" "script 20.sh" "script 40.sh"; do
	if run "$broken"; then
		echo "FAIL: the failure in $broken was lost" >&2
		exit 1
	fi
done
echo "PASS: a failure in one script fails the run"

# The library and its user are in different processes, because more than five
# scripts are between them.
sourced="$tmp/sourced"
mkdir -p "$sourced/bazel/tools/ci"
cp "$script" "$sourced/bazel/tools/ci/shellcheck_test.sh"
for i in {01..10}; do printf '#!/usr/bin/env bash\necho %s\n' "$i" >"$sourced/m$i.sh"; done
printf '#!/usr/bin/env bash\nexport names="one two"\n' >"$sourced/a_library.sh"
cat >"$sourced/z_user.sh" <<'USER'
#!/usr/bin/env bash
# shellcheck source=a_library.sh
source ./a_library.sh
echo "$names"
USER
git -C "$sourced" init -q
git -C "$sourced" add .
check_sourced() { (cd "$sourced" && bash bazel/tools/ci/shellcheck_test.sh bazel/tools/ci/shellcheck_test.sh "$shellcheck"); }

check_sourced
echo "PASS: a variable from a sourced script counts as assigned"

printf '#!/usr/bin/env bash\nexport names=(one two)\n' >"$sourced/a_library.sh"
if findings="$(check_sourced)"; then
	echo "FAIL: ShellCheck did not read the sourced script" >&2
	exit 1
fi
grep -q '^z_user.sh:.*\[SC2128\]$' <<<"$findings"
echo "PASS: a wrong use of a sourced variable fails the run"
