#!/usr/bin/env bash
# Timestamp versions must be unique within each directory and new timestamps
# must sort after the latest on the base ref. The connector retains its
# historical timestamps and requires unique HOME prefixes for new migrations.
#
# Runs in the CI "Format check" (where origin/main is fetched) and as a local
# pre-commit hook. Base versions come from `git ls-tree $MIGRATION_BASE_REF`
# (default origin/main); tests override them hermetically via
# MIGRATION_BASE_VERSIONS="<version> <version> ...".
set -euo pipefail

BASE_REF="${MIGRATION_BASE_REF:-origin/main}"

# Extract the leading 14-digit timestamp version of each migration filename.
# Files that do not match the convention are ignored (not this check's concern).
_versions() { sed -n 's#.*/\([0-9]\{14\}\)_[^/]*\.sql$#\1#p'; }

# Directories to check: the parents of explicitly supplied migration files,
# or all tracked migration directories when invoked by pre-commit and CI.
# A sorted-unique newline list rather than an associative array: macOS ships
# bash 3.2 as /bin/bash, where `declare -A` is a hard error, and this hook
# must run on developer Macs as well as CI's Linux bash.
if [ "$#" -gt 0 ]; then
	DIRS="$(printf '%s\n' "$@" | grep '/migrations/[^/]*\.sql$' | sed 's#/[^/]*$##' | sort -u || true)"
else
	DIRS="$(git ls-files '*migrations/*.sql' | sed 's#/[^/]*$##' | sort -u)"
fi
if [ -z "$DIRS" ]; then
	echo "no migration directories to check"
	exit 0
fi

rc=0
while IFS= read -r dir; do
	if [[ "$dir" == *projects/factory/connector/migrations ]]; then
		# The connector records each filename independently. HOME versions
		# therefore need uniqueness, but have no base maximum.
		issue_versions=()
		for path in "$dir"/*.sql; do
			[ -f "$path" ] || continue
			name="${path##*/}"
			if [[ "$name" =~ ^HOME-([1-9][0-9]*)_.+\.sql$ ]]; then
				issue_versions+=("HOME-${BASH_REMATCH[1]}")
			elif [[ "$name" =~ ^[0-9]{14}_.+\.sql$ && ! "$name" > "20261201000795_home795_outbox_kinds.sql" ]]; then
				continue # timestamp history through the registry migration
			else
				echo "ERROR [$dir]: expected HOME-<issue>_<name>.sql: $name" >&2
				rc=1
			fi
		done
		issues="$(printf '%s\n' "${issue_versions[@]+"${issue_versions[@]}"}" | sort | uniq -d)"
		if [ -n "$issues" ]; then
			echo "ERROR [$dir]: duplicate migration prefix: $issues" >&2
			rc=1
		fi
	fi
	wt="$(find "$dir" -maxdepth 1 -name '*.sql' | _versions | sort || true)"
	[ -z "$wt" ] && continue

	# Rule 1: unique versions within the directory.
	dupes="$(printf '%s\n' "$wt" | uniq -d)"
	if [ -n "$dupes" ]; then
		rc=1
		while IFS= read -r v; do
			[ -z "$v" ] && continue
			echo "ERROR [$dir]: duplicate migration version $v:" >&2
			find "$dir" -maxdepth 1 -name "${v}_*.sql" | sort | sed 's/^/    /' >&2
		done <<<"$dupes"
	fi

	# Resolve the base versions this directory must build on top of.
	if [ -n "${MIGRATION_BASE_VERSIONS+x}" ]; then
		# shellcheck disable=SC2086 # intentional word-split of the space-separated override
		base="$(printf '%s\n' $MIGRATION_BASE_VERSIONS | sort)"
	elif git rev-parse --verify --quiet "$BASE_REF" >/dev/null 2>&1; then
		base="$(git ls-tree -r --name-only "$BASE_REF" -- "$dir" | _versions | sort || true)"
	else
		echo "WARN [$dir]: $BASE_REF not found; enforcing uniqueness only (ordering needs the base ref)" >&2
		base=""
	fi

	# Rule 2: every version new vs the base must be strictly after the base max.
	if [ -n "$base" ]; then
		max_base="$(printf '%s\n' "$base" | tail -n1)"
		while IFS= read -r v; do
			[ -z "$v" ] && continue
			printf '%s\n' "$base" | grep -qxF "$v" && continue # already on base
			if [ ! "$v" \> "$max_base" ]; then
				rc=1
				echo "ERROR [$dir]: new migration $v is not after ${BASE_REF}'s latest ($max_base)." >&2
				echo "    Rename it to a timestamp greater than $max_base." >&2
			fi
		done <<<"$wt"
	fi
done <<<"$DIRS"

if [ "$rc" -eq 0 ]; then
	echo "PASS: migration versions are unique and ordered after $BASE_REF."
fi
exit "$rc"
