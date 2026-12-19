#!/usr/bin/env bash
# Update uv.lock from pyproject.toml using the pinned Bazel uv binary.
# Note: requires Bazel — see bazel/ARCHITECTURE.md (Developer tools)
set -euo pipefail

workspace="${BUILD_WORKSPACE_DIRECTORY:-$(git rev-parse --show-toplevel)}"

# Refuse PEP 517 backend execution in automatic writer environments. Packages
# requiring a source build need separately isolated dependency maintenance.
echo "Updating uv.lock from pyproject.toml..."
bazel run @multitool//tools/uv -- lock --directory "$workspace" --no-build

echo "✅ uv.lock updated"
