#!/usr/bin/env bash
# Synchronize generated Bazel module, image, and ephemeral Go BUILD files.
set -euo pipefail

workspace="${BUILD_WORKSPACE_DIRECTORY:-}"
if [[ -z "$workspace" ]]; then
	workspace="$(git rev-parse --show-toplevel)"
fi
cd "$workspace"

./bazel/sync/bazel-sync --seed-go
bazel run //:gazelle --config=ci -- -lang=go,proto
./bazel/sync/bazel-sync --post-gazelle
