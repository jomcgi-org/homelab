#!/usr/bin/env bash
# Only update uv.lock if it is out of sync with pyproject.toml.
set -euo pipefail

workspace="${BUILD_WORKSPACE_DIRECTORY:-$(git rev-parse --show-toplevel)}"

# Quick check: is uv.lock in sync with pyproject.toml?
if bazel run @multitool//tools/uv -- lock --check --directory "$workspace" --no-build 2>/dev/null; then
	echo "✓ uv.lock in sync"
	exit 0
fi

echo "uv.lock out of sync, regenerating..."
"$(dirname "$0")/update-python-requirements.sh"

# Stage the updated lock file
git add uv.lock
echo "✓ uv.lock updated and staged"
