#!/usr/bin/env bash
# Hermetic contract tests for the final chart versus image result assertion.

set -o errexit -o nounset -o pipefail

SCRIPT_REL="bazel/helm/verify-published-images.sh"
SCRIPT=""
for candidate in \
	"${RUNFILES_DIR:-}/_main/${SCRIPT_REL}" \
	"${TEST_SRCDIR:-}/_main/${SCRIPT_REL}" \
	"${BASH_SOURCE[0]%/*}/verify-published-images.sh"; do
	if [[ -f "$candidate" ]]; then
		SCRIPT="$candidate"
		break
	fi
done
if [[ -z "$SCRIPT" ]]; then
	echo "ERROR: cannot locate verify-published-images.sh in runfiles" >&2
	exit 1
fi
SCRIPT="$(cd "$(dirname "$SCRIPT")" && pwd)/$(basename "$SCRIPT")"

YQ=$(realpath "${1:-$(command -v yq)}")
export YQ
export PULL_DELAYS="0 0 0"
TMP="${TEST_TMPDIR:-$(mktemp -d)}"
FAILURES=0
RUN="source-commit-123"
REPO="ghcr.io/jomcgi/homelab/projects/demo/image"
EXTRA_REPO="ghcr.io/jomcgi/homelab/projects/extra/image"
INDEX_DIGEST="sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
STALE_DIGEST="sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
# The last field of a chart record. The receipt on main uses it.
CONTENT="sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"

pass() { echo "  PASS: $1"; }
fail() {
	echo "  FAIL: $1" >&2
	echo "$2" | sed 's/^/        /' >&2
	FAILURES=$((FAILURES + 1))
}

setup() {
	CASE="$1"
	CASE_DIR="$TMP/$CASE"
	mkdir -p "$CASE_DIR/projects/demo/chart" \
		"$CASE_DIR/bazel-bin/projects/demo/chart" "$CASE_DIR/records"
	printf 'name: demo\nversion: 1.2.3\n' >"$CASE_DIR/projects/demo/chart/Chart.yaml"
	printf '%s\n' '//projects/demo/chart:chart.push' >"$CASE_DIR/chart-targets"
	printf '%s\n' "projects/demo/chart 1.2.3 $CONTENT" >"$CASE_DIR/records/demo"
	: >"$CASE_DIR/results"
	: >"$CASE_DIR/final.values"
	: >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"

	cat >"$CASE_DIR/helm" <<'STUB'
#!/usr/bin/env bash
if [[ "${1:-}" != "show" || "${2:-}" != "values" ]]; then
  exit 2
fi
case "${3:-}" in
  */chart.package.tgz) cat "$3" ;;
  oci://*)
    case_dir="${0%/*}"
    if [[ -n "${PULLS_AT_ONCE:-}" ]]; then
      # Answer only while the other pulls run too.
      : >"$case_dir/pulls/${3##*/}"
      for _ in {1..50}; do
        [[ $(ls "$case_dir/pulls" | wc -l) -lt $PULLS_AT_ONCE ]] || break
        sleep 0.1
      done
      [[ $(ls "$case_dir/pulls" | wc -l) -ge $PULLS_AT_ONCE ]] || exit 1
    fi
    if [[ -n "${FAIL_FIRST:-}" ]]; then
      echo >>"$case_dir/pulls/${3##*/}"
      [[ $(wc -l <"$case_dir/pulls/${3##*/}") -gt $FAIL_FIRST ]] || exit 1
    fi
    values="$case_dir/published/${3##*/}-$5"
    [[ -f "$values" ]] || values="${FINAL_VALUES:-}"
    [[ -n "$values" && -f "$values" ]] || exit 1
    cat "$values"
    [[ "${3##*/}" != "${FAIL_AFTER_OUTPUT:-}" ]] || exit 1
    ;;
  *) exit 2 ;;
esac
STUB
	chmod +x "$CASE_DIR/helm"
}

candidate_values() {
	cat <<EOF
image:
  repository: ${REPO}
  tag: desired-input
  digest: ${1}
thirdParty:
  repository: docker.io/library/busybox
  digest: sha256:cccc
tagOnly:
  repository: ghcr.io/jomcgi/homelab/tools/tag-only
  tag: main
EOF
}

final_values() {
	cat <<EOF
image:
  repository: ${REPO}
  tag: published
  digest: ${1}
thirdParty:
  repository: docker.io/library/busybox
  digest: sha256:dddd
tagOnly:
  repository: ghcr.io/jomcgi/homelab/tools/tag-only
  tag: main
EOF
}

run_case() {
	(
		cd "$CASE_DIR"
		HELM="$CASE_DIR/helm" FINAL_VALUES="${FINAL_VALUES_OVERRIDE:-$CASE_DIR/final.values}" \
			bash "$SCRIPT" "$RUN" "$CASE_DIR/results" "$CASE_DIR/records" \
			"$CASE_DIR/chart-targets" "$CASE_DIR/bazel-bin"
	) 2>&1
}

echo "verify-published-images.sh"

# Run the factory branch with eleven independent repository identities.
setup factory
cd "$CASE_DIR"
mkdir -p projects/factory/chart bazel-bin/projects/factory/chart
printf 'name: factory\n' >projects/factory/chart/Chart.yaml
echo '//projects/factory/chart:chart.push' >chart-targets
echo "projects/factory/chart 1.2.3 $CONTENT" >records/factory
factory_archive=bazel-bin/projects/factory/chart/chart.package.tgz
python3 - "$factory_archive" results "$RUN" "$INDEX_DIGEST" <<'PY'
import sys
archive, results, run_id, digest = sys.argv[1:5]
paths = (
    "broker.image",
    "factoryRun.image",
    "githubReceiver.image",
    "itsaplan.webImage",
    "observe.image",
    "v2.artifacts.image",
    "v2.seeds.claudeImage",
    "v2.seeds.codexImage",
    "v2.seeds.evaluatorImage",
    "v2.seeds.replayEvaluatorImage",
    "v2.temporal.image",
    "v2.worker.image",
)
tree = {}
res_lines = []
for path in paths:
    slug = path.replace(".", "-")
    repo = f"ghcr.io/jomcgi/homelab/{slug}"
    cur = tree
    parts = path.split(".")
    for part in parts[:-1]:
        cur = cur.setdefault(part, {})
    cur[parts[-1]] = {"repository": repo, "digest": digest}
    res_lines.append(f"{run_id}\tpushed\t//projects/{slug}:image.push\t{repo}\t{digest}\n")

def emit(node, indent=0):
    out = []
    for k, v in node.items():
        if isinstance(v, dict):
            out.append(" " * indent + f"{k}:\n")
            out.extend(emit(v, indent + 2))
        else:
            out.append(" " * indent + f"{k}: {v}\n")
    return out

with open(archive, "w") as fh:
    fh.writelines(emit(tree))
with open(results, "w") as fh:
    fh.writelines(res_lines)
PY
cp "$factory_archive" projects/factory/chart/values.yaml
cp "$factory_archive" final.values
if out=$(run_case); then pass "complete factory pins"; else fail "complete factory pins" "$out"; fi
# Only the candidate broker digest changes. The published chart still
# agrees with the same-run registry result at every key.
sed "/^broker:/,/^factoryRun:/s/$INDEX_DIGEST/$STALE_DIGEST/" final.values >"$factory_archive"
if out=$(run_case); then
	fail "factory candidate digest mismatch" "accepted a different candidate broker digest"
elif [[ "$out" == *"per-key pin verification failed"* ]]; then
	pass "factory candidate digest mismatch"
else
	fail "factory candidate digest mismatch diagnostics" "$out"
fi
for defect in missing swapped; do
	key=broker.image
	if [[ "$defect" == missing ]]; then key=v2.seeds.evaluatorImage; fi
	case "$defect" in
	missing) sed '/^    evaluatorImage:/,/^    replayEvaluatorImage:/{ /digest:/d; }' projects/factory/chart/values.yaml ;;
	swapped) sed 's@homelab/broker-image$@homelab/observe-image@' projects/factory/chart/values.yaml ;;
	esac >"$factory_archive"
	cp "$factory_archive" final.values
	if out=$(run_case); then
		fail "factory $defect pin" "matching invalid artifacts passed"
	elif [[ "$out" == *"$key"* && "$out" == *"per-key pin verification failed"* ]]; then
		pass "factory $defect pin"
	else
		fail "factory $defect pin diagnostics" "$out"
	fi
done

# The candidate archive defines membership only. Its desired digest deliberately
# differs from both the pushed tag result and final artifact, proving the test
# compares independent publication evidence rather than desired input twice.
setup matching-changed
candidate_values "$STALE_DIGEST" >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
final_values "$INDEX_DIGEST" >"$CASE_DIR/final.values"
printf '%s\tpushed\t%s\t%s\t%s\n' "$RUN" '//projects/demo:image.push' "$REPO" "$INDEX_DIGEST" >"$CASE_DIR/results"
if out=$(run_case); then
	pass "matching changed multi-platform index digest passes from final artifact bytes"
else
	fail "matching changed image" "$out"
fi

# Single-quoted YAML values are the same pins as unquoted ones.
setup single-quoted
candidate_values "'${STALE_DIGEST}'" >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
final_values "'${INDEX_DIGEST}'" >"$CASE_DIR/final.values"
printf '%s\tskipped\t%s\t%s\t%s\n' "$RUN" '//projects/demo:image.push' "$REPO" "$INDEX_DIGEST" >"$CASE_DIR/results"
if out=$(run_case); then
	pass "single-quoted digest pins match the image result"
else
	fail "single-quoted digest pins" "$out"
fi

# Only the enclosing pair of quotes is removed: an apostrophe inside a
# double-quoted pin stays, so the malformed pin fails.
setup quote-inside-pin
candidate_values "\"${STALE_DIGEST}\"" >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
final_values "\"${INDEX_DIGEST}'\"" >"$CASE_DIR/final.values"
printf '%s\tpushed\t%s\t%s\t%s\n' "$RUN" '//projects/demo:image.push' "$REPO" "$INDEX_DIGEST" >"$CASE_DIR/results"
if out=$(run_case); then
	fail "apostrophe inside a double-quoted pin" "expected non-zero"
elif [[ "$out" == *"observed=${INDEX_DIGEST}'"* && "$out" == *"published pin does not match pushed manifest"* ]]; then
	pass "an apostrophe inside a double-quoted pin is kept and fails"
else
	fail "apostrophe inside a double-quoted pin diagnostics" "$out"
fi

# A stale final pin fails even when it equals the candidate's desired input.
setup stale-pin
candidate_values "$STALE_DIGEST" >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
final_values "$STALE_DIGEST" >"$CASE_DIR/final.values"
printf '%s\tpushed\t%s\t%s\t%s\n' "$RUN" '//projects/demo:image.push' "$REPO" "$INDEX_DIGEST" >"$CASE_DIR/results"
if out=$(run_case); then
	fail "stale pin mismatch" "expected non-zero"
elif [[ "$out" == *"run=${RUN}"* && "$out" == *"chart=demo"* &&
	"$out" == *"image=${REPO}"* && "$out" == *"expected=${INDEX_DIGEST}"* &&
	"$out" == *"observed=${STALE_DIGEST}"* ]]; then
	pass "stale pin fails with concise run, chart, image, expected and observed diagnostics"
else
	fail "stale pin diagnostics" "$out"
fi

# The expected pin still matches; only the final artifact broadens membership.
setup extra-first-party-pin
candidate_values "$INDEX_DIGEST" >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
final_values "$INDEX_DIGEST" >"$CASE_DIR/final.values"
printf 'extra:\n  repository: %s\n  digest: %s\n' "$EXTRA_REPO" "$STALE_DIGEST" >>"$CASE_DIR/final.values"
printf '%s\tpushed\t%s\t%s\t%s\n' "$RUN" '//projects/demo:image.push' "$REPO" "$INDEX_DIGEST" >"$CASE_DIR/results"
if out=$(run_case); then
	fail "extra first-party pin" "verifier incorrectly succeeded: $out"
elif [[ "$out" == "ERROR: publish verification run=${RUN} chart=demo image=${EXTRA_REPO} expected=absent observed=${STALE_DIGEST} (unexpected first-party pin in final artifact)"$'\n'"1 published image verification failure(s)" ]]; then
	pass "extra first-party pin is the only verification failure"
else
	fail "extra first-party pin diagnostics" "$out"
fi

setup extra-third-party-pin
candidate_values "$INDEX_DIGEST" >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
final_values "$INDEX_DIGEST" >"$CASE_DIR/final.values"
printf 'extra:\n  repository: docker.io/library/alpine\n  digest: %s\n' "$STALE_DIGEST" >>"$CASE_DIR/final.values"
printf '%s\tpushed\t%s\t%s\t%s\n' "$RUN" '//projects/demo:image.push' "$REPO" "$INDEX_DIGEST" >"$CASE_DIR/results"
if out=$(run_case); then
	pass "extra third-party pin in final artifact passes"
else
	fail "extra third-party pin" "$out"
fi

setup missing-push-result
candidate_values "$INDEX_DIGEST" >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
final_values "$INDEX_DIGEST" >"$CASE_DIR/final.values"
if out=$(run_case); then
	fail "missing push result" "expected non-zero"
elif [[ "$out" == *"one same-run push result"* && "$out" == *"missing or ambiguous image evidence"* ]]; then
	pass "missing expected push result fails closed"
else
	fail "missing push result diagnostics" "$out"
fi

setup missing-final-artifact
candidate_values "$INDEX_DIGEST" >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
printf '%s\tpushed\t%s\t%s\t%s\n' "$RUN" '//projects/demo:image.push' "$REPO" "$INDEX_DIGEST" >"$CASE_DIR/results"
FINAL_VALUES_OVERRIDE="$CASE_DIR/does-not-exist"
if out=$(run_case); then
	fail "missing final artifact" "expected non-zero"
elif [[ "$out" == *"final artifact bytes unavailable"* && "$out" == *"observed=missing"* ]]; then
	pass "missing final artifact bytes fail closed"
else
	fail "missing final artifact diagnostics" "$out"
fi
unset FINAL_VALUES_OVERRIDE

setup missing-final-pin
candidate_values "$INDEX_DIGEST" >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
printf 'other:\n  repository: docker.io/library/busybox\n  digest: sha256:dddd\n' >"$CASE_DIR/final.values"
printf '%s\tpushed\t%s\t%s\t%s\n' "$RUN" '//projects/demo:image.push' "$REPO" "$INDEX_DIGEST" >"$CASE_DIR/results"
if out=$(run_case); then
	fail "missing final pin" "expected non-zero"
elif [[ "$out" == *"final artifact pin unavailable"* && "$out" == *"observed=missing"* ]]; then
	pass "missing expected pin in final artifact fails closed"
else
	fail "missing final pin diagnostics" "$out"
fi

setup valid-skipped
candidate_values "$INDEX_DIGEST" >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
final_values "$INDEX_DIGEST" >"$CASE_DIR/final.values"
printf '%s\tskipped\t%s\t%s\t%s\n' "$RUN" '//projects/demo:image.push' "$REPO" "$INDEX_DIGEST" >"$CASE_DIR/results"
if out=$(run_case); then
	pass "legitimately unchanged image passes with registry provenance"
else
	fail "valid unchanged image" "$out"
fi

setup stale-invocation
candidate_values "$INDEX_DIGEST" >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
final_values "$INDEX_DIGEST" >"$CASE_DIR/final.values"
printf '%s\tpushed\t%s\t%s\t%s\n' 'older-commit' '//projects/demo:image.push' "$REPO" "$INDEX_DIGEST" >"$CASE_DIR/results"
if out=$(run_case); then
	fail "stale invocation evidence" "expected non-zero"
elif [[ "$out" == *"expected=run=${RUN}"* && "$out" == *"observed=run=older-commit"* ]]; then
	pass "wrong-run image evidence fails closed"
else
	fail "stale invocation diagnostics" "$out"
fi

# Three charts with their own versions and pins. The verifier pulls them at the
# same time and must compare each chart with its own published values.
charts() {
	setup "$1"
	mkdir "$CASE_DIR/published" "$CASE_DIR/pulls"
	rm "$CASE_DIR/final.values" "$CASE_DIR/records/demo"
	: >"$CASE_DIR/chart-targets"
	local chart digest
	for chart in one two three; do
		mkdir -p "$CASE_DIR/projects/$chart/chart" "$CASE_DIR/bazel-bin/projects/$chart/chart"
		printf 'name: %s\n' "$chart" >"$CASE_DIR/projects/$chart/chart/Chart.yaml"
		echo "//projects/$chart/chart:chart.push" >>"$CASE_DIR/chart-targets"
		echo "projects/$chart/chart 1.0.${#chart} $CONTENT" >"$CASE_DIR/records/$chart"
		digest="sha256:$(printf '%s' "$chart" | sha256sum | cut -c1-64)"
		printf 'image:\n  repository: ghcr.io/jomcgi/homelab/%s\n  digest: %s\n' "$chart" "$digest" |
			tee "$CASE_DIR/published/$chart-1.0.${#chart}" \
				>"$CASE_DIR/bazel-bin/projects/$chart/chart/chart.package.tgz"
		printf '%s\tskipped\t//projects/%s:image.push\tghcr.io/jomcgi/homelab/%s\t%s\n' \
			"$RUN" "$chart" "$chart" "$digest" >>"$CASE_DIR/results"
	done
}
charts pulls-at-once
if out=$(PULLS_AT_ONCE=3 run_case); then
	pass "pulls the published charts at the same time"
else
	fail "pulls the published charts at the same time" "$out"
fi

# A registry error does not stop the publish while an attempt is left. This
# case uses the delays of the script.
charts two-registry-errors
if out=$(PULL_DELAYS='' FAIL_FIRST=2 run_case); then
	pass "pulls a chart again after a registry error"
else
	fail "pulls a chart again after a registry error" "$out"
fi

charts lasting-registry-error
if out=$(FAIL_FIRST=3 run_case); then
	fail "a lasting registry error" "expected non-zero"
elif [[ "$out" == *"3 published image verification failure(s)" ]]; then
	pass "a lasting registry error fails closed"
else
	fail "lasting registry error diagnostics" "$out"
fi

charts one-missing-chart
rm "$CASE_DIR/published/two-1.0.3"
if out=$(run_case); then
	fail "one missing chart" "expected non-zero"
elif [[ "$out" == "ERROR: publish verification run=${RUN} chart=two image=- expected=published artifact 1.0.3 observed=missing (final artifact bytes unavailable)"$'\n'"1 published image verification failure(s)" ]]; then
	pass "a missing chart is the only verification failure"
else
	fail "one missing chart diagnostics" "$out"
fi

# Output before a failure is not the chart, even when it looks complete.
charts failed-pull
if out=$(FAIL_AFTER_OUTPUT=three run_case); then
	fail "failed pull" "expected non-zero"
elif [[ "$out" == *"chart=three"*"final artifact bytes unavailable"* && "$out" == *"1 published image verification failure(s)" ]]; then
	pass "a failed pull fails closed, whatever it printed"
else
	fail "failed pull diagnostics" "$out"
fi

# A chart that deploys only third-party images has no first-party set to pin.
third_party_values() {
	printf 'image:\n  repository: ghcr.io/kagent-dev/kagent/controller\n  tag: 1.0.1\n  digest: sha256:eeee\n'
}
setup third-party-only
third_party_values >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
third_party_values >"$CASE_DIR/final.values"
printf '%s\tpushed\t%s\t%s\t%s\n' "$RUN" '//projects/other:image.push' "$REPO" "$INDEX_DIGEST" >"$CASE_DIR/results"
if out=$(run_case); then
	pass "chart with no first-party images passes once its artifact is published"
else
	fail "third-party-only chart" "$out"
fi

setup third-party-only-extra-first-party
third_party_values >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
third_party_values >"$CASE_DIR/final.values"
printf 'extra:\n  repository: %s\n  digest: %s\n' "$EXTRA_REPO" "$INDEX_DIGEST" >>"$CASE_DIR/final.values"
printf '%s\tpushed\t%s\t%s\t%s\n' "$RUN" '//projects/other:image.push' "$REPO" "$INDEX_DIGEST" >"$CASE_DIR/results"
if out=$(run_case); then
	fail "third-party-only extra first-party pin" "verifier incorrectly succeeded: $out"
elif [[ "$out" == "ERROR: publish verification run=${RUN} chart=demo image=- expected=no first-party pins observed=${EXTRA_REPO}"$'\t'"${INDEX_DIGEST} (unexpected first-party pin in final artifact)"$'\n'"1 published image verification failure(s)" ]]; then
	pass "third-party-only extra first-party pin is the only verification failure"
else
	fail "third-party-only extra first-party pin diagnostics" "$out"
fi

setup third-party-only-unpublished
third_party_values >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
printf '%s\tpushed\t%s\t%s\t%s\n' "$RUN" '//projects/other:image.push' "$REPO" "$INDEX_DIGEST" >"$CASE_DIR/results"
FINAL_VALUES_OVERRIDE="$CASE_DIR/does-not-exist"
if out=$(run_case); then
	fail "unpublished third-party-only chart" "expected non-zero"
elif [[ "$out" == *"final artifact bytes unavailable"* ]]; then
	pass "chart with no first-party images still needs its published artifact"
else
	fail "unpublished third-party-only diagnostics" "$out"
fi
unset FINAL_VALUES_OVERRIDE

# A first-party image left tag-only is the gap the empty-set check guards.
setup first-party-tag-only
printf 'tagOnly:\n  repository: ghcr.io/jomcgi/homelab/tools/tag-only\n  tag: main\n' >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
printf 'tagOnly:\n  repository: ghcr.io/jomcgi/homelab/tools/tag-only\n  tag: main\n' >"$CASE_DIR/final.values"
printf '%s\tpushed\t%s\t%s\t%s\n' "$RUN" '//projects/other:image.push' "$REPO" "$INDEX_DIGEST" >"$CASE_DIR/results"
if out=$(run_case); then
	fail "first-party tag-only chart" "expected non-zero"
elif [[ "$out" == *"expected image set is empty"* ]]; then
	pass "first-party image without a digest pin still fails"
else
	fail "first-party tag-only diagnostics" "$out"
fi

# A first-party image in a layout _image_pins cannot read still fails closed.
setup first-party-bare-image
printf 'sidecar:\n  image: "ghcr.io/jomcgi/homelab/tools/sidecar:main"\n' >"$CASE_DIR/bazel-bin/projects/demo/chart/chart.package.tgz"
printf 'sidecar:\n  image: "ghcr.io/jomcgi/homelab/tools/sidecar:main"\n' >"$CASE_DIR/final.values"
printf '%s\tpushed\t%s\t%s\t%s\n' "$RUN" '//projects/other:image.push' "$REPO" "$INDEX_DIGEST" >"$CASE_DIR/results"
if out=$(run_case); then
	fail "first-party bare image string" "expected non-zero"
elif [[ "$out" == *"expected image set is empty"* ]]; then
	pass "first-party image in an unpinnable layout still fails"
else
	fail "first-party bare image diagnostics" "$out"
fi

echo ""
if [[ "$FAILURES" -ne 0 ]]; then
	echo "$FAILURES test(s) failed"
	exit 1
fi
echo "All published image verification tests passed"
