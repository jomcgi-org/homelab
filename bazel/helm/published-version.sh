#!/usr/bin/env bash
# published-version.sh: what the repository records about a chart's version.
# Source this file for the function below.

# published_version <git ref> <chart dir>
#
# Print "<version> <source commit> <content digest>" for the version that
# Chart.yaml names at the ref.
#
# write-back-versions.sh writes that version after a publish. Its commit message
# holds the receipt of the publish: the commit that the run built, and the
# digest of each release (release-digest.py). The history of a moved chart
# continues in its old directory.
#
# A version that a person wrote has no receipt, for example the first version
# of a new chart. Its source is then the commit that wrote it, and its digest is
# "-". A chart that the ref does not have gives "- - -".
published_version() {
	local ref="$1" chart_dir="$2" version receipt
	local chart_yaml="${chart_dir}/Chart.yaml"

	# In a shallow clone every file looks new at the oldest commit, so the search
	# below finds that commit and the caller counts from the wrong place. On
	# 2026-08-10 no chart got a new version, because the clone had one commit.
	if [[ "$(git rev-parse --is-shallow-repository)" != false ]]; then
		echo "ERROR: cannot read chart versions in a shallow repository. Run git fetch --unshallow." >&2
		return 1
	fi
	git rev-parse --quiet --verify "${ref}^{commit}" >/dev/null || {
		echo "ERROR: no commit ${ref} to read chart versions from." >&2
		return 1
	}
	if ! git cat-file -e "${ref}:${chart_yaml}" 2>/dev/null; then
		echo "- - -"
		return 0
	fi

	version=$(git show "${ref}:${chart_yaml}" | sed -n 's/^version:[[:space:]]*"\{0,1\}\([^"[:space:]]*\).*/\1/p') || return 1
	receipt=$(git log -1 --follow --format='commit %H%n%(trailers:only)' -G'^version:' "$ref" -- "$chart_yaml") || return 1
	if [[ ! "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ || -z "$receipt" ]]; then
		echo "ERROR: cannot read the version of ${chart_yaml} at ${ref} (found '${version}')." >&2
		return 1
	fi
	awk -v version="$version" -v chart="$chart_dir" '
		$1 == "commit" { source = $2 }
		$1 == "Chart-Source-Commit:" { source = $2 }
		$1 == "Chart-Content:" && $2 == chart { content = $3 }
		END { print version, source, (content == "" ? "-" : content) }' <<<"$receipt"
}
