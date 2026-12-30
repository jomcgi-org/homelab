#!/usr/bin/env bash
# Verify that final OCI chart artifacts pin the image manifests established by
# this publish run. The fresh package defines which digest-pinned first-party
# images belong to each chart. It is never the digest authority: pushed images
# use the stamped tag resolved from the registry, and skipped images use the
# registry's digest-addressed existence proof.

set -o errexit -o nounset -o pipefail

RUN_ID="${1:?run identity required}"
IMAGE_RESULTS="${2:?image result file required}"
CHART_RECORD_DIR="${3:?chart record directory required}"
CHART_TARGETS="${4:?chart target file required}"
BAZEL_BIN="${5:?bazel-bin path required}"

HELM="${HELM:?HELM env required}"
YQ="${YQ:?YQ env required}"
CHART_REPOSITORY="${CHART_REPOSITORY:-oci://ghcr.io/jomcgi/homelab/charts}"

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
FAILURES=0

_fail() {
	local chart="$1" image="$2" expected="$3" observed="$4" reason="$5"
	printf 'ERROR: publish verification run=%s chart=%s image=%s expected=%s observed=%s (%s)\n' \
		"$RUN_ID" "$chart" "$image" "$expected" "$observed" "$reason" >&2
	FAILURES=$((FAILURES + 1))
}

# Pull the values of every recorded chart, eight at a time. One pull takes
# about 1 s, so 20 of them in the loop below took 25 s of every publish. The
# rename keeps a failed pull from leaving a partial file, and a chart without a
# file has no final artifact bytes. The pinned Helm does not repeat a request
# after a server or connection error, so each pull has three attempts, after
# these seconds.
export PULL_DELAYS="${PULL_DELAYS:-0 1 3}"
PUBLISHED="$TMP/published"
mkdir "$PUBLISHED"
for record in "$CHART_RECORD_DIR"/*; do
	[[ -s "$record" ]] || continue
	read -r _ version _ <"$record" || true
	printf '%s\0%s\0' "${record##*/}" "$version"
done | xargs -0 -r -n 2 -P 8 bash -c '
	for delay in $PULL_DELAYS; do
		sleep "$delay"
		"$1" show values "$2/$4" --version "$5" >"$3/.$4" && exec mv "$3/.$4" "$3/$4"
	done
' _ "$HELM" "$CHART_REPOSITORY" "$PUBLISHED" || true

# Print sorted repository<TAB>digest rows from a chart values file. A tag-only
# image is outside this assertion because there is no chart manifest identity to
# compare. Third-party repositories are outside the publisher's first-party
# image set.
_image_pins() {
	awk '
    # Remove one matching pair of enclosing double or single (\047) quotes
    # and keep every character inside, so a malformed pin still mismatches.
    function unquote(value) {
      if (value ~ /^".*"$/ || value ~ /^\047.*\047$/)
        return substr(value, 2, length(value) - 2)
      return value
    }
    function flush() {
      repo = unquote(repo); digest = unquote(digest)
      if (repo ~ /^ghcr\.io\/jomcgi\/homelab\// && digest != "") {
        print repo "\t" digest
      }
      repo = ""; digest = ""
    }
    /^[[:space:]]*repository:[[:space:]]*/ { flush(); repo=$2 }
    /^[[:space:]]*digest:[[:space:]]*/ && repo!="" { digest=$2 }
    END { flush() }' "$1" | LC_ALL=C sort -u
}

# Count first-party image references in chart values, pinned or not. A chart
# that references none (it deploys only third-party images, such as a chart
# that only wraps an upstream subchart) has nothing for this run to pin.
_first_party_refs() {
	# Deliberately broader than _image_pins: any mention of a first-party image
	# path in any layout (quoted, list item, bare image string) counts, so an
	# unusual layout fails closed instead of passing as "no first-party images".
	awk '
    /ghcr\.io\/jomcgi\/homelab\// && !/ghcr\.io\/jomcgi\/homelab\/charts\// { n++ }
    END { print n + 0 }' "$1"
}

# Check the fixed factory values paths even when generation omitted a pin
# from both artifacts. Preserve the path-to-repository mapping as well.
_factory_pins() {
	"$YQ" -o=json '.' "$1" |
		python3 -c '
import json, re, sys
with open(sys.argv[1]) as source:
    defaults = json.load(source)
values = json.load(sys.stdin)
def lookup(mapping, path):
    cur = mapping
    for part in path.split("."):
        cur = cur[part]
    return cur
for path in ("broker.image", "factoryRun.image", "githubReceiver.image", "itsaplan.webImage",
             "observe.image", "v2.artifacts.image", "v2.seeds.claudeImage", "v2.seeds.codexImage",
             "v2.seeds.evaluatorImage", "v2.seeds.replayEvaluatorImage", "v2.temporal.image",
             "v2.worker.image"):
    image = lookup(values, path)
    if not re.fullmatch(r"sha256:[0-9a-f]{64}", image.get("digest") or ""):
        sys.exit(f"{path} requires a pinned digest")
    if image["repository"] != lookup(defaults, path)["repository"]:
        sys.exit(f"{path} repository differs from source defaults")
    print(path, image["repository"], image["digest"])
' "$TMP/factory-defaults.json"
}

if [[ ! -s "$IMAGE_RESULTS" ]]; then
	_fail "-" "-" "same-run image results" "missing" "no image publication evidence"
fi
if [[ ! -s "$CHART_TARGETS" ]]; then
	_fail "-" "-" "published chart targets" "missing" "no expected chart evidence"
fi

chart_index=0
while IFS= read -r chart_target || [[ -n "$chart_target" ]]; do
	[[ -n "$chart_target" ]] || continue
	chart_index=$((chart_index + 1))
	chart_dir="${chart_target#//}"
	chart_dir="${chart_dir%%:*}"
	chart_yaml="${chart_dir}/Chart.yaml"
	chart_name=""
	if [[ -f "$chart_yaml" ]]; then
		chart_name=$(awk '$1 == "name:" { gsub(/"/, "", $2); print $2; exit }' "$chart_yaml")
	fi
	if [[ -z "$chart_name" ]]; then
		_fail "$chart_target" "-" "chart name" "missing" "invalid chart target evidence"
		continue
	fi

	record="${CHART_RECORD_DIR}/${chart_name}"
	if [[ ! -s "$record" ]]; then
		_fail "$chart_name" "-" "same-run chart record" "missing" "chart publication was not recorded"
		continue
	fi
	if ! read -r recorded_dir version _ extra <"$record" || [[ -n "${extra:-}" ]] ||
		[[ "$recorded_dir" != "$chart_dir" ]] ||
		[[ ! "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
		_fail "$chart_name" "-" "${chart_dir} semver" "invalid" "malformed chart publication record"
		continue
	fi

	candidate="${BAZEL_BIN}/${chart_dir}/chart.package.tgz"
	candidate_values="${TMP}/candidate-values-${chart_index}"
	candidate_pins="${TMP}/candidate-${chart_index}"
	final_values="${PUBLISHED}/${chart_name}"
	final_pins="${TMP}/final-${chart_index}"
	if [[ ! -s "$candidate" ]] || ! "$HELM" show values "$candidate" >"$candidate_values" ||
		! _image_pins "$candidate_values" >"$candidate_pins"; then
		_fail "$chart_name" "-" "fresh packaged chart" "missing" "expected pin evidence unavailable"
		continue
	fi
	if [[ "$chart_dir" == "projects/factory/chart" ]]; then
		if ! "$YQ" -o=json '.' "$chart_dir/values.yaml" >"$TMP/factory-defaults.json" ||
			! _factory_pins "$candidate_values" >"$TMP/factory-candidate" ||
			! _factory_pins "$final_values" >"$TMP/factory-final" ||
			! cmp -s "$TMP/factory-candidate" "$TMP/factory-final"; then
			_fail "$chart_name" "-" "eleven matching factory image pins" "invalid" "per-key pin verification failed"
			continue
		fi
	fi
	if [[ ! -s "$candidate_pins" ]]; then
		# No digest-pinned first-party image. That is correct only for a chart
		# with no first-party image at all; a first-party image left tag-only
		# still fails here.
		if [[ "$(_first_party_refs "$candidate_values")" != "0" ]]; then
			_fail "$chart_name" "-" "digest-pinned first-party images" "missing" "expected image set is empty"
			continue
		fi
		if [[ ! -f "$final_values" ]] || ! _image_pins "$final_values" >"$final_pins"; then
			_fail "$chart_name" "-" "published artifact ${version}" "missing" "final artifact bytes unavailable"
			continue
		fi
		if [[ -s "$final_pins" ]]; then
			_fail "$chart_name" "-" "no first-party pins" "$(head -1 "$final_pins")" "unexpected first-party pin in final artifact"
		fi
		continue
	fi
	if [[ ! -f "$final_values" ]] || ! _image_pins "$final_values" >"$final_pins"; then
		_fail "$chart_name" "-" "published artifact ${version}" "missing" "final artifact bytes unavailable"
		continue
	fi

	while IFS=$'\t' read -r repository _candidate_digest || [[ -n "${repository:-}" ]]; do
		[[ -n "${repository:-}" ]] || continue
		matches="${TMP}/matches-${chart_index}"
		awk -F '\t' -v repository="$repository" '$4 == repository { print }' \
			"$IMAGE_RESULTS" >"$matches"
		match_count=$(awk 'END { print NR + 0 }' "$matches")
		if [[ "$match_count" -ne 1 ]]; then
			_fail "$chart_name" "$repository" "one same-run push result" "$match_count results" "missing or ambiguous image evidence"
			continue
		fi

		IFS=$'\t' read -r result_run provenance label _result_repository expected_digest result_extra <"$matches"
		if [[ -n "${result_extra:-}" ]] ||
			[[ "$provenance" != "pushed" && "$provenance" != "skipped" ]] ||
			[[ -z "$label" || ! "$expected_digest" =~ ^sha256:[0-9a-f]{64}$ ]]; then
			_fail "$chart_name" "$repository" "valid image result" "invalid" "malformed image evidence"
			continue
		fi
		if [[ "$result_run" != "$RUN_ID" ]]; then
			_fail "$chart_name" "$repository" "run=${RUN_ID}" "run=${result_run}" "wrong-run image evidence"
			continue
		fi

		observed_digest=$(awk -F '\t' -v repository="$repository" '$1 == repository { print $2 }' "$final_pins")
		if [[ -z "$observed_digest" ]]; then
			_fail "$chart_name" "$repository" "$expected_digest" "missing" "final artifact pin unavailable"
		elif [[ "$observed_digest" != "$expected_digest" ]]; then
			_fail "$chart_name" "$repository" "$expected_digest" "$observed_digest" "published pin does not match ${provenance} manifest"
		fi
	done <"$candidate_pins"

	# A final first-party digest pin absent from the fresh package is stale or
	# otherwise unrelated to the chart this run built. Do not let it broaden the
	# expected set silently.
	while IFS=$'\t' read -r repository observed_digest || [[ -n "${repository:-}" ]]; do
		[[ -n "${repository:-}" ]] || continue
		if ! awk -F '\t' -v repository="$repository" '$1 == repository { found=1 } END { exit !found }' "$candidate_pins"; then
			_fail "$chart_name" "$repository" "absent" "$observed_digest" "unexpected first-party pin in final artifact"
		fi
	done <"$final_pins"
done <"$CHART_TARGETS"

if [[ "$FAILURES" -ne 0 ]]; then
	echo "${FAILURES} published image verification failure(s)" >&2
	exit 1
fi

echo "Published chart image verification passed for run=${RUN_ID}."
