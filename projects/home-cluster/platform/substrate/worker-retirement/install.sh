#!/usr/bin/env bash
# Apply to the substrate source checkout before building atecontroller.
set -euo pipefail
overlay_dir=$(dirname "$0")
syncer=cmd/atecontroller/internal/workersync
if [[ $(git rev-parse HEAD) != 8aafbf76824720abb3de915653df15b35ea620ce ]]; then
	echo "The retirement overlay requires the pinned Substrate revision" >&2
	exit 1
fi
git apply --unidiff-zero "$overlay_dir/syncer.patch"
cp "$overlay_dir/retirement.go.src" "$syncer/retirement.go"
cp "$overlay_dir/retirement_test.go.src" "$syncer/retirement_test.go"
mkdir -p internal/retirementselection
cp "$overlay_dir/selection/selection.go" internal/retirementselection/
