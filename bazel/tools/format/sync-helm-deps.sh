#!/usr/bin/env bash
# Check local chart dependencies and rebuild stale vendored archives.
# ci regen invokes this when Chart.yaml, Chart.lock, charts/*.tgz or a chart
# under projects/shared/helm changes.
#
# Usage:
#   sync-helm-deps.sh          # Check and fix all charts
#   sync-helm-deps.sh --check  # Check only, exit 1 if mismatched
set -euo pipefail

cd "${BUILD_WORKSPACE_DIRECTORY:-$(git rev-parse --show-toplevel)}"

GREEN='\033[0;32m'
RED='\033[0;31m'
NC='\033[0m'

log() { echo -e "${GREEN}▶${NC} $1"; }
err() { echo -e "${RED}✗${NC} $1" >&2; }

if [[ "${1:-}" == "--check" ]]; then
	exec python3 ./bazel/tools/format/helm_deps/check_helm_deps.py --root .
fi

if ! command -v helm &>/dev/null; then
	# Local-only by design: the CI format runner has no helm CLI. CI enforces
	# the same invariant read-only via check_helm_deps.py, so a missing helm
	# here means "cannot fix", never "nothing was wrong".
	err "helm is required to sync chart dependencies (run ./bootstrap.sh && direnv allow)"
	exit 1
fi

stale_output="$(python3 ./bazel/tools/format/helm_deps/check_helm_deps.py --root . --list-stale)"
STALE=()
while IFS= read -r chart_dir; do
	[[ -n "$chart_dir" ]] && STALE+=("$chart_dir")
done <<<"$stale_output"

if [[ ${#STALE[@]} -eq 0 ]]; then
	exit 0
fi

log "Rebuilding ${#STALE[@]} chart(s) whose vendored tarballs drifted from source..."
for chart_dir in "${STALE[@]}"; do
	helm dependency update "$chart_dir"
	log "  Rebuilt $chart_dir"
done
