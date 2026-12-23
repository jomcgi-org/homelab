#!/usr/bin/env bash
# Run shellcheck_test.sh on a fixture repository with a stand-in checker.
set -euo pipefail

script="$(realpath "$1")"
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
