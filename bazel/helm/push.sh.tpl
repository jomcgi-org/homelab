#!/usr/bin/env bash
# Push a packaged Helm chart to an OCI registry
# Template substitutions: {{HELM}}, {{CHART_TGZ}}, {{REPOSITORY}}, {{CHART_VERSION_SH}},
# {{PUBLISHED_VERSION_SH}}, {{RELEASE_DIGEST}}, {{CHART_DIR}}

set -o errexit -o nounset -o pipefail

# Bazel runfiles setup
RUNFILES_DIR="${RUNFILES_DIR:-}"
if [[ -z "$RUNFILES_DIR" ]]; then
  RUNFILES_DIR="$0.runfiles"
fi

if [[ -f "${RUNFILES_DIR}/bazel_tools/tools/bash/runfiles/runfiles.bash" ]]; then
  source "${RUNFILES_DIR}/bazel_tools/tools/bash/runfiles/runfiles.bash"
elif [[ -f "${RUNFILES_MANIFEST_FILE:-/dev/null}" ]]; then
  source "$(grep -m1 "^bazel_tools/tools/bash/runfiles/runfiles.bash " \
    "$RUNFILES_MANIFEST_FILE" | cut -d ' ' -f 2-)"
else
  echo >&2 "ERROR: cannot find @bazel_tools//tools/bash/runfiles:runfiles.bash"
  exit 1
fi

readonly HELM="$(rlocation "{{HELM}}")"

# Return 2 only for an absent chart. All other registry failures stop publication.
registry_helm() {
  local output error attempt
  local transient='(^|[[:space:]:])5[0-9]{2}([[:space:]:]|$)|timeout|timed out|deadline exceeded|(^|[^[:alnum:]_])eof([^[:alnum:]_]|$)'
  local permanent='(^|[[:space:]:])(401|403)([[:space:]:]|$)|unauthorized|forbidden|digest.*(mismatch|does not match)'
  for attempt in 1 2 3 4; do
    if output=$("$HELM" "$@" 2>&1); then
      printf '%s\n' "$output"
      return 0
    fi
    error=${output,,}
    if [[ $error =~ $permanent ]]; then
      break
    elif [[ $error =~ $transient ]]; then
      if (( attempt == 4 )); then break; fi
      echo "Retrying helm $1 after attempt $attempt: $output" >&2
      sleep "$((1 << (attempt - 1)))"
    elif [[ $1 == show && ( $error == *"not found"* || $error == *"manifest unknown"* || $error =~ (^|[[:space:]:])404([[:space:]:]|$) ) ]]; then
      return 2
    else
      break
    fi
  done
  echo "ERROR: helm $1 failed: $output" >&2
  return 1
}

readonly CHART_TGZ="$(rlocation "{{CHART_TGZ}}")"
readonly PUBLISHED_VERSION_SH="$(rlocation "{{PUBLISHED_VERSION_SH}}")"
readonly RELEASE_DIGEST="$(rlocation "{{RELEASE_DIGEST}}")"

# rlocation prints nothing for a runfile that is in the manifest but missing on
# disk, and `readonly` swallows its exit status. Under --remote_download_minimal
# that is a package action whose output Bazel still believes is remote: the
# factory chart's first publish read an empty CHART_TGZ and died in tar after
# announcing the release. Stop here, before any registry call, with the cause.
if [[ ! -f "$CHART_TGZ" ]]; then
  echo "ERROR: packaged chart {{CHART_TGZ}} is not in the runfiles on disk." >&2
  echo "       Run with --experimental_check_output_files so Bazel fetches remote-only outputs." >&2
  exit 1
fi
REPOSITORY="{{REPOSITORY}}"
CHART_VERSION_SH="{{CHART_VERSION_SH}}"
CHART_DIR="{{CHART_DIR}}"

fail() {
  echo "ERROR: $*" >&2
  exit 1
}

# Name this release for verify-published-images.sh and write-back-versions.sh.
# There is one file per chart, so the parallel jobs never write the same path.
# The path comes from BUILD_WORKSPACE_DIRECTORY, which `bazel run` always sets.
record_chart() {
  local record_dir="${WORKSPACE}/.chart-version-records"
  mkdir -p "$record_dir"
  printf '%s %s %s\n' "$CHART_DIR" "$CHART_VERSION" "$CHART_CONTENT" > "$record_dir/$CHART_NAME"
}

# Resolve chart-version.sh via rlocation if it's a runfiles path
if [[ -n "$CHART_VERSION_SH" ]] && ! [[ -x "$CHART_VERSION_SH" ]]; then
  CHART_VERSION_SH="$(rlocation "$CHART_VERSION_SH" 2>/dev/null || echo "")"
fi

# Parse command line args
while (( $# > 0 )); do
  case $1 in
    (-r|--repository)
      REPOSITORY="$2"
      shift 2;;
    (--repository=*)
      REPOSITORY="${1#--repository=}"
      shift;;
    (*)
      echo "Unknown argument: $1" >&2
      exit 1;;
  esac
done

# --- Determine branch and workspace ---
PUSH_TGZ="$CHART_TGZ"

# BUILD_WORKSPACE_DIRECTORY is set by `bazel run` and points to the repo root.
# CHART_DIR is relative (e.g., "projects/factory/chart"), so prefix it.
WORKSPACE="${BUILD_WORKSPACE_DIRECTORY:-}"
if [[ -n "$WORKSPACE" ]] && [[ -n "$CHART_DIR" ]]; then
  ABS_CHART_DIR="${WORKSPACE}/${CHART_DIR}"
  CURRENT_BRANCH=$(cd "$WORKSPACE" && git rev-parse --abbrev-ref HEAD 2>/dev/null || echo "unknown")
else
  ABS_CHART_DIR=""
  CURRENT_BRANCH="unknown"
fi

CAN_VERSION="false"
if [[ -n "$CHART_VERSION_SH" ]] && [[ -n "$ABS_CHART_DIR" ]] && [[ -x "$CHART_VERSION_SH" ]] && [[ -d "$ABS_CHART_DIR" ]]; then
  CAN_VERSION="true"
fi

if [[ "$CURRENT_BRANCH" == "main" ]]; then
  # --- Main branch: release the chart if its content changed ---
  #
  # The chart version is an output of merging (ADR platform/009 decision 1). A
  # PR does not touch `version:` in Chart.yaml or `targetRevision:` in the
  # Application, so two PRs have no shared line to conflict on.
  #
  # This step does NOT touch git. push_charts is a multirun with `jobs = 0`, so
  # about 20 of these run CONCURRENTLY in one workspace, and commits from here
  # would race on one index and on main's ref. Each chart records its release in
  # its own file. After the multirun, write-back-versions.sh makes one commit
  # for all of them.
  if [[ -n "$ABS_CHART_DIR" ]] && [[ -f "${ABS_CHART_DIR}/Chart.yaml" ]]; then
    CHART_NAME=$(grep '^name:' "${ABS_CHART_DIR}/Chart.yaml" | head -1 | awk '{print $2}' | tr -d '"')
    CURRENT_VERSION=$(grep '^version:' "${ABS_CHART_DIR}/Chart.yaml" | head -1 | awk '{print $2}' | tr -d '"')

    # Loop guard: a write-back commit releases nothing.
    LAST_AUTHOR=$(cd "$WORKSPACE" && git log -1 --format='%an' 2>/dev/null || echo "")
    if [[ "$LAST_AUTHOR" == "chart-version-bot" ]]; then
      echo "HEAD is the chart-version-bot write-back; nothing to publish."
      exit 0
    fi

    if [[ -n "$CHART_NAME" ]] && [[ -n "$CURRENT_VERSION" ]]; then
      # THE CONTENT DECIDES. The digest covers the package and the deploy files
      # (release-digest.py). A merge that changes neither of them does not
      # release the chart, so it does not restart the workloads of the chart.
      # Main can move after this comparison. write-back-versions.sh compares
      # again when it writes the version.
      CHART_CONTENT=$(cd "$WORKSPACE" && python3 "$RELEASE_DIGEST" "$CHART_TGZ" "$CHART_DIR") ||
        fail "could not read the content of ${CHART_NAME}."
      LIVE=$(cd "$WORKSPACE" && source "$PUBLISHED_VERSION_SH" && published_version origin/main "$CHART_DIR") ||
        fail "could not read the version of ${CHART_NAME} on main."
      read -r LIVE_VERSION _ LIVE_CONTENT <<<"$LIVE"
      if [[ "$LIVE_CONTENT" == "$CHART_CONTENT" ]]; then
        CHART_VERSION="$LIVE_VERSION"
        record_chart
        echo "Chart ${CHART_NAME} ${CHART_VERSION} already has this content; nothing to publish."
        exit 0
      fi

      CHART_VERSION=$(cd "$WORKSPACE" && bash "$CHART_VERSION_SH" "$CHART_DIR") ||
        fail "could not compute a version for ${CHART_NAME}."
      MAIN_WORK_DIR=$(mktemp -d)
      trap 'rm -rf "$MAIN_WORK_DIR"' EXIT

      # Each commit has its own number, so an earlier run of this commit made a
      # version that is already there. NEVER push that version again. A push
      # changes a deployed chart in place, and Argo CD then stays OutOfSync: it
      # syncs its cached copy and compares with the new one (ADR platform/011).
      show_rc=0
      registry_helm show chart "${REPOSITORY}/${CHART_NAME}" --version "$CHART_VERSION" >/dev/null || show_rc=$?
      if [[ $show_rc -eq 0 ]]; then
        registry_helm pull "${REPOSITORY}/${CHART_NAME}" --version "$CHART_VERSION" --destination "$MAIN_WORK_DIR" >/dev/null
        PUBLISHED_CONTENT=$(cd "$WORKSPACE" && python3 "$RELEASE_DIGEST" "$MAIN_WORK_DIR/${CHART_NAME}-${CHART_VERSION}.tgz" "$CHART_DIR") ||
          fail "could not read the content of the published ${CHART_NAME} ${CHART_VERSION}."
        if [[ "$PUBLISHED_CONTENT" != "$CHART_CONTENT" ]]; then
          fail "${CHART_NAME} ${CHART_VERSION} is published with other content, so this commit cannot use the number. The next merge gets a higher number and releases this content."
        fi
        record_chart
        echo "Chart ${CHART_NAME} ${CHART_VERSION} is already published with this content; the write-back can align main."
        exit 0
      fi
      if [[ $show_rc -ne 2 ]]; then exit "$show_rc"; fi
      echo "Publishing ${CHART_NAME}: ${LIVE_VERSION} -> ${CHART_VERSION}"

      # Stamp the package outside the Bazel build. Kargo can use the source
      # commit of a deployed chart to verify that it covers a merge.
      SOURCE_COMMIT=$(git -C "$WORKSPACE" rev-parse --verify HEAD^{commit})
      tar -xzf "$CHART_TGZ" -C "$MAIN_WORK_DIR"
      PKG_NAME=$(ls "$MAIN_WORK_DIR")
      PACKAGE_METADATA="$MAIN_WORK_DIR/$PKG_NAME/Chart.yaml"
      # Helm serializes the packaged annotations as a top-level block map.
      # Add a reserved key, or replace it if present in the package.
      awk -v version="$CHART_VERSION" -v source="$SOURCE_COMMIT" '
        /^version:/ { print "version: " version; next }
        /^annotations:([[:space:]]*|[[:space:]]*\{\})$/ {
          print "annotations:"
          printf "  homelab.jomcgi.dev/source-commit: \"%s\"\n", source
          annotated = 1
          next
        }
        /^annotations:/ { unsupported = 1; exit 1 }
        /^  homelab\.jomcgi\.dev\/source-commit:/ && annotated { next }
        { print }
        END {
          if (unsupported) exit 1
          if (!annotated) {
            print "annotations:"
            printf "  homelab.jomcgi.dev/source-commit: \"%s\"\n", source
          }
        }
      ' "$PACKAGE_METADATA" > "$PACKAGE_METADATA.tmp"
      mv "$PACKAGE_METADATA.tmp" "$PACKAGE_METADATA"
      "$HELM" package "$MAIN_WORK_DIR/${PKG_NAME}" --destination "$MAIN_WORK_DIR" >/dev/null
      PUSH_TGZ="$MAIN_WORK_DIR/${PKG_NAME}-${CHART_VERSION}.tgz"

      record_chart
    fi
  fi
elif [[ "$CAN_VERSION" == "true" ]]; then
  # --- PR branch: publish an ephemeral chart only ---
  # A PR does not compute or commit a chart version (ADR platform/009 decision
  # 1).

  # Re-package chart with semver-compatible pre-release tag for OCI push (PRs use ephemeral tags).
  # Prefix the short SHA with `g` (git-describe convention) so it is always an
  # alphanumeric SemVer pre-release identifier. An all-numeric short SHA with a
  # leading zero (e.g. 00303542) would otherwise be parsed as a numeric identifier,
  # which SemVer forbids from having leading zeroes, and Helm rejects the version.
  DATESTAMP="0.0.0-dev.$(date -u '+%Y%m%d%H%M%S').g$(cd "$WORKSPACE" && git rev-parse --short HEAD)"
  WORK_DIR=$(mktemp -d)
  tar -xzf "$CHART_TGZ" -C "$WORK_DIR"
  CHART_NAME=$(ls "$WORK_DIR")
  sed "s/^version:.*/version: ${DATESTAMP}/" "$WORK_DIR/$CHART_NAME/Chart.yaml" > "$WORK_DIR/$CHART_NAME/Chart.yaml.tmp"
  mv "$WORK_DIR/$CHART_NAME/Chart.yaml.tmp" "$WORK_DIR/$CHART_NAME/Chart.yaml"
  PUSH_TGZ="$WORK_DIR/${CHART_NAME}-${DATESTAMP}.tgz"
  "$HELM" package "$WORK_DIR/$CHART_NAME" --destination "$WORK_DIR"
  trap "rm -rf '$WORK_DIR'" EXIT
fi

echo "Pushing Helm chart: ${PUSH_TGZ}"
echo "  Repository: ${REPOSITORY}"

registry_helm push "${PUSH_TGZ}" "${REPOSITORY}"

echo "Successfully pushed chart to ${REPOSITORY}"
